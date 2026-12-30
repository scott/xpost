package obslog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func decodeJSONLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("invalid JSON line %q: %v", line, err)
		}
		out = append(out, obj)
	}
	return out
}

func TestParseFormatAndLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", FormatText},
		{"text", FormatText},
		{" TEXT ", FormatText},
		{"json", FormatJSON},
		{"JSON", FormatJSON},
	} {
		got, err := ParseFormat(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseFormat(%q) = %q, %v; want %q, nil", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Error("expected error for invalid format")
	}

	for _, tc := range []struct {
		in   string
		want slog.Level
	}{
		{"", slog.LevelInfo},
		{"trace", LevelTrace},
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"err", slog.LevelError},
		{"fatal", LevelFatal},
	} {
		got, err := ParseLevel(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v, nil", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseLevel("verbose"); err == nil {
		t.Error("expected error for invalid level")
	}
}

func TestTextModeIsPassthrough(t *testing.T) {
	var buf bytes.Buffer
	l, err := New(Config{Format: FormatText, Output: &buf})
	if err != nil {
		t.Fatal(err)
	}
	if l.IsJSON() {
		t.Fatal("expected IsJSON false in text mode")
	}
	if l.LineWriter("xpost") != &buf {
		t.Fatal("LineWriter should return output unchanged in text mode")
	}
	if l.FailLogWriter() != &buf {
		t.Fatal("FailLogWriter should return output unchanged in text mode")
	}
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	l.WrapHTTP(base).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusNoContent || buf.Len() != 0 {
		t.Fatalf("text mode WrapHTTP changed behavior: code=%d buf=%q", rec.Code, buf.String())
	}
}

func TestJSONContractRedactionAndTraceCorrelation(t *testing.T) {
	const (
		xSecret  = "example-x-secret-999"
		liSecret = "example-li-secret-888"
		master   = "example-master-key-777"
		bearer   = "xpost_tok_abcdefghijklmnop"
		sessVal  = "sess_secret_value_123"
	)
	var buf bytes.Buffer
	l, err := New(Config{
		Format:  FormatJSON,
		Level:   "trace",
		Output:  &buf,
		Secrets: []string{xSecret, liSecret, master},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := WithTrace(context.Background(), "0123456789abcdef0123456789abcdef", "fedcba9876543210")
	type hiddenStruct struct{ Secret string }

	l.Slog().LogAttrs(ctx, slog.LevelError,
		fmt.Sprintf("call failed x=%s li=%s key=%s Authorization: Bearer %s Cookie: xpost_session=%s", xSecret, liSecret, master, bearer, sessVal),
		slog.String("password", "should-drop"),
		slog.String("access_token", "should-drop"),
		slog.String("request_headers", "should-drop"),
		slog.String("cookie_jar", "should-drop"),
		slog.String("request_body", "should-drop"),
		slog.String("safe_err", "wrapped "+xSecret),
		slog.Any("err", errors.New("boom "+liSecret)),
		slog.Any("opaque", hiddenStruct{Secret: "never-dump"}),
		slog.Float64("nan", math.NaN()),
		slog.Group("nested",
			slog.String("client_secret", "drop-nested"),
			slog.String("ok", "kept"),
		),
		slog.Group("headers",
			slog.String("x-custom", "drop-entire-group"),
		),
	)
	l.Slog().WithGroup("sub").InfoContext(ctx, "grouped message", slog.String("k", "v"))
	l.Slog().Log(ctx, LevelTrace, "trace msg")
	l.Slog().Log(ctx, LevelFatal, "fatal msg")

	raw := buf.String()
	for _, forbidden := range []string{xSecret, liSecret, master, bearer, sessVal, "should-drop", "drop-nested", "drop-entire-group", "never-dump"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("secret or sensitive value %q leaked in JSON output: %s", forbidden, raw)
		}
	}

	lines := decodeJSONLines(t, raw)
	if len(lines) != 4 {
		t.Fatalf("got %d JSON lines, want 4: %s", len(lines), raw)
	}

	first := lines[0]
	if _, err := time.Parse(time.RFC3339Nano, first["time"].(string)); err != nil {
		t.Errorf("invalid RFC3339 time: %v", first["time"])
	}
	if first["level"] != "ERROR" {
		t.Errorf("level = %v, want ERROR", first["level"])
	}
	if first["trace_id"] != "0123456789abcdef0123456789abcdef" || first["span_id"] != "fedcba9876543210" {
		t.Errorf("trace fields = %v / %v", first["trace_id"], first["span_id"])
	}
	if !strings.Contains(first["msg"].(string), "[REDACTED]") {
		t.Errorf("expected redacted msg, got %v", first["msg"])
	}
	if first["safe_err"] != "wrapped [REDACTED]" {
		t.Errorf("safe_err = %v", first["safe_err"])
	}
	if first["err"] != "boom [REDACTED]" {
		t.Errorf("err = %v", first["err"])
	}
	if nested, ok := first["nested"].(map[string]any); !ok || nested["ok"] != "kept" || nested["client_secret"] != nil {
		t.Errorf("nested = %#v", first["nested"])
	}
	if _, exists := first["headers"]; exists {
		t.Errorf("sensitive group headers should be dropped: %#v", first["headers"])
	}

	// Grouped handler must still place trace_id and span_id at the JSON root.
	second := lines[1]
	if second["trace_id"] != "0123456789abcdef0123456789abcdef" || second["span_id"] != "fedcba9876543210" {
		t.Errorf("grouped handler root trace missing: %#v", second)
	}
	if sub, ok := second["sub"].(map[string]any); !ok || sub["k"] != "v" {
		t.Errorf("grouped sub = %#v", second["sub"])
	}

	if lines[2]["level"] != "TRACE" {
		t.Errorf("trace level = %v, want TRACE", lines[2]["level"])
	}
	if lines[3]["level"] != "FATAL" {
		t.Errorf("fatal level = %v, want FATAL", lines[3]["level"])
	}
}

func TestWrapHTTPTraceparentQueryStrip5xxAndPanic(t *testing.T) {
	const secretVal = "example-panic-secret"
	var buf bytes.Buffer
	l, err := New(Config{
		Format:  FormatJSON,
		Level:   "info",
		Output:  &buf,
		Secrets: []string{secretVal},
	})
	if err != nil {
		t.Fatal(err)
	}

	const incomingTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingParent = "00f067aa0ba902b7"

	var seenTraceID, seenSpanID, seenTraceparent string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/x/callback", func(w http.ResponseWriter, r *http.Request) {
		seenTraceID, seenSpanID = TraceFromContext(r.Context())
		seenTraceparent = TraceparentFromContext(r.Context())
		l.Slog().InfoContext(r.Context(), "inside handler")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /setup/{tok}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /fail503", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom " + secretVal)
	})

	h := l.WrapHTTP(mux)

	// 1. W3C traceparent propagation + query string stripping.
	req := httptest.NewRequest(http.MethodGet, "/auth/x/callback?code=oauth_code_123&state=state_xyz", nil)
	req.Header.Set("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01")
	req.Header.Set("Authorization", "Bearer header_secret_token_999")
	req.Header.Set("Cookie", "xpost_session=cookie_secret_999")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback code = %d", rec.Code)
	}
	if seenTraceID != incomingTrace {
		t.Fatalf("trace_id = %q, want %q", seenTraceID, incomingTrace)
	}
	if len(seenSpanID) != 16 || seenSpanID == incomingParent {
		t.Fatalf("unexpected span_id %q", seenSpanID)
	}
	if seenTraceparent != "00-"+incomingTrace+"-"+seenSpanID+"-01" {
		t.Fatalf("traceparent = %q", seenTraceparent)
	}

	// 2. Setup token path redaction.
	recSetup := httptest.NewRecorder()
	h.ServeHTTP(recSetup, httptest.NewRequest(http.MethodGet, "/setup/onetime-setup-token-abc", nil))
	if recSetup.Code != http.StatusOK {
		t.Fatalf("setup code = %d", recSetup.Code)
	}

	// 3. 5xx error logging.
	rec503 := httptest.NewRecorder()
	h.ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/fail503?secret=nope", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("fail503 code = %d", rec503.Code)
	}

	// 4. Panic recovery with exception.* flat dotted keys.
	recBoom := httptest.NewRecorder()
	h.ServeHTTP(recBoom, httptest.NewRequest(http.MethodGet, "/boom?tok=abc", nil))
	if recBoom.Code != http.StatusInternalServerError {
		t.Fatalf("boom code = %d, want 500", recBoom.Code)
	}

	raw := buf.String()
	for _, forbidden := range []string{"oauth_code_123", "state_xyz", "header_secret_token_999", "cookie_secret_999", "onetime-setup-token-abc", secretVal} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("sensitive data %q leaked in HTTP logs: %s", forbidden, raw)
		}
	}

	lines := decodeJSONLines(t, raw)
	var sawHandlerLog, sawCallbackHTTP, sawSetupHTTP, saw503, sawPanic bool
	for _, obj := range lines {
		switch obj["msg"] {
		case "inside handler":
			if obj["trace_id"] == incomingTrace && obj["span_id"] == seenSpanID {
				sawHandlerLog = true
			}
		case "GET /auth/x/callback 200":
			if obj["trace_id"] == incomingTrace && obj["span_id"] == seenSpanID && obj["parent_span_id"] == incomingParent && obj["http.path"] == "/auth/x/callback" {
				sawCallbackHTTP = true
			}
		case "GET /setup/[REDACTED] 200":
			if obj["http.path"] == "/setup/[REDACTED]" {
				sawSetupHTTP = true
			}
		case "GET /fail503 503":
			if obj["level"] == "ERROR" && obj["exception.type"] == "HTTP5xxError" && obj["http.path"] == "/fail503" {
				saw503 = true
			}
		default:
			if strings.HasPrefix(fmt.Sprint(obj["msg"]), "http panic on GET /boom:") {
				if obj["level"] == "FATAL" &&
					obj["exception.type"] == "panic" &&
					obj["exception.message"] == "kaboom [REDACTED]" &&
					strings.Contains(fmt.Sprint(obj["exception.stacktrace"]), "goroutine ") &&
					obj["http.path"] == "/boom" &&
					obj["trace_id"] != "" && obj["span_id"] != "" {
					sawPanic = true
				}
			}
		}
	}
	if !sawHandlerLog || !sawCallbackHTTP || !sawSetupHTTP || !saw503 || !sawPanic {
		t.Fatalf("missing expected HTTP log events: handler=%v callback=%v setup=%v 503=%v panic=%v\nraw=%s",
			sawHandlerLog, sawCallbackHTTP, sawSetupHTTP, saw503, sawPanic, raw)
	}
}

func TestInstallDefaultBridgesStdlibLog(t *testing.T) {
	var buf bytes.Buffer
	l, err := New(Config{
		Format:  FormatJSON,
		Level:   "info",
		Output:  &buf,
		Secrets: []string{"stdlib-secret-xyz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	restore := l.InstallDefault()
	defer restore()

	log.Printf("stdlib notice secret=%s", "stdlib-secret-xyz")
	slog.Info("slog notice")

	raw := buf.String()
	if strings.Contains(raw, "stdlib-secret-xyz") {
		t.Fatalf("secret leaked via stdlib log: %s", raw)
	}
	lines := decodeJSONLines(t, raw)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %s", len(lines), raw)
	}
	if lines[0]["msg"] != "stdlib notice secret=[REDACTED]" || lines[0]["logger"] != "stdlib" {
		t.Errorf("stdlib bridged line = %#v", lines[0])
	}
	if lines[1]["msg"] != "slog notice" {
		t.Errorf("slog line = %#v", lines[1])
	}
}
