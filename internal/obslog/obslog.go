// Package obslog provides vendor-neutral structured JSON logging (built on
// log/slog), pre-emission secret redaction, stdlib log bridging, and HTTP
// trace/error middleware compatible with W3C Trace Context and newline-delimited
// JSON log shippers.
package obslog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// FormatText keeps existing plain-text stderr output unchanged.
	FormatText = "text"
	// FormatJSON emits one UTF-8 JSON object per line matching slog.NewJSONHandler.
	FormatJSON = "json"

	// LevelTrace is below slog.LevelDebug.
	LevelTrace = slog.LevelDebug - 4
	// LevelFatal is above slog.LevelError.
	LevelFatal = slog.LevelError + 4

	maxMsgBytes    = 16384
	maxStringBytes = 8192
	maxStackBytes  = 6000
	maxNesting     = 8
	maxResolve     = 32
)

// ParseFormat validates a log format value ("text" or "json"; empty defaults to "text").
func ParseFormat(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", FormatText:
		return FormatText, nil
	case FormatJSON:
		return FormatJSON, nil
	default:
		return "", fmt.Errorf("must be %s or %s", FormatText, FormatJSON)
	}
}

// ParseLevel validates a log level value (empty defaults to info).
func ParseLevel(v string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "trace":
		return LevelTrace, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error", "err":
		return slog.LevelError, nil
	case "fatal":
		return LevelFatal, nil
	default:
		return slog.LevelInfo, fmt.Errorf("must be one of trace, debug, info, warn, error, fatal")
	}
}

// Config configures a Logger.
type Config struct {
	Format  string
	Level   string
	Output  io.Writer
	Secrets []string
}

// Logger manages structured JSON or plain-text logging, redaction, stdlib log
// bridging, and HTTP observability middleware.
type Logger struct {
	format  string
	level   slog.Level
	out     io.Writer
	secrets []string
	handler slog.Handler
	slogger *slog.Logger
}

// New constructs a Logger from cfg.
func New(cfg Config) (*Logger, error) {
	format, err := ParseFormat(cfg.Format)
	if err != nil {
		return nil, err
	}
	level, err := ParseLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	out := cfg.Output
	if out == nil {
		out = os.Stderr
	}
	secrets := normalizeSecrets(cfg.Secrets)
	l := &Logger{
		format:  format,
		level:   level,
		out:     out,
		secrets: secrets,
	}
	if format == FormatJSON {
		base := slog.NewJSONHandler(out, &slog.HandlerOptions{
			Level:       level,
			ReplaceAttr: formatJSONAttr,
		})
		l.handler = &redactingHandler{
			base:     base,
			minLevel: level,
			secrets:  secrets,
		}
		l.slogger = slog.New(l.handler)
	} else {
		l.handler = slog.NewTextHandler(out, &slog.HandlerOptions{Level: level})
		l.slogger = slog.New(l.handler)
	}
	return l, nil
}

// IsJSON reports whether JSON logging is enabled.
func (l *Logger) IsJSON() bool { return l != nil && l.format == FormatJSON }

// Handler returns the underlying slog.Handler.
func (l *Logger) Handler() slog.Handler { return l.handler }

// Slog returns the configured *slog.Logger.
func (l *Logger) Slog() *slog.Logger { return l.slogger }

// InstallDefault bridges slog.Default() and stdlib log output to JSON when
// JSON mode is enabled. In text mode it is a no-op. The returned function
// restores the previous global loggers.
func (l *Logger) InstallDefault() func() {
	if !l.IsJSON() {
		return func() {}
	}
	prevSlog := slog.Default()
	prevLogOut := log.Writer()
	prevLogFlags := log.Flags()

	slog.SetDefault(l.slogger)
	log.SetFlags(0)
	log.SetOutput(l.LineWriter("stdlib"))

	return func() {
		slog.SetDefault(prevSlog)
		log.SetFlags(prevLogFlags)
		log.SetOutput(prevLogOut)
	}
}

// LineWriter returns an io.Writer that bridges newline-delimited log output
// into structured JSON records in JSON mode, or returns the underlying output
// writer unchanged in text mode.
func (l *Logger) LineWriter(component string) io.Writer {
	if !l.IsJSON() {
		return l.out
	}
	return &lineBridgeWriter{
		handler:   l.handler,
		component: component,
	}
}

// FailLogWriter returns an io.Writer for auth failure lines (fail2ban format).
// In text mode it returns the underlying output writer unchanged. In JSON mode
// it emits structured WARN JSON lines whose msg preserves the exact fail2ban
// line so both fail2ban filters and JSON log shippers parse it cleanly.
func (l *Logger) FailLogWriter() io.Writer {
	if !l.IsJSON() {
		return l.out
	}
	return &lineBridgeWriter{
		handler:   l.handler,
		component: "auth",
		failLog:   true,
	}
}

// --- W3C Trace Context ---

type traceCtxKey struct{}

type traceContext struct {
	traceID      string
	spanID       string
	parentSpanID string
	flags        string
}

// WithTrace attaches W3C trace_id (32 lowercase hex) and span_id (16 lowercase
// hex) to ctx. Invalid trace IDs leave ctx unchanged.
func WithTrace(ctx context.Context, traceID, spanID string) context.Context {
	return withTraceContext(ctx, traceID, spanID, "", "01")
}

func withTraceContext(ctx context.Context, traceID, spanID, parentSpanID, flags string) context.Context {
	traceID = strings.ToLower(strings.TrimSpace(traceID))
	spanID = strings.ToLower(strings.TrimSpace(spanID))
	parentSpanID = strings.ToLower(strings.TrimSpace(parentSpanID))
	flags = strings.ToLower(strings.TrimSpace(flags))
	if !validHexID(traceID, 32) {
		return ctx
	}
	if !validHexID(spanID, 16) {
		spanID = ""
	}
	if !validHexID(parentSpanID, 16) {
		parentSpanID = ""
	}
	if !validHexBytes(flags, 2) {
		flags = "01"
	}
	return context.WithValue(ctx, traceCtxKey{}, traceContext{
		traceID:      traceID,
		spanID:       spanID,
		parentSpanID: parentSpanID,
		flags:        flags,
	})
}

// TraceFromContext returns the W3C trace_id and span_id stored in ctx, if any.
func TraceFromContext(ctx context.Context) (traceID, spanID string) {
	if ctx == nil {
		return "", ""
	}
	tc, ok := ctx.Value(traceCtxKey{}).(traceContext)
	if !ok {
		return "", ""
	}
	return tc.traceID, tc.spanID
}

// TraceparentFromContext returns a W3C traceparent header value ("00-<trace_id>-<span_id>-<flags>")
// for ctx, or "" if ctx has no complete trace context.
func TraceparentFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	tc, ok := ctx.Value(traceCtxKey{}).(traceContext)
	if !ok || tc.traceID == "" || tc.spanID == "" {
		return ""
	}
	flags := tc.flags
	if flags == "" {
		flags = "01"
	}
	return "00-" + tc.traceID + "-" + tc.spanID + "-" + flags
}

// InjectTraceparent sets the W3C traceparent header on h from ctx if present.
func InjectTraceparent(ctx context.Context, h http.Header) {
	if h == nil {
		return
	}
	if tp := TraceparentFromContext(ctx); tp != "" {
		h.Set("traceparent", tp)
	}
}

// ParseTraceparent parses a W3C traceparent header ("version-traceid-parentid-flags").
func ParseTraceparent(raw string) (traceID, parentSpanID, flags string, ok bool) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) != 4 {
		return "", "", "", false
	}
	ver := strings.ToLower(parts[0])
	tid := strings.ToLower(parts[1])
	pid := strings.ToLower(parts[2])
	fl := strings.ToLower(parts[3])
	if !validHexBytes(ver, 2) || ver == "ff" {
		return "", "", "", false
	}
	if !validHexID(tid, 32) || !validHexID(pid, 16) || !validHexBytes(fl, 2) {
		return "", "", "", false
	}
	return tid, pid, fl, true
}

func validHexBytes(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validHexID(s string, wantLen int) bool {
	if !validHexBytes(s, wantLen) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		b[0] = 1
	}
	allZero := true
	for _, v := range b {
		if v != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		b[len(b)-1] = 1
	}
	return hex.EncodeToString(b)
}

// --- HTTP Middleware ---

// WrapHTTP wraps next to parse/propagate W3C traceparent into trace_id and
// span_id, strip query strings and redact setup tokens from logged paths, log
// structured HTTP outcomes including 5xx errors, and recover panics with flat
// dotted exception.* attributes. In text mode or when next is nil, WrapHTTP
// returns next unchanged.
func (l *Logger) WrapHTTP(next http.Handler) http.Handler {
	if !l.IsJSON() || next == nil {
		return next
	}
	h := l.handler
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		traceID, parentSpanID, flags, ok := ParseTraceparent(r.Header.Get("traceparent"))
		if !ok {
			traceID = randomHex(16)
			parentSpanID = ""
			flags = "01"
		}
		spanID := randomHex(8)
		ctx := withTraceContext(r.Context(), traceID, spanID, parentSpanID, flags)
		r = r.WithContext(ctx)

		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		path := sanitizeHTTPPath(r.URL.Path)

		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				stack := truncateUTF8(string(debug.Stack()), maxStackBytes)
				errRec := slog.NewRecord(time.Now().UTC().Truncate(time.Microsecond), LevelFatal, fmt.Sprintf("http panic on %s %s: %v", r.Method, path, rec), 0)
				errRec.AddAttrs(
					slog.String("exception.type", "panic"),
					slog.String("exception.message", fmt.Sprintf("%v", rec)),
					slog.String("exception.stacktrace", stack),
					slog.String("http.method", r.Method),
					slog.String("http.path", path),
					slog.Int("http.status", http.StatusInternalServerError),
					slog.Int64("http.duration_ms", time.Since(start).Milliseconds()),
				)
				if parentSpanID != "" {
					errRec.AddAttrs(slog.String("parent_span_id", parentSpanID))
				}
				_ = h.Handle(ctx, errRec)
				if !sw.wroteHeader {
					http.Error(sw, "Internal Server Error", http.StatusInternalServerError)
				}
			}
		}()

		next.ServeHTTP(sw, r)

		status := sw.status
		if status < 400 && isQuietPath(path) {
			return
		}

		durMS := time.Since(start).Milliseconds()
		lvl := slog.LevelInfo
		switch {
		case status >= 500:
			lvl = slog.LevelError
		case status >= 400:
			lvl = slog.LevelWarn
		}
		if !h.Enabled(ctx, lvl) {
			return
		}

		msg := fmt.Sprintf("%s %s %d", r.Method, path, status)
		rec := slog.NewRecord(time.Now().UTC().Truncate(time.Microsecond), lvl, msg, 0)
		rec.AddAttrs(
			slog.String("http.method", r.Method),
			slog.String("http.path", path),
			slog.Int("http.status", status),
			slog.Int64("http.bytes", sw.bytes),
			slog.Int64("http.duration_ms", durMS),
		)
		if parentSpanID != "" {
			rec.AddAttrs(slog.String("parent_span_id", parentSpanID))
		}
		if status >= 500 {
			rec.AddAttrs(
				slog.String("exception.type", "HTTP5xxError"),
				slog.String("exception.message", fmt.Sprintf("%s %s returned %d", r.Method, path, status)),
			)
		}
		_ = h.Handle(ctx, rec)
	})
}

func sanitizeHTTPPath(path string) string {
	if path == "" {
		return "/"
	}
	// Never log one-time owner setup tokens in /setup/{token}.
	if strings.HasPrefix(path, "/setup/") && path != "/setup/passkey" {
		return "/setup/[REDACTED]"
	}
	return path
}

func isQuietPath(path string) bool {
	switch path {
	case "/health", "/healthz", "/api/health", "/favicon.ico", "/robots.txt":
		return true
	}
	return strings.HasPrefix(path, "/assets/") ||
		strings.HasPrefix(path, "/static/") ||
		strings.HasPrefix(path, "/media/")
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("obslog: hijacker not supported")
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// --- Redacting slog.Handler ---

var sensitiveKeyFragments = []string{
	"password",
	"secret",
	"token",
	"authorization",
	"cookie",
	"header",
	"body",
	"credential",
	"api_key",
	"apikey",
	"private_key",
	"passphrase",
}

var (
	authHeaderRE  = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(?:bearer|basic)\s+\S+`)
	bearerTokenRE = regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{8,}`)
	xpostCookieRE = regexp.MustCompile(`(?i)\b(xpost_session|xpost_csrf|xpost_wa)=[^\s;,"']+`)
	cookieHdrRE   = regexp.MustCompile(`(?i)\b(set-cookie|cookie)(\s*[:=]\s*)[^\r\n]+`)
)

func formatJSONAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		if a.Value.Kind() == slog.KindTime {
			return slog.Time(slog.TimeKey, a.Value.Time().UTC().Truncate(time.Microsecond))
		}
	case slog.LevelKey:
		if lvl, ok := a.Value.Any().(slog.Level); ok {
			switch {
			case lvl >= LevelFatal:
				return slog.String(slog.LevelKey, "FATAL")
			case lvl <= LevelTrace:
				return slog.String(slog.LevelKey, "TRACE")
			}
		}
	}
	return a
}

type groupedAttrs struct {
	groups []string
	attrs  []slog.Attr
}

type redactingHandler struct {
	base     slog.Handler
	minLevel slog.Level
	secrets  []string
	groups   []string
	dropAll  bool
	pre      []groupedAttrs
}

func (h *redactingHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.minLevel
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.dropAll || len(attrs) == 0 {
		return h
	}
	clean := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if ca, ok := sanitizeAttr(a, h.secrets, 1+len(h.groups)); ok {
			clean = append(clean, ca)
		}
	}
	if len(clean) == 0 {
		return h
	}
	pre := make([]groupedAttrs, len(h.pre)+1)
	copy(pre, h.pre)
	grpCopy := append([]string(nil), h.groups...)
	pre[len(h.pre)] = groupedAttrs{groups: grpCopy, attrs: clean}
	return &redactingHandler{
		base:     h.base,
		minLevel: h.minLevel,
		secrets:  h.secrets,
		groups:   h.groups,
		dropAll:  h.dropAll,
		pre:      pre,
	}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	if h.dropAll || name == "" {
		return h
	}
	if len(h.groups) >= maxNesting-1 || shouldDropKey(name, h.secrets) {
		return &redactingHandler{
			base:     h.base,
			minLevel: h.minLevel,
			secrets:  h.secrets,
			groups:   h.groups,
			dropAll:  true,
			pre:      h.pre,
		}
	}
	groups := make([]string, len(h.groups)+1)
	copy(groups, h.groups)
	groups[len(h.groups)] = name
	return &redactingHandler{
		base:     h.base,
		minLevel: h.minLevel,
		secrets:  h.secrets,
		groups:   groups,
		dropAll:  false,
		pre:      h.pre,
	}
}

func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	if !h.Enabled(ctx, r.Level) {
		return nil
	}
	t := r.Time
	if t.IsZero() {
		t = time.Now()
	}
	t = t.UTC().Truncate(time.Microsecond)
	msg := scrubString(r.Message, h.secrets, maxMsgBytes)
	out := slog.NewRecord(t, r.Level, msg, r.PC)

	var hasTraceID bool
	for _, g := range h.pre {
		if len(g.groups) == 0 {
			for _, a := range g.attrs {
				if a.Key == "trace_id" {
					hasTraceID = true
				}
			}
		}
	}

	var recAttrs []slog.Attr
	if !h.dropAll {
		r.Attrs(func(a slog.Attr) bool {
			if ca, ok := sanitizeAttr(a, h.secrets, 1+len(h.groups)); ok {
				if len(h.groups) == 0 && ca.Key == "trace_id" {
					hasTraceID = true
				}
				recAttrs = append(recAttrs, ca)
			}
			return true
		})
	}

	if !hasTraceID {
		if traceID, spanID := TraceFromContext(ctx); traceID != "" {
			out.AddAttrs(slog.String("trace_id", traceID))
			if spanID != "" {
				out.AddAttrs(slog.String("span_id", spanID))
			}
		}
	}

	for _, g := range h.pre {
		out.AddAttrs(wrapInGroups(g.groups, g.attrs)...)
	}
	if len(recAttrs) > 0 {
		out.AddAttrs(wrapInGroups(h.groups, recAttrs)...)
	}

	return h.base.Handle(ctx, out)
}

func wrapInGroups(groups []string, attrs []slog.Attr) []slog.Attr {
	if len(groups) == 0 || len(attrs) == 0 {
		return attrs
	}
	cur := attrs
	for i := len(groups) - 1; i >= 0; i-- {
		cur = []slog.Attr{slog.Attr{Key: groups[i], Value: slog.GroupValue(cur...)}}
	}
	return cur
}

func normalizeSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func shouldDropKey(key string, secrets []string) bool {
	if !utf8.ValidString(key) || len(key) > 128 {
		return true
	}
	lower := strings.ToLower(key)
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	for _, sec := range secrets {
		if strings.Contains(key, sec) {
			return true
		}
	}
	return false
}

func scrubString(s string, secrets []string, limit int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	s = authHeaderRE.ReplaceAllString(s, "${1}[REDACTED]")
	s = bearerTokenRE.ReplaceAllString(s, "${1} [REDACTED]")
	s = cookieHdrRE.ReplaceAllString(s, "${1}${2}[REDACTED]")
	s = xpostCookieRE.ReplaceAllString(s, "${1}=[REDACTED]")
	if limit > 0 && len(s) > limit {
		s = truncateUTF8(s, limit)
	}
	return s
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func resolveLogValue(v slog.Value) (out slog.Value, ok bool) {
	defer func() {
		if recover() != nil {
			out, ok = slog.Value{}, false
		}
	}()
	for i := 0; i < maxResolve; i++ {
		if v.Kind() != slog.KindLogValuer {
			return v, true
		}
		v = v.LogValuer().LogValue()
	}
	return slog.Value{}, false
}

func sanitizeAttr(a slog.Attr, secrets []string, depth int) (slog.Attr, bool) {
	if a.Equal(slog.Attr{}) {
		return slog.Attr{}, false
	}
	v, ok := resolveLogValue(a.Value)
	if !ok {
		return slog.Attr{}, false
	}
	if v.Kind() == slog.KindGroup {
		members := v.Group()
		if len(members) == 0 {
			return slog.Attr{}, false
		}
		if a.Key == "" {
			clean := make([]slog.Attr, 0, len(members))
			for _, m := range members {
				if cm, ok := sanitizeAttr(m, secrets, depth); ok {
					clean = append(clean, cm)
				}
			}
			if len(clean) == 0 {
				return slog.Attr{}, false
			}
			return slog.Attr{Value: slog.GroupValue(clean...)}, true
		}
		if depth >= maxNesting || shouldDropKey(a.Key, secrets) {
			return slog.Attr{}, false
		}
		clean := make([]slog.Attr, 0, len(members))
		for _, m := range members {
			if cm, ok := sanitizeAttr(m, secrets, depth+1); ok {
				clean = append(clean, cm)
			}
		}
		if len(clean) == 0 {
			return slog.Attr{}, false
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}, true
	}
	if a.Key == "" || shouldDropKey(a.Key, secrets) {
		return slog.Attr{}, false
	}
	sv, ok := sanitizeValue(v, secrets)
	if !ok {
		return slog.Attr{}, false
	}
	return slog.Attr{Key: a.Key, Value: sv}, true
}

func sanitizeValue(v slog.Value, secrets []string) (slog.Value, bool) {
	switch v.Kind() {
	case slog.KindString:
		return slog.StringValue(scrubString(v.String(), secrets, maxStringBytes)), true
	case slog.KindBool, slog.KindInt64, slog.KindUint64, slog.KindDuration:
		return v, true
	case slog.KindFloat64:
		f := v.Float64()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return slog.Value{}, false
		}
		return v, true
	case slog.KindTime:
		return slog.TimeValue(v.Time().UTC().Truncate(time.Microsecond)), true
	case slog.KindAny:
		raw := v.Any()
		if raw == nil {
			return v, true
		}
		switch x := raw.(type) {
		case error:
			return slog.StringValue(scrubString(x.Error(), secrets, maxStringBytes)), true
		case string:
			return slog.StringValue(scrubString(x, secrets, maxStringBytes)), true
		case fmt.Stringer:
			return slog.StringValue(scrubString(x.String(), secrets, maxStringBytes)), true
		case []string:
			cp := make([]string, len(x))
			for i, s := range x {
				cp[i] = scrubString(s, secrets, maxStringBytes)
			}
			return slog.AnyValue(cp), true
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return v, true
		case float32:
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return slog.Value{}, false
			}
			return v, true
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) {
				return slog.Value{}, false
			}
			return v, true
		default:
			// Never serialize arbitrary struct/map fields that may contain secrets.
			return slog.StringValue(fmt.Sprintf("<%T>", raw)), true
		}
	default:
		return slog.Value{}, false
	}
}

// --- Line Bridge Writer ---

var (
	stdLogTimestampRE = regexp.MustCompile(`^([a-zA-Z0-9._ -]+:\s+)?\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)?\s+`)
	failLineParseRE   = regexp.MustCompile(`^xpost auth: login failed ip=(\S+) reason=(\S+)$`)
)

type lineBridgeWriter struct {
	mu        sync.Mutex
	handler   slog.Handler
	component string
	failLog   bool
	buf       bytes.Buffer
}

func (w *lineBridgeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		b := w.buf.Bytes()
		idx := bytes.IndexByte(b, '\n')
		if idx < 0 {
			if w.buf.Len() > maxMsgBytes {
				line := strings.TrimSpace(w.buf.String())
				w.buf.Reset()
				w.emit(line)
			}
			break
		}
		line := strings.TrimSpace(string(b[:idx]))
		w.buf.Next(idx + 1)
		w.emit(line)
	}
	return len(p), nil
}

func (w *lineBridgeWriter) emit(line string) {
	if line == "" {
		return
	}
	if w.failLog {
		lvl := slog.LevelWarn
		if !w.handler.Enabled(context.Background(), lvl) {
			return
		}
		rec := slog.NewRecord(time.Now().UTC().Truncate(time.Microsecond), lvl, line, 0)
		rec.AddAttrs(slog.String("logger", w.component))
		if m := failLineParseRE.FindStringSubmatch(line); m != nil {
			rec.AddAttrs(
				slog.String("auth.ip", m[1]),
				slog.String("auth.reason", m[2]),
			)
		}
		_ = w.handler.Handle(context.Background(), rec)
		return
	}

	line = stripStdLogTimestamp(line)
	lvl := inferLineLevel(line)
	if !w.handler.Enabled(context.Background(), lvl) {
		return
	}
	rec := slog.NewRecord(time.Now().UTC().Truncate(time.Microsecond), lvl, line, 0)
	if w.component != "" {
		rec.AddAttrs(slog.String("logger", w.component))
	}
	_ = w.handler.Handle(context.Background(), rec)
}

func stripStdLogTimestamp(line string) string {
	loc := stdLogTimestampRE.FindStringSubmatchIndex(line)
	if loc == nil {
		return line
	}
	prefix := ""
	if loc[2] >= 0 && loc[3] >= 0 {
		prefix = line[loc[2]:loc[3]]
	}
	return prefix + line[loc[1]:]
}

func inferLineLevel(line string) slog.Level {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "panic:") || strings.Contains(lower, "fatal"):
		return LevelFatal
	case strings.Contains(lower, "error") || strings.Contains(lower, "failed"):
		return slog.LevelError
	case strings.Contains(lower, "warn"):
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}
