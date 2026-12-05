package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

const parentTrace = "4bf92f3577b34da6a3ce929d0e0e4736"

// do sends one request through observe(h) and returns the response and the
// decoded log lines.
func do(t *testing.T, h http.Handler, req *http.Request) (*httptest.ResponseRecorder, []map[string]any) {
	t.Helper()
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	observe(slog.New(slog.NewJSONHandler(&logs, nil)), h).ServeHTTP(rec, req)
	return rec, decodeLogs(t, logs.String())
}

func decodeLogs(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		var entry map[string]any
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		if err := decoder.Decode(&entry); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		lines = append(lines, entry)
	}
	return lines
}

// logInt requires the field to be a JSON integer, not just a number that
// happens to decode into float64.
func logInt(t *testing.T, entry map[string]any, key string) int64 {
	t.Helper()
	number, ok := entry[key].(json.Number)
	if !ok {
		t.Fatalf("%s is not a JSON number: %v", key, entry[key])
	}
	value, err := number.Int64()
	if err != nil {
		t.Fatalf("%s = %q is not an integer: %v", key, number, err)
	}
	return value
}

func accessLog(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, l := range lines {
		if l["msg"] == "request" {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one access log line, got %d: %v", len(found), lines)
	}
	return found[0]
}

var hello = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello") })

func TestObserveLogsOneLinePerRequest(t *testing.T) {
	req := httptest.NewRequest("GET", "/v1/things?email=someone@example.com", nil)
	req.Header.Set("Authorization", "Bearer rf_secret_value")
	rec, lines := do(t, hello, req)

	id := rec.Header().Get("X-Request-ID")
	if !hex32.MatchString(id) {
		t.Fatalf("generated request ID %q is not 32 hex chars", id)
	}
	entry := accessLog(t, lines)
	for key, want := range map[string]string{
		"level": "INFO", "method": "GET", "path": "/v1/things", "request_id": id,
	} {
		if entry[key] != want {
			t.Errorf("%s = %v, want %v", key, entry[key], want)
		}
	}
	if got := logInt(t, entry, "status"); got != 200 {
		t.Errorf("status = %d, want 200", got)
	}
	if got := logInt(t, entry, "bytes"); got != 5 {
		t.Errorf("bytes = %d, want 5", got)
	}
	if got := logInt(t, entry, "duration_us"); got < 0 {
		t.Errorf("duration_us = %d, want a non-negative integer", got)
	}
	if !hex32.MatchString(entry["trace_id"].(string)) {
		t.Errorf("trace_id %v is not 32 hex chars", entry["trace_id"])
	}
	raw, _ := json.Marshal(lines)
	for _, secret := range []string{"someone@example.com", "rf_secret_value"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("logs contain %q: %s", secret, raw)
		}
	}
}

func TestObserveDurationUsesMicroseconds(t *testing.T) {
	const sleep = 1500 * time.Microsecond
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(sleep)
	})
	minimum := int64(sleep / time.Microsecond)
	maximum := int64(100 * sleep / time.Microsecond)
	subMillisecond := false
	for i := 0; i < 5; i++ {
		_, lines := do(t, h, httptest.NewRequest("GET", "/", nil))
		got := logInt(t, accessLog(t, lines), "duration_us")
		if got < minimum || got > maximum {
			t.Fatalf("duration_us = %d, want between %d and %d microseconds", got, minimum, maximum)
		}
		if got%1000 != 0 {
			subMillisecond = true
		}
	}
	if !subMillisecond {
		t.Fatal("duration_us has only millisecond resolution")
	}
}

func TestObserveRequestID(t *testing.T) {
	for name, tc := range map[string]struct {
		header string
		keep   bool
	}{
		"plain id kept":     {"client-123_abc.def", true},
		"newline replaced":  {"abc\ninjected", false},
		"spaces replaced":   {"two words", false},
		"too long replaced": {strings.Repeat("a", 129), false},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("X-Request-ID", tc.header)
			rec, lines := do(t, hello, req)
			got := rec.Header().Get("X-Request-ID")
			if tc.keep != (got == tc.header) {
				t.Fatalf("request ID = %q (header %q), keep = %v", got, tc.header, tc.keep)
			}
			if !tc.keep && !hex32.MatchString(got) {
				t.Fatalf("replacement %q is not 32 hex chars", got)
			}
			if accessLog(t, lines)["request_id"] != got {
				t.Fatal("log and response disagree on request_id")
			}
		})
	}
}

func TestObserveTraceparent(t *testing.T) {
	for name, tc := range map[string]struct {
		header  string
		inherit bool
	}{
		"valid":            {"00-" + parentTrace + "-00f067aa0ba902b7-01", true},
		"missing":          {"", false},
		"version ff":       {"ff-" + parentTrace + "-00f067aa0ba902b7-01", false},
		"zero trace id":    {"00-" + strings.Repeat("0", 32) + "-00f067aa0ba902b7-01", false},
		"zero parent id":   {"00-" + parentTrace + "-" + strings.Repeat("0", 16) + "-01", false},
		"uppercase":        {"00-" + strings.ToUpper(parentTrace) + "-00f067aa0ba902b7-01", false},
		"wrong field size": {"00-" + parentTrace + "-00f067aa0ba902-01", false},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			if tc.header != "" {
				req.Header.Set("traceparent", tc.header)
			}
			_, lines := do(t, hello, req)
			got := accessLog(t, lines)["trace_id"].(string)
			if tc.inherit != (got == parentTrace) || !hex32.MatchString(got) {
				t.Fatalf("trace_id = %q, inherit = %v", got, tc.inherit)
			}
		})
	}
}

func TestObserveExposesRequestContext(t *testing.T) {
	var gotTraceparent, gotID string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = Traceparent(r.Context())
		gotID = RequestID(r.Context())
		Logger(r.Context()).Info("handler log")
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-ID", "req-1")
	req.Header.Set("traceparent", "00-"+parentTrace+"-00f067aa0ba902b7-01")
	_, lines := do(t, h, req)

	if gotID != "req-1" {
		t.Errorf("RequestID = %q", gotID)
	}
	parts := strings.Split(gotTraceparent, "-")
	if len(parts) != 4 || parts[1] != parentTrace || parts[2] == "00f067aa0ba902b7" || len(parts[2]) != 16 {
		t.Errorf("Traceparent = %q; want the inherited trace with a new span", gotTraceparent)
	}
	if lines[0]["msg"] != "handler log" || lines[0]["request_id"] != "req-1" || lines[0]["trace_id"] != parentTrace {
		t.Errorf("handler log line lacks request context: %v", lines[0])
	}
}

func TestContextHelpersOutsideRequest(t *testing.T) {
	ctx := context.Background()
	if RequestID(ctx) != "" || Traceparent(ctx) != "" || Logger(ctx) != slog.Default() {
		t.Fatal("helpers must return zero values outside a request")
	}
}

func TestObserveRecoversPanics(t *testing.T) {
	boom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	rec, lines := do(t, boom, httptest.NewRequest("POST", "/explode", nil))

	if rec.Code != 500 || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("response = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "INTERNAL_ERROR" || body["request_id"] != rec.Header().Get("X-Request-ID") {
		t.Fatalf("body = %v", body)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Fatal("response leaks the panic value")
	}
	panicEntry := lines[0]
	if panicEntry["msg"] != "panic" || panicEntry["level"] != "ERROR" ||
		panicEntry["panic_type"] != "string" || panicEntry["stack"] == "" ||
		panicEntry["response_started"] != false {
		t.Fatalf("panic log = %v", panicEntry)
	}
	if _, ok := panicEntry["panic"]; ok {
		t.Fatal("panic log must not include the raw panic value")
	}
	entry := accessLog(t, lines)
	if logInt(t, entry, "status") != 500 || entry["level"] != "ERROR" || entry["failure"] != "panic" {
		t.Fatalf("access log = %v", entry)
	}
}

func TestObserveAbortsPanicAfterHeaders(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		panic("late")
	})
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		observe(slog.New(slog.NewJSONHandler(&logs, nil)), h).
			ServeHTTP(rec, httptest.NewRequest("GET", "/explode", nil))
		t.Fatal("handler panic did not abort the response")
	}()

	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("response = %d %q; the written status must not be overwritten", rec.Code, rec.Body.String())
	}
	raw := logs.String()
	if strings.Contains(raw, "late") {
		t.Fatalf("logs leak the panic value: %s", raw)
	}
	lines := decodeLogs(t, raw)
	panicEntry := lines[0]
	if panicEntry["msg"] != "panic" || panicEntry["panic_type"] != "string" ||
		panicEntry["response_started"] != true || panicEntry["stack"] == "" {
		t.Fatalf("panic log = %v", panicEntry)
	}
	entry := accessLog(t, lines)
	if logInt(t, entry, "status") != 202 || entry["level"] != "ERROR" ||
		entry["failure"] != "panic" || entry["aborted"] != true {
		t.Fatalf("access log = %v", entry)
	}
}

func TestObserveAbortsPanicAfterFlush(t *testing.T) {
	var flushErr error
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flushErr = http.NewResponseController(w).Flush()
		panic("late flush")
	})
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		observe(slog.New(slog.NewJSONHandler(&logs, nil)), h).
			ServeHTTP(rec, httptest.NewRequest("GET", "/stream", nil))
		t.Fatal("handler panic did not abort the flushed response")
	}()

	if flushErr != nil {
		t.Fatalf("Flush: %v", flushErr)
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("response = %d %q; flush starts an empty 200", rec.Code, rec.Body.String())
	}
	raw := logs.String()
	if strings.Contains(raw, "late flush") {
		t.Fatalf("logs leak the panic value: %s", raw)
	}
	lines := decodeLogs(t, raw)
	panicEntry := lines[0]
	if panicEntry["msg"] != "panic" || panicEntry["response_started"] != true {
		t.Fatalf("panic log = %v", panicEntry)
	}
	entry := accessLog(t, lines)
	if logInt(t, entry, "status") != 200 || entry["level"] != "ERROR" ||
		entry["failure"] != "panic" || entry["aborted"] != true {
		t.Fatalf("access log = %v", entry)
	}
}

func TestRecorderTreatsEarlyHintsAsProvisional(t *testing.T) {
	rec := &recorder{ResponseWriter: httptest.NewRecorder()}
	rec.WriteHeader(http.StatusEarlyHints)
	if rec.wroteHeader || rec.status != 0 {
		t.Fatalf("103 marked the final response: status %d, wroteHeader %v", rec.status, rec.wroteHeader)
	}
	rec.WriteHeader(http.StatusOK)
	if !rec.wroteHeader || rec.status != http.StatusOK {
		t.Fatalf("final status = %d, wroteHeader %v", rec.status, rec.wroteHeader)
	}

	switching := &recorder{ResponseWriter: httptest.NewRecorder()}
	switching.WriteHeader(http.StatusSwitchingProtocols)
	if !switching.wroteHeader || switching.status != http.StatusSwitchingProtocols {
		t.Fatalf("101 must be final: status %d, wroteHeader %v", switching.status, switching.wroteHeader)
	}
}

func TestObserveEarlyHintsThenPanic(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusEarlyHints)
		panic("early")
	})
	var logs bytes.Buffer
	srv := httptest.NewServer(observe(slog.New(slog.NewJSONHandler(&logs, nil)), h))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if !strings.Contains(string(body), `"code":"INTERNAL_ERROR"`) {
		t.Fatalf("body = %q; want the complete problem+json response", body)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q", got)
	}
	entry := accessLog(t, decodeLogs(t, logs.String()))
	if logInt(t, entry, "status") != 500 || entry["level"] != "ERROR" || entry["failure"] != "panic" {
		t.Fatalf("access log = %v", entry)
	}
	if _, ok := entry["aborted"]; ok {
		t.Fatal("a provisional 1xx must not abort the final response")
	}
}

type failingFlushWriter struct {
	http.ResponseWriter
}

func (failingFlushWriter) FlushError() error { return errors.New("flush failed") }

func TestObserveAbortsPanicAfterFailedFlush(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).Flush()
		panic("late")
	})
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		observe(slog.New(slog.NewJSONHandler(&logs, nil)), h).
			ServeHTTP(failingFlushWriter{rec}, httptest.NewRequest("GET", "/", nil))
		t.Fatal("handler panic did not abort after a failed flush")
	}()
	entry := accessLog(t, decodeLogs(t, logs.String()))
	if logInt(t, entry, "status") != 200 || entry["level"] != "ERROR" ||
		entry["failure"] != "panic" || entry["aborted"] != true {
		t.Fatalf("access log = %v", entry)
	}
}

func TestObserveRecoversInvalidWriteHeader(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(0) // net/http panics before sending a status.
	})
	var logs bytes.Buffer
	srv := httptest.NewServer(observe(slog.New(slog.NewJSONHandler(&logs, nil)), h))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), `"code":"INTERNAL_ERROR"`) {
		t.Fatalf("response = %d %q; want 500 with problem+json", resp.StatusCode, body)
	}
	entry := accessLog(t, decodeLogs(t, logs.String()))
	if logInt(t, entry, "status") != 500 || entry["failure"] != "panic" {
		t.Fatalf("access log = %v", entry)
	}
}

func TestObserveLogsAbortHandler(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic(http.ErrAbortHandler)
	})
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		observe(slog.New(slog.NewJSONHandler(&logs, nil)), h).
			ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		t.Fatal("http.ErrAbortHandler must propagate to net/http")
	}()
	lines := decodeLogs(t, logs.String())
	entry := accessLog(t, lines)
	if logInt(t, entry, "status") != 200 || entry["level"] != "ERROR" ||
		entry["failure"] != "abort" || entry["aborted"] != true {
		t.Fatalf("access log = %v", entry)
	}
	for _, line := range lines {
		if line["msg"] == "panic" {
			t.Fatalf("abort signal must not be logged as a panic: %v", line)
		}
	}
}

func TestWriteInternalErrorClearsTrailers(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set(http.TrailerPrefix+"X-Leak", "value")
	rec.Header().Set("Content-Length", "1")
	writeInternalError(rec, "req-1")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get(http.TrailerPrefix + "X-Leak"); got != "" {
		t.Fatalf("trailer prefix header survived: %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length survived: %q", got)
	}
}

func TestObserveImplicitStatus(t *testing.T) {
	silent := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	_, lines := do(t, silent, httptest.NewRequest("GET", "/", nil))
	if logInt(t, accessLog(t, lines), "status") != 200 {
		t.Fatal("a handler that writes nothing is logged as 200")
	}
}
