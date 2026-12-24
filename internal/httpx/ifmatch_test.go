package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/httpx"
)

func TestIfMatch(t *testing.T) {
	tests := []struct {
		name    string
		headers []string
		want    int    // version when valid
		status  int    // expected error status, 0 when none
		code    string // expected error code
	}{
		{"strong tag", []string{`"12"`}, 12, 0, ""},
		{"spaces around", []string{`  "7" `}, 7, 0, ""},
		{"absent", nil, 0, 428, "if_match_required"},
		{"empty", []string{""}, 0, 428, "if_match_required"},
		{"blank", []string{"  "}, 0, 428, "if_match_required"},
		{"star", []string{"*"}, 0, 428, "if_match_required"},
		{"weak never matches", []string{`W/"12"`}, httpx.NoMatchVersion, 0, ""},
		{"weak and strong", []string{`W/"3", "12"`}, 0, 400, "invalid_request"},
		{"two strong tags", []string{`"1", "2"`}, 0, 400, "invalid_request"},
		{"two weak tags", []string{`W/"1", W/"2"`}, 0, 400, "invalid_request"},
		{"comma inside a tag", []string{`"1,2"`}, httpx.NoMatchVersion, 0, ""},
		{"two header lines", []string{`"1"`, `"2"`}, 0, 400, "invalid_request"},
		{"not an integer", []string{`"abc"`}, httpx.NoMatchVersion, 0, ""},
		{"zero", []string{`"0"`}, httpx.NoMatchVersion, 0, ""},
		{"negative", []string{`"-1"`}, httpx.NoMatchVersion, 0, ""},
		{"leading zero", []string{`"012"`}, httpx.NoMatchVersion, 0, ""},
		{"unquoted", []string{`12`}, 0, 400, "invalid_request"},
		{"unterminated quote", []string{`"12`}, 0, 400, "invalid_request"},
		{"star among tags", []string{`*, "1"`}, 0, 400, "invalid_request"},
		{"empty element", []string{`"1",,"2"`}, 0, 400, "invalid_request"},
		{"lowercase weak prefix", []string{`w/"1"`}, 0, 400, "invalid_request"},
		{"inner quote", []string{`"1"2"`}, 0, 400, "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/x", nil)
			for _, h := range tt.headers {
				req.Header.Add("If-Match", h)
			}
			got, err := httpx.IfMatch(req)
			if tt.status == 0 {
				if err != nil || got != tt.want {
					t.Fatalf("got %d, %v; want %d", got, err, tt.want)
				}
				return
			}
			ae, ok := err.(*apierr.Error)
			if !ok || ae.Status != tt.status || ae.Code != tt.code {
				t.Fatalf("got %v, want %d %s", err, tt.status, tt.code)
			}
			if tt.status == 400 {
				fields, _ := ae.Details["fields"].([]apierr.FieldError)
				if len(fields) != 1 || fields[0].Field != "If-Match" || fields[0].Code != "invalid" {
					t.Errorf("details: %v", ae.Details)
				}
			}
		})
	}
}

func TestETagFormat(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.SetETag(rec, 12)
	if got := rec.Header().Get("ETag"); got != `"12"` {
		t.Fatalf("ETag = %s", got)
	}
}
