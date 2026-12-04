// Package ops implements the operations endpoints served on
// METRICS_LISTEN_ADDR: /healthz, /readyz and /metrics. They are never exposed
// through the ingress.
package ops

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/team6083/partbook/internal/httpx"
)

// ReadyTimeout bounds the dependency check performed by /readyz.
const ReadyTimeout = 2 * time.Second

// Pinger checks a dependency (MongoDB).
type Pinger interface {
	Ping(ctx context.Context) error
}

// Server holds the readiness state and the metrics registry.
type Server struct {
	pinger   Pinger
	notReady atomic.Bool
	reg      *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	logger   *slog.Logger
}

// New creates the ops handler set. It uses its own registry (not the global
// one) with the Go and process collectors.
func New(p Pinger, logger *slog.Logger) *Server {
	reg := prometheus.NewRegistry()
	s := &Server{
		pinger: p, reg: reg, logger: logger,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "partbook_http_requests_total",
			Help: "HTTP requests handled by the API, by route pattern, method and status.",
		}, []string{"route", "method", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "partbook_http_request_duration_seconds",
			Help:    "HTTP request duration of the API in seconds, by route pattern and method.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route", "method"}),
	}
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), s.requests, s.duration)
	return s
}

// Observe records one finished API request.
func (s *Server) Observe(o httpx.Observation) {
	s.requests.WithLabelValues(o.Route, o.Method, strconv.Itoa(o.Status)).Inc()
	s.duration.WithLabelValues(o.Route, o.Method).Observe(o.Duration.Seconds())
}

// SetNotReady makes /readyz return 503 from now on (shutdown has begun).
func (s *Server) SetNotReady() { s.notReady.Store(true) }

// Handler returns the ops mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.LabelRoute(r)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
	return httpx.Chain(mux,
		httpx.RequestID(),
		httpx.Instrument(httpx.InstrumentOptions{
			Logger: s.logger,
			// Successful probes and scrapes would drown the log.
			SkipLog: func(r *http.Request, status int) bool {
				return status < 400 && (httpx.IsHealthPath(r.URL.Path) || r.URL.Path == "/metrics")
			},
		}),
		httpx.Recover(),
	)
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	httpx.LabelRoute(r)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.notReady.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("shutting down\n"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ReadyTimeout)
	defer cancel()
	if err := s.pinger.Ping(ctx); err != nil {
		s.logger.Warn("readiness check failed", "error", err.Error())
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("mongodb unavailable\n"))
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}
