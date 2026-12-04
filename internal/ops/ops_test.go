package ops_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/ops"
)

type pinger struct{ err error }

func (p *pinger) Ping(context.Context) error { return p.err }

func get(h http.Handler, path string) (int, string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(b)
}

func TestHealthzAlwaysOK(t *testing.T) {
	p := &pinger{err: errors.New("mongo down")}
	s := ops.New(p, slog.New(slog.DiscardHandler))
	s.SetNotReady()
	if code, _ := get(s.Handler(), "/healthz"); code != 200 {
		t.Fatalf("healthz %d", code)
	}
}

func TestReadyz(t *testing.T) {
	p := &pinger{}
	s := ops.New(p, slog.New(slog.DiscardHandler))
	h := s.Handler()
	if code, _ := get(h, "/readyz"); code != 200 {
		t.Fatalf("ready: %d", code)
	}
	p.err = errors.New("no primary")
	if code, body := get(h, "/readyz"); code != 503 || strings.Contains(body, "no primary") {
		t.Fatalf("mongo down: %d %q", code, body)
	}
	p.err = nil
	s.SetNotReady()
	if code, _ := get(h, "/readyz"); code != 503 {
		t.Fatalf("after shutdown began: %d", code)
	}
}

func TestMetrics(t *testing.T) {
	s := ops.New(&pinger{}, slog.New(slog.DiscardHandler))
	s.Observe(httpx.Observation{Route: "GET /api/v1/me", Method: "GET", Status: 200, Duration: 12 * time.Millisecond})
	s.Observe(httpx.Observation{Route: "unmatched", Method: "GET", Status: 404, Duration: time.Millisecond})
	code, body := get(s.Handler(), "/metrics")
	if code != 200 {
		t.Fatal(code)
	}
	for _, want := range []string{
		`partbook_http_requests_total{method="GET",route="GET /api/v1/me",status="200"} 1`,
		`partbook_http_requests_total{method="GET",route="unmatched",status="404"} 1`,
		`partbook_http_request_duration_seconds_count{method="GET",route="GET /api/v1/me"} 1`,
		"go_goroutines",
		"process_cpu_seconds_total",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func TestOpsDoesNotServeOtherPaths(t *testing.T) {
	s := ops.New(&pinger{}, slog.New(slog.DiscardHandler))
	if code, _ := get(s.Handler(), "/api/v1/me"); code != 404 {
		t.Fatalf("%d", code)
	}
}
