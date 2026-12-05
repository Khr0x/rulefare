package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

const (
	headerRequestID   = "X-Request-ID"
	headerTraceparent = "traceparent"
)

// probePaths are polled every few seconds by orchestrators; their
// successful requests are logged at debug level to keep logs readable.
var probePaths = map[string]bool{"/healthz": true, "/readyz": true}

var (
	// elapsedSince is time.Since, replaceable in tests to pin the duration.
	elapsedSince = time.Since
	// now is time.Now, replaceable in tests to pin the request start.
	now = time.Now
)

// A caller-supplied request ID is kept only if it is short and plain, so it
// cannot inject content into logs or headers.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// W3C Trace Context: version-traceid-parentid-flags, lowercase hex.
var validTraceparent = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

type ctxKey struct{}

// requestInfo is what the middleware attaches to every request context.
type requestInfo struct {
	requestID string
	traceID   string // inherited from a valid traceparent, else new
	spanID    string // always new: this server's span
	logger    *slog.Logger
}

// Logger returns the request-scoped logger, carrying request_id and
// trace_id. Outside a request it returns slog.Default().
func Logger(ctx context.Context) *slog.Logger {
	if info, ok := ctx.Value(ctxKey{}).(*requestInfo); ok {
		return info.logger
	}
	return slog.Default()
}

// RequestID returns the request ID of ctx, or "" outside a request.
func RequestID(ctx context.Context) string {
	if info, ok := ctx.Value(ctxKey{}).(*requestInfo); ok {
		return info.requestID
	}
	return ""
}

// Traceparent returns the W3C traceparent to send on outbound calls made
// while handling ctx, or "" outside a request.
func Traceparent(ctx context.Context) string {
	if info, ok := ctx.Value(ctxKey{}).(*requestInfo); ok {
		return "00-" + info.traceID + "-" + info.spanID + "-01"
	}
	return ""
}

// observe wraps next with request IDs, trace context, one access log line
// per request and panic recovery. It never logs headers, query strings or
// bodies, which may carry credentials or personal data.
func observe(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := now()
		info := &requestInfo{
			requestID: r.Header.Get(headerRequestID),
			traceID:   traceID(r.Header.Get(headerTraceparent)),
			spanID:    randomHex(8),
		}
		if !validRequestID.MatchString(info.requestID) {
			info.requestID = randomHex(16)
		}
		info.logger = logger.With("request_id", info.requestID, "trace_id", info.traceID)
		w.Header().Set(headerRequestID, info.requestID)

		rec := &recorder{ResponseWriter: w}
		var panicked, aborted, abortSignal bool
		defer func() {
			v := recover()
			abortSignal = v == http.ErrAbortHandler
			if abortSignal {
				// net/http's deliberate signal to abort silently. Keep the
				// connection abort, but still record the failed request.
				panicked = true
				aborted = true
			} else if v != nil {
				panicked = true
				aborted = rec.wroteHeader
				info.logger.Error("panic",
					"panic_type", fmt.Sprintf("%T", v),
					"stack", string(debug.Stack()),
					"response_started", aborted,
				)
				if !aborted {
					writeInternalError(rec, info.requestID)
				}
			}
			if !rec.wroteHeader && !abortSignal {
				rec.status = http.StatusOK // net/http's implicit status.
			}
			level := slog.LevelInfo
			switch {
			case panicked:
				level = slog.LevelError
			case probePaths[r.URL.Path] && rec.status < 400:
				level = slog.LevelDebug
			case probePaths[r.URL.Path]:
				level = slog.LevelWarn // Not ready is expected during outages; the check logs why.
			case rec.status >= 500:
				level = slog.LevelError
			}
			attrs := []any{
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"bytes", rec.bytes,
				"duration_us", elapsedSince(start).Microseconds(),
			}
			if panicked {
				failure := "panic"
				if abortSignal {
					failure = "abort"
				}
				attrs = append(attrs, "failure", failure)
				if aborted {
					attrs = append(attrs, "aborted", true)
				}
			}
			info.logger.Log(r.Context(), level, "request", attrs...)
			if abortSignal || aborted {
				// Headers are already on the wire, so a 500 cannot replace
				// them. Abort the connection instead of letting the client
				// accept a truncated 200 as a complete response.
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), ctxKey{}, info)))
	})
}

// traceID keeps the trace ID of a valid traceparent so logs join the
// caller's trace; otherwise it starts a new trace.
func traceID(header string) string {
	m := validTraceparent.FindStringSubmatch(header)
	if m == nil || m[1] == "ff" || m[2] == zeros(32) || m[3] == zeros(16) {
		return randomHex(16)
	}
	return m[2]
}

func zeros(n int) string { return strings.Repeat("0", n) }

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never returns an error.
	return hex.EncodeToString(b)
}

// writeInternalError answers a request whose handler panicked. F2 T3.1
// generalizes this into the API's problem+json errors.
func writeInternalError(w http.ResponseWriter, requestID string) {
	writeProblem(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Internal Server Error", requestID)
}

// writeUnauthorized is the single response for a missing, malformed, unknown
// or revoked API key.
func writeUnauthorized(w http.ResponseWriter, requestID string) {
	writeProblem(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", requestID)
}

func writeProblem(w http.ResponseWriter, status int, code, title, requestID string) {
	writeProblemDetail(w, status, code, title, "", requestID)
}

// writeProblemDetail is writeProblem with an optional human-readable detail.
// Details must not contain credentials or internal infrastructure data.
func writeProblemDetail(w http.ResponseWriter, status int, code, title, detail, requestID string) {
	// A handler may have prepared headers for a response it never completed
	// (for example Content-Length before a panic after 103 Early Hints). They
	// would truncate the problem+json body.
	header := w.Header()
	for _, name := range []string{"Content-Length", "Content-Encoding", "Content-Range", "Trailer", "WWW-Authenticate"} {
		header.Del(name)
	}
	for name := range header {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			header.Del(name)
		}
	}
	header.Set("Content-Type", "application/problem+json")
	header.Set("Cache-Control", "no-store")
	if status == http.StatusUnauthorized {
		header.Set("WWW-Authenticate", "Bearer")
	}
	body := map[string]any{
		"type":       "about:blank",
		"title":      title,
		"status":     status,
		"code":       code,
		"request_id": requestID,
	}
	if detail != "" {
		body["detail"] = detail
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// recorder captures the status and size of a response.
type recorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (r *recorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		// 1xx responses other than 101 are provisional: a final status and
		// body may still follow. Do not mark the response as started.
		r.ResponseWriter.WriteHeader(status)
		return
	}
	// Delegate first: net/http panics on an invalid status before sending a
	// header, and the recovery path must still be able to write the 500.
	r.ResponseWriter.WriteHeader(status)
	if !r.wroteHeader {
		r.status, r.wroteHeader = status, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// FlushError records the implicit 200 that a flush can send before the first
// Write. http.ResponseController calls this method when available. The writer
// may set the 200 and still return a write error, so it is marked before the
// flush is attempted when the underlying writer supports flushing.
func (r *recorder) FlushError() error {
	if !r.wroteHeader && canFlush(r.ResponseWriter) {
		r.status, r.wroteHeader = http.StatusOK, true
	}
	return http.NewResponseController(r.ResponseWriter).Flush()
}

func (r *recorder) Flush() {
	_ = r.FlushError()
}

func canFlush(w http.ResponseWriter) bool {
	if _, ok := w.(interface{ FlushError() error }); ok {
		return true
	}
	if _, ok := w.(http.Flusher); ok {
		return true
	}
	if unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		return canFlush(unwrapper.Unwrap())
	}
	return false
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
