package apierr_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
)

// Only a failure that is the client's own cancellation is logged below ERROR.
func TestWriteCancelledRequest(t *testing.T) {
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.DiscardHandler)) })

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel2 := context.WithTimeout(context.Background(), 0)
	defer cancel2()
	query := fmt.Errorf("find parts: %w", context.Canceled)

	for _, tt := range []struct {
		name  string
		ctx   context.Context
		err   error
		level string
	}{
		{"database call of a cancelled request", cancelled, query, "WARN"},
		{"upstream wait of a cancelled request", cancelled, apierr.UpstreamUnavailable(query), "WARN"},
		{"other failure of a cancelled request", cancelled, io.ErrUnexpectedEOF, "ERROR"},
		{"upstream failure of a cancelled request", cancelled, apierr.UpstreamUnavailable(errors.New("502")), "ERROR"},
		{"cancellation inside a live request", context.Background(), query, "ERROR"},
		{"timeout", expired, context.DeadlineExceeded, "ERROR"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs.Reset()
			apierr.Write(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil).WithContext(tt.ctx), tt.err)
			if got := logs.String(); !strings.Contains(got, `"level":"`+tt.level+`"`) {
				t.Errorf("want %s: %s", tt.level, got)
			}
		})
	}
}
