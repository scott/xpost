package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ledgesdk "github.com/scott/ledge/sdk"

	"github.com/scott/xpost/internal/auth"
	"github.com/scott/xpost/internal/blog"
	"github.com/scott/xpost/internal/db"
	"github.com/scott/xpost/internal/secret"
	"github.com/scott/xpost/internal/store"
	"github.com/scott/xpost/internal/web"
	"github.com/scott/xpost/internal/xauth"
)

type capturedLedgeEvent struct {
	EventID        string         `json:"event_id"`
	EventTime      string         `json:"event_time"`
	SeverityNumber int            `json:"severity_number"`
	SeverityText   string         `json:"severity_text"`
	Message        string         `json:"message"`
	Attributes     map[string]any `json:"attributes"`
	TraceID        string         `json:"trace_id"`
	SpanID         string         `json:"span_id"`
}

type fakeLedgeServer struct {
	srv       *httptest.Server
	mu        sync.Mutex
	events    []capturedLedgeEvent
	rawBodies []string
	authErrs  int
}

func newFakeLedgeServer(t *testing.T, wantToken string) *fakeLedgeServer {
	t.Helper()
	f := &fakeLedgeServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ledgesdk.NativePath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			f.mu.Lock()
			f.authErrs++
			f.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var batch struct {
			Version int                  `json:"version"`
			BatchID string               `json:"batch_id"`
			Events  []capturedLedgeEvent `json:"events"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil || batch.Version != 1 || batch.BatchID == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.rawBodies = append(f.rawBodies, string(raw))
		f.events = append(f.events, batch.Events...)
		f.mu.Unlock()

		now := time.Now().UTC()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":         1,
			"batch_id":        batch.BatchID,
			"accepted":        len(batch.Events),
			"first_ingest_id": "ing-1",
			"last_ingest_id":  fmt.Sprintf("ing-%d", len(batch.Events)),
			"received_at":     now.Format(time.RFC3339Nano),
			"replay_until":    now.Add(time.Hour).Format(time.RFC3339Nano),
		})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeLedgeServer) snapshot() ([]capturedLedgeEvent, []string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	evs := append([]capturedLedgeEvent(nil), f.events...)
	raws := append([]string(nil), f.rawBodies...)
	return evs, raws, f.authErrs
}

func writeTempTokenFile(t *testing.T, tok string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ledge.token")
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLedgeDisabledNoOp(t *testing.T) {
	dbp := testEnv(t)
	recordDispatch(t)

	client, err := ledgesdk.InitFromEnv("xpost")
	if err != nil {
		t.Fatalf("InitFromEnv unset: %v", err)
	}
	if client.Enabled() {
		t.Fatal("expected disabled client when LEDGE_INGEST_URL is unset")
	}
	var buf bytes.Buffer
	if got := client.NewLogWriter(&buf); got != &buf {
		t.Fatal("disabled NewLogWriter did not return downstream writer unchanged")
	}
	called := false
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	client.WrapHTTP(base).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if !called || rec.Code != http.StatusNoContent {
		t.Fatalf("disabled WrapHTTP: called=%v code=%d", called, rec.Code)
	}
	if err := client.Shutdown(context.Background()); err != nil {
		t.Fatalf("disabled Shutdown: %v", err)
	}

	code, logs := serveFor(t, "-db", dbp, "-base-url", "https://post.example.com")
	if code != 0 {
		t.Fatalf("serve without ledge: exit %d: %s", code, logs)
	}
	if strings.Contains(logs, "ledge logging disabled") {
		t.Fatalf("unexpected ledge warning when unset: %s", logs)
	}

	// Partial/invalid Ledge config logs a warning and continues serving.
	t.Setenv("LEDGE_INGEST_URL", "http://127.0.0.1:19999/api/v1/batches")
	code, logs = serveFor(t, "-db", dbp, "-base-url", "https://post.example.com")
	if code != 0 || !strings.Contains(logs, "xpost: ledge logging disabled:") {
		t.Fatalf("serve with missing ledge token: exit %d: %s", code, logs)
	}
}

func TestLedgeNewLogWriterPreservesExactFailLogBytes(t *testing.T) {
	re, err := auth.Fail2banRegexp(`xpost auth: login failed ip=<HOST> reason=\S+`)
	if err != nil {
		t.Fatal(err)
	}
	const want = "xpost auth: login failed ip=198.51.100.42 reason=bad_password\n" +
		"xpost auth: login failed ip=2001:db8::1 reason=rate_limited\n"

	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			testEnv(t)
			var fake *fakeLedgeServer
			if enabled {
				const tok = "example-ledge-faillog-token"
				fake = newFakeLedgeServer(t, tok)
				t.Setenv("LEDGE_INGEST_URL", fake.srv.URL+ledgesdk.NativePath)
				t.Setenv("LEDGE_INGEST_TOKEN_FILE", writeTempTokenFile(t, tok))
			}
			client, err := ledgesdk.InitFromEnv("xpost")
			if err != nil {
				t.Fatalf("InitFromEnv: %v", err)
			}
			var stderr syncBuf
			logOut := client.NewLogWriter(&stderr)
			auth.WriteFailLine(logOut, "198.51.100.42", "bad_password")
			auth.WriteFailLine(logOut, "2001:db8::1", "rate_limited")

			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.Shutdown(sctx); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}

			got := stderr.String()
			if got != want {
				t.Fatalf("stderr bytes changed:\ngot:  %q\nwant: %q", got, want)
			}
			for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
				if !re.MatchString(line) {
					t.Errorf("fail2ban regex did not match %q", line)
				}
			}

			if enabled {
				evs, _, authErrs := fake.snapshot()
				if authErrs != 0 {
					t.Fatalf("unexpected auth errors: %d", authErrs)
				}
				var foundIPv4, foundIPv6 bool
				for _, ev := range evs {
					if strings.Contains(ev.Message, "ip=198.51.100.42 reason=bad_password") {
						foundIPv4 = true
					}
					if strings.Contains(ev.Message, "ip=2001:db8::1 reason=rate_limited") {
						foundIPv6 = true
					}
				}
				if !foundIPv4 || !foundIPv6 {
					t.Fatalf("expected both fail lines shipped to Ledge, got %+v", evs)
				}
			}
		})
	}
}

func TestLedgeEnabledShipsHTTPTraces5xxLogsAndScrubsSecrets(t *testing.T) {
	testEnv(t)
	const (
		ledgeTok = "example-ledge-source-token"
		xSecret  = "example-x-client-secret-value"
		liSecret = "example-li-client-secret-value"
	)
	fake := newFakeLedgeServer(t, ledgeTok)
	t.Setenv("LEDGE_INGEST_URL", fake.srv.URL+ledgesdk.NativePath)
	t.Setenv("LEDGE_INGEST_TOKEN_FILE", writeTempTokenFile(t, ledgeTok))
	t.Setenv("LEDGE_ENV", "staging")

	client, err := ledgesdk.InitFromEnv("xpost", xSecret, liSecret)
	if err != nil {
		t.Fatalf("InitFromEnv: %v", err)
	}
	if !client.Enabled() {
		t.Fatal("expected enabled client")
	}

	var stderr syncBuf
	logOut := client.NewLogWriter(&stderr)

	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "xpost.db"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := secret.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	st := store.New(d, key)
	srv, err := web.New(st, web.Config{
		BaseURL:     "http://localhost:8090",
		FailLog:     logOut,
		Log:         logOut,
		WrapHandler: client.WrapHTTP,
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. Normal HTTP request -> trace event.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login: got %d, want 200", rec.Code)
	}

	// 2. Real 5xx response from web.Server (/healthz when DB is closed) -> HTTP5xxError.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	rec503 := httptest.NewRecorder()
	h.ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /healthz after DB close: got %d, want 503", rec503.Code)
	}

	// 3. Dispatcher/log line containing runtime secrets -> scrubbed before wire transmission.
	fmt.Fprintf(logOut, "xpost dispatch: retry failed x=%s li=%s tok=%s\n", xSecret, liSecret, ledgeTok)

	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Shutdown(sctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	evs, rawBodies, authErrs := fake.snapshot()
	if authErrs != 0 {
		t.Fatalf("unexpected auth errors: %d", authErrs)
	}
	if len(evs) == 0 {
		t.Fatal("expected events delivered to fake Ledge")
	}

	var sawLoginTrace, saw5xxError, sawDispatcherLog bool
	for _, ev := range evs {
		app, _ := ev.Attributes["app"].(map[string]any)
		if app["name"] != "xpost" || app["env"] != "staging" {
			t.Errorf("unexpected app metadata on %q: %#v", ev.Message, app)
		}
		if ev.Attributes["http.path"] == "/login" && ev.Attributes["http.method"] == "GET" && ev.Attributes["http.status"] == float64(200) {
			if ev.TraceID == "" || ev.SpanID == "" {
				t.Errorf("HTTP trace missing trace_id/span_id: %+v", ev)
			}
			sawLoginTrace = true
		}
		if ev.Attributes["exception.type"] == "HTTP5xxError" && ev.Attributes["http.path"] == "/healthz" && ev.Attributes["http.status"] == float64(503) {
			if ev.SeverityText != "ERROR" {
				t.Errorf("5xx severity = %q, want ERROR", ev.SeverityText)
			}
			saw5xxError = true
		}
		if strings.Contains(ev.Message, "xpost dispatch: retry failed") && strings.Contains(ev.Message, "[REDACTED]") {
			sawDispatcherLog = true
		}
	}
	if !sawLoginTrace {
		t.Errorf("missing HTTP trace for GET /login 200; events=%+v", evs)
	}
	if !saw5xxError {
		t.Errorf("missing HTTP5xxError event for GET /healthz 503; events=%+v", evs)
	}
	if !sawDispatcherLog {
		t.Errorf("missing scrubbed dispatcher log line; events=%+v", evs)
	}

	for _, raw := range rawBodies {
		for _, sec := range []string{ledgeTok, xSecret, liSecret} {
			if strings.Contains(raw, sec) {
				t.Fatalf("secret %q leaked in Ledge batch payload: %s", sec, raw)
			}
		}
	}
}

func TestLedgeServeEndToEndWiring(t *testing.T) {
	dbp := testEnv(t)
	fakeXEnv(t)

	const (
		ledgeTok = "example-ledge-serve-token"
		xSecret  = "example-x-serve-client-secret"
		liSecret = "example-li-serve-client-secret"
	)
	fake := newFakeLedgeServer(t, ledgeTok)
	t.Setenv("LEDGE_INGEST_URL", fake.srv.URL+ledgesdk.NativePath)
	t.Setenv("LEDGE_INGEST_TOKEN_FILE", writeTempTokenFile(t, ledgeTok))
	t.Setenv("LEDGE_ENV", "test")
	t.Setenv("XPOST_X_CLIENT_SECRET", xSecret)
	t.Setenv("XPOST_LINKEDIN_ENABLED", "1")
	t.Setenv("XPOST_LI_CLIENT_ID", "example-li-client-id")
	t.Setenv("XPOST_LI_CLIENT_SECRET", liSecret)

	// Hook startDispatcher to emit a dispatcher line through the wired logOut.
	oldDisp := startDispatcher
	startDispatcher = func(_ context.Context, _ *store.Store, _ string, _ *xauth.Manager, _ *time.Location, logw io.Writer, _ chan struct{}, _ blog.Publisher) <-chan struct{} {
		fmt.Fprintf(logw, "xpost dispatch: sample error x=%s li=%s\n", xSecret, liSecret)
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	t.Cleanup(func() { startDispatcher = oldDisp })

	// Pick a free loopback address for serve.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errw syncBuf
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{
			"serve",
			"-addr", addr,
			"-db", dbp,
			"-base-url", "http://localhost:8090",
			"-insecure-cookies",
			"-fake-poster",
		}, &out, &errw)
	}()

	deadline := time.After(10 * time.Second)
	for {
		select {
		case code := <-done:
			t.Fatalf("serve exited early with code %d: %s", code, errw.String())
		case <-deadline:
			t.Fatalf("serve did not start: %s", errw.String())
		case <-time.After(20 * time.Millisecond):
			if strings.Contains(errw.String(), " listening on ") {
				goto listening
			}
		}
	}

listening:
	resp, err := http.Get("http://" + addr + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
	}

	cancel()
	code := <-done
	if code != 0 {
		t.Fatalf("serve exited %d: %s", code, errw.String())
	}

	evs, rawBodies, authErrs := fake.snapshot()
	if authErrs != 0 {
		t.Fatalf("unexpected auth errors: %d", authErrs)
	}
	var sawHTTP, sawDispatch bool
	for _, ev := range evs {
		if ev.Attributes["http.path"] == "/login" && ev.Attributes["http.status"] == float64(200) {
			sawHTTP = true
		}
		if strings.Contains(ev.Message, "xpost dispatch: sample error") && strings.Contains(ev.Message, "[REDACTED]") {
			sawDispatch = true
		}
	}
	if !sawHTTP {
		t.Errorf("serve did not ship HTTP request trace to Ledge; events=%+v", evs)
	}
	if !sawDispatch {
		t.Errorf("serve did not ship scrubbed dispatcher log to Ledge; events=%+v", evs)
	}
	for _, raw := range rawBodies {
		for _, sec := range []string{ledgeTok, xSecret, liSecret, os.Getenv("XPOST_KEY")} {
			if sec != "" && strings.Contains(raw, sec) {
				t.Fatalf("secret leaked in Ledge payload: %s", raw)
			}
		}
	}
}
