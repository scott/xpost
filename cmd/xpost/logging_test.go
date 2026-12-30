package main

import (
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
	"testing"
	"time"

	"github.com/scott/xpost/internal/auth"
	"github.com/scott/xpost/internal/blog"
	"github.com/scott/xpost/internal/db"
	"github.com/scott/xpost/internal/obslog"
	"github.com/scott/xpost/internal/secret"
	"github.com/scott/xpost/internal/store"
	"github.com/scott/xpost/internal/web"
	"github.com/scott/xpost/internal/xauth"
)

func parseJSONLogLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("expected valid JSON log line, got %q: %v", line, err)
		}
		for _, k := range []string{"time", "level", "msg"} {
			if _, ok := obj[k]; !ok {
				t.Fatalf("JSON line missing required key %q: %s", k, line)
			}
		}
		out = append(out, obj)
	}
	return out
}

func TestLogFormatDefaultTextAndValidation(t *testing.T) {
	dbp := testEnv(t)
	recordDispatch(t)

	// Default (unset) stays plain text.
	code, logs := serveFor(t, "-db", dbp, "-base-url", "https://post.example.com")
	if code != 0 {
		t.Fatalf("default serve exited %d: %s", code, logs)
	}
	if !strings.Contains(logs, "xpost dev listening on ") {
		t.Fatalf("expected plain-text listening line, got: %s", logs)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			t.Fatalf("unexpected JSON line in default text mode: %s", line)
		}
	}

	// Invalid XPOST_LOG_FORMAT fails closed.
	t.Setenv(EnvLogFormat, "yaml")
	var out, errw syncBuf
	if code := run(context.Background(), []string{"serve", "-addr", "127.0.0.1:0", "-db", dbp, "-base-url", "https://post.example.com"}, &out, &errw); code != 1 || !strings.Contains(errw.String(), EnvLogFormat) {
		t.Fatalf("invalid format: code=%d err=%s", code, errw.String())
	}

	// Invalid XPOST_LOG_LEVEL fails closed.
	t.Setenv(EnvLogFormat, "json")
	t.Setenv(EnvLogLevel, "noisy")
	out = syncBuf{}
	errw = syncBuf{}
	if code := run(context.Background(), []string{"serve", "-addr", "127.0.0.1:0", "-db", dbp, "-base-url", "https://post.example.com"}, &out, &errw); code != 1 || !strings.Contains(errw.String(), EnvLogLevel) {
		t.Fatalf("invalid level: code=%d err=%s", code, errw.String())
	}
}

func TestFailLogCompatibleWithFail2banInTextAndJSONModes(t *testing.T) {
	re, err := auth.Fail2banRegexp(`xpost auth: login failed ip=<HOST> reason=\S+`)
	if err != nil {
		t.Fatal(err)
	}
	hostIdx := re.SubexpIndex("host")

	const wantText = "xpost auth: login failed ip=198.51.100.42 reason=bad_password\n" +
		"xpost auth: login failed ip=2001:db8::1 reason=rate_limited\n"

	for _, format := range []string{obslog.FormatText, obslog.FormatJSON} {
		t.Run(format, func(t *testing.T) {
			var stderr syncBuf
			logger, err := obslog.New(obslog.Config{
				Format: format,
				Level:  "info",
				Output: &stderr,
			})
			if err != nil {
				t.Fatal(err)
			}
			failOut := logger.FailLogWriter()
			auth.WriteFailLine(failOut, "198.51.100.42", "bad_password")
			auth.WriteFailLine(failOut, "2001:db8::1", "rate_limited")

			raw := stderr.String()
			if format == obslog.FormatText {
				if raw != wantText {
					t.Fatalf("text fail log changed:\ngot:  %q\nwant: %q", raw, wantText)
				}
			} else {
				lines := parseJSONLogLines(t, raw)
				if len(lines) != 2 {
					t.Fatalf("expected 2 JSON fail lines, got %d: %s", len(lines), raw)
				}
				if lines[0]["level"] != "WARN" || lines[0]["auth.ip"] != "198.51.100.42" || lines[0]["auth.reason"] != "bad_password" {
					t.Errorf("unexpected first fail JSON: %#v", lines[0])
				}
				if lines[1]["level"] != "WARN" || lines[1]["auth.ip"] != "2001:db8::1" || lines[1]["auth.reason"] != "rate_limited" {
					t.Errorf("unexpected second fail JSON: %#v", lines[1])
				}
			}

			// Fail2ban regex must match every emitted line and extract the exact IP.
			wantIPs := []string{"198.51.100.42", "2001:db8::1"}
			rawLines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
			if len(rawLines) != len(wantIPs) {
				t.Fatalf("got %d lines, want %d: %s", len(rawLines), len(wantIPs), raw)
			}
			for i, line := range rawLines {
				m := re.FindStringSubmatch(line)
				if m == nil {
					t.Fatalf("fail2ban regex did not match %q", line)
				}
				if m[hostIdx] != wantIPs[i] {
					t.Fatalf("fail2ban captured host %q, want %q from %q", m[hostIdx], wantIPs[i], line)
				}
			}
		})
	}
}

func TestJSONModeHTTPTraces5xxPanicsAndSecretRedaction(t *testing.T) {
	const (
		xSecret   = "example-x-client-secret-value"
		liSecret  = "example-li-client-secret-value"
		bearerTok = "xpost_agent_secret_token_999"
	)

	var stderr syncBuf
	logger, err := obslog.New(obslog.Config{
		Format:  obslog.FormatJSON,
		Level:   "info",
		Output:  &stderr,
		Secrets: []string{xSecret, liSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	logOut := logger.LineWriter("xpost")
	failOut := logger.FailLogWriter()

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
		FailLog:     failOut,
		Log:         logOut,
		WrapHandler: logger.WrapHTTP,
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. Normal HTTP request with W3C traceparent and sensitive query params.
	const wantTrace = "0123456789abcdef0123456789abcdef"
	req := httptest.NewRequest(http.MethodGet, "/login?code=oauth-secret-code&state=s1", nil)
	req.Header.Set("traceparent", "00-"+wantTrace+"-0123456789abcdef-01")
	req.Header.Set("Authorization", "Bearer "+bearerTok)
	req.Header.Set("Cookie", "xpost_session=sess_cookie_value_xyz")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login: got %d, want 200", rec.Code)
	}

	// 2. Real 5xx response from web.Server (/healthz when DB is closed).
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	rec503 := httptest.NewRecorder()
	h.ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/healthz?token=nope", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /healthz after DB close: got %d, want 503", rec503.Code)
	}

	// 3. Panic recovery through the same middleware.
	panicHandler := logger.WrapHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("handler exploded with " + xSecret)
	}))
	recPanic := httptest.NewRecorder()
	panicReq := httptest.NewRequest(http.MethodPost, "/internal-boom?secret=hide", nil)
	panicReq.Header.Set("traceparent", "00-"+wantTrace+"-fedcba9876543210-01")
	panicHandler.ServeHTTP(recPanic, panicReq)
	if recPanic.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", recPanic.Code)
	}

	// 4. Dispatcher/log line containing runtime secrets -> scrubbed before emission.
	fmt.Fprintf(logOut, "xpost dispatch: retry failed x=%s li=%s Authorization: Bearer %s\n", xSecret, liSecret, bearerTok)

	raw := stderr.String()
	for _, forbidden := range []string{xSecret, liSecret, bearerTok, "oauth-secret-code", "sess_cookie_value_xyz", "secret=hide", "token=nope"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("sensitive value %q leaked in JSON stderr: %s", forbidden, raw)
		}
	}

	lines := parseJSONLogLines(t, raw)
	var sawLogin, saw503, sawPanic, sawDispatch bool
	for _, obj := range lines {
		if obj["http.path"] == "/login" && obj["http.method"] == "GET" && obj["http.status"] == float64(200) {
			if obj["trace_id"] != wantTrace || len(fmt.Sprint(obj["span_id"])) != 16 {
				t.Errorf("GET /login trace fields wrong: %#v", obj)
			}
			sawLogin = true
		}
		if obj["exception.type"] == "HTTP5xxError" && obj["http.path"] == "/healthz" && obj["http.status"] == float64(503) {
			if obj["level"] != "ERROR" {
				t.Errorf("5xx level = %v, want ERROR", obj["level"])
			}
			saw503 = true
		}
		if obj["exception.type"] == "panic" && obj["http.path"] == "/internal-boom" {
			if obj["level"] != "FATAL" ||
				obj["trace_id"] != wantTrace ||
				obj["exception.message"] != "handler exploded with [REDACTED]" ||
				!strings.Contains(fmt.Sprint(obj["exception.stacktrace"]), "goroutine ") {
				t.Errorf("panic event malformed: %#v", obj)
			}
			sawPanic = true
		}
		if strings.Contains(fmt.Sprint(obj["msg"]), "xpost dispatch: retry failed") && strings.Contains(fmt.Sprint(obj["msg"]), "[REDACTED]") {
			sawDispatch = true
		}
	}
	if !sawLogin || !saw503 || !sawPanic || !sawDispatch {
		t.Fatalf("missing expected JSON events: login=%v 503=%v panic=%v dispatch=%v\nraw=%s",
			sawLogin, saw503, sawPanic, sawDispatch, raw)
	}
}

func TestJSONServeEndToEndWiring(t *testing.T) {
	dbp := testEnv(t)
	fakeXEnv(t)

	const (
		xSecret  = "example-x-serve-client-secret"
		liSecret = "example-li-serve-client-secret"
	)
	t.Setenv(EnvLogFormat, "json")
	t.Setenv(EnvLogLevel, "info")
	t.Setenv("XPOST_X_CLIENT_SECRET", xSecret)
	t.Setenv("XPOST_LINKEDIN_ENABLED", "1")
	t.Setenv("XPOST_LI_CLIENT_ID", "example-li-client-id")
	t.Setenv("XPOST_LI_CLIENT_SECRET", liSecret)

	// Hook startDispatcher to emit a dispatcher line containing secrets.
	oldDisp := startDispatcher
	startDispatcher = func(_ context.Context, _ *store.Store, _ string, _ *xauth.Manager, _ *time.Location, logw io.Writer, _ chan struct{}, _ blog.Publisher) <-chan struct{} {
		fmt.Fprintf(logw, "xpost dispatch: sample error x=%s li=%s\n", xSecret, liSecret)
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	t.Cleanup(func() { startDispatcher = oldDisp })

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
	const wantTrace = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/login?secret=query-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-"+wantTrace+"-bbbbbbbbbbbbbbbb-01")
	resp, err := http.DefaultClient.Do(req)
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

	raw := errw.String()
	for _, sec := range []string{xSecret, liSecret, os.Getenv("XPOST_KEY"), "query-secret"} {
		if sec != "" && strings.Contains(raw, sec) {
			t.Fatalf("secret %q leaked in JSON serve logs: %s", sec, raw)
		}
	}

	lines := parseJSONLogLines(t, raw)
	var sawHTTP, sawDispatch, sawListening bool
	for _, obj := range lines {
		if obj["http.path"] == "/login" && obj["http.status"] == float64(200) && obj["trace_id"] == wantTrace {
			sawHTTP = true
		}
		if strings.Contains(fmt.Sprint(obj["msg"]), "xpost dispatch: sample error") && strings.Contains(fmt.Sprint(obj["msg"]), "[REDACTED]") {
			sawDispatch = true
		}
		if strings.Contains(fmt.Sprint(obj["msg"]), " listening on ") {
			sawListening = true
		}
	}
	if !sawHTTP || !sawDispatch || !sawListening {
		t.Fatalf("missing expected JSON serve events: http=%v dispatch=%v listening=%v\nraw=%s",
			sawHTTP, sawDispatch, sawListening, raw)
	}
}

func TestJSONLogLevelFiltering(t *testing.T) {
	var stderr syncBuf
	logger, err := obslog.New(obslog.Config{
		Format: obslog.FormatJSON,
		Level:  "warn",
		Output: &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	logOut := logger.LineWriter("xpost")
	fmt.Fprintln(logOut, "xpost: informational startup notice")
	fmt.Fprintln(logOut, "xpost: warning rate approaching limit")
	fmt.Fprintln(logOut, "xpost: error database unavailable")

	lines := parseJSONLogLines(t, stderr.String())
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines at level=warn, got %d: %s", len(lines), stderr.String())
	}
	if lines[0]["level"] != "WARN" || lines[1]["level"] != "ERROR" {
		t.Fatalf("unexpected levels: %#v", lines)
	}
}
