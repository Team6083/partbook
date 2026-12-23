// Package httpx contains the HTTP middleware shared by the API and the ops
// servers: request id, version headers, panic recovery, body limit, CORS and
// the access log / metrics hook.
package httpx

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/requestid"
)

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middleware so that the first one is the outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// RequestID reads X-Request-ID (generating one when absent or unusable),
// stores it in the context and echoes it on the response.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(requestid.Header)
			if !validRequestID(id) {
				id = requestid.New()
			}
			w.Header().Set(requestid.Header, id)
			next.ServeHTTP(w, r.WithContext(requestid.With(r.Context(), id)))
		})
	}
}

// validRequestID accepts printable ASCII up to 128 characters so that a
// client-supplied id cannot inject log lines or headers.
func validRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

// VersionHeaders sets X-App-Version, X-App-Commit and X-Content-Type-Options
// on every response.
func VersionHeaders(version, commit string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-App-Version", version)
			h.Set("X-App-Commit", commit)
			h.Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}
}

// Recover turns a panic into a 500 internal_error response and logs the
// panic and stack with the request id. It must sit inside Instrument so the
// 500 is logged and counted.
func Recover() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				slog.ErrorContext(r.Context(), "panic in handler",
					"request_id", requestid.From(r.Context()),
					"panic", rec, "stack", string(debug.Stack()))
				if sw, ok := w.(interface{ Written() bool }); ok && sw.Written() {
					return
				}
				apierr.Write(w, r, apierr.Internal(errors.New("panic")))
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// MaxBodyBytes is the default request body cap; a route may declare its own.
const MaxBodyBytes = 1 << 20

// MaxBody rejects bodies larger than limit with 413 payload_too_large. A
// declared Content-Length over the limit is rejected up front; chunked or
// understated bodies are cut off while reading and surface as
// *http.MaxBytesError, which DecodeJSON maps to the same 413.
func MaxBody(limit int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > limit {
				apierr.Write(w, r, apierr.PayloadTooLarge("request body exceeds "+strconv.FormatInt(limit>>20, 10)+" MiB"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// CORS enables cross-origin access for the exact origins listed. With no
// origins it is a no-op. Credentials are never allowed.
func CORS(origins []string) Middleware {
	if len(origins) == 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" || !allowed[origin] {
				w.Header().Add("Vary", "Origin")
				next.ServeHTTP(w, r)
				return
			}
			h := w.Header()
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Expose-Headers", "X-App-Version, X-App-Commit, X-Request-ID, ETag, Location")
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-ID, If-Match, If-None-Match")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Observation describes one finished request.
type Observation struct {
	Route    string // matched pattern, or "unmatched"
	Method   string
	Status   int
	Duration time.Duration
}

// InstrumentOptions configures Instrument.
type InstrumentOptions struct {
	Logger *slog.Logger // default: slog.Default()
	// Observe, when set, receives every finished request (metrics).
	Observe func(Observation)
	// SkipLog, when set, suppresses the access log line for a request.
	SkipLog func(r *http.Request, status int) bool
}

// Instrument writes the access log line (msg=http_request) and feeds Observe.
// It never logs the query string, headers or bodies.
func Instrument(opts InstrumentOptions) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			holder := &routeHolder{}
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r.WithContext(withRouteHolder(r.Context(), holder)))
			status := sw.Status()
			elapsed := time.Since(start)
			route := holder.route
			if route == "" {
				route = UnmatchedRoute
			}
			if opts.Observe != nil {
				opts.Observe(Observation{Route: route, Method: r.Method, Status: status, Duration: elapsed})
			}
			if opts.SkipLog != nil && opts.SkipLog(r, status) {
				return
			}
			logger := opts.Logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.LogAttrs(r.Context(), slog.LevelInfo, "http_request",
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", status),
				slog.Int64("duration_ms", elapsed.Milliseconds()),
				slog.String("request_id", requestid.From(r.Context())),
			)
		})
	}
}

// UnmatchedRoute is the route label for requests that matched no route.
const UnmatchedRoute = "unmatched"

type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = http.StatusOK, true
	}
	return w.ResponseWriter.Write(b)
}

// Status returns the status written, 200 if the handler wrote nothing.
func (w *statusWriter) Status() int {
	if !w.wroteHeader {
		return http.StatusOK
	}
	return w.status
}

// Written reports whether the response header has been sent.
func (w *statusWriter) Written() bool { return w.wroteHeader }

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijacking not supported")
}

// IsHealthPath reports whether the path is a health endpoint, for SkipLog.
func IsHealthPath(p string) bool {
	return p == "/healthz" || p == "/readyz" || strings.HasPrefix(p, "/healthz/")
}
