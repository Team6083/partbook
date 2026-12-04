package httpx_test

import (
	"net/http/httptest"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/httpx"
)

func TestVersion(t *testing.T) {
	two, zero := 2, 0
	tests := []struct {
		name  string
		url   string
		body  *int
		want  int
		field string // expected field error code, "" when valid
	}{
		{"body", "/x", &two, 2, ""},
		{"query", "/x?version=7", nil, 7, ""},
		{"body wins over query", "/x?version=7", &two, 2, ""},
		{"missing", "/x", nil, 0, "required"},
		{"empty query", "/x?version=", nil, 0, "required"},
		{"query not a number", "/x?version=abc", nil, 0, "invalid"},
		{"query zero", "/x?version=0", nil, 0, "invalid"},
		{"query negative", "/x?version=-1", nil, 0, "invalid"},
		{"body zero", "/x", &zero, 0, "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := httpx.Version(httptest.NewRequest("DELETE", tt.url, nil), tt.body)
			if tt.field == "" {
				if err != nil || got != tt.want {
					t.Fatalf("got %d, %v", got, err)
				}
				return
			}
			ae, ok := err.(*apierr.Error)
			if !ok || ae.Code != apierr.CodeInvalidRequest {
				t.Fatalf("err = %v", err)
			}
			fe := ae.Details["fields"].([]apierr.FieldError)
			if len(fe) != 1 || fe[0].Field != "version" || fe[0].Code != tt.field {
				t.Errorf("fields %+v", fe)
			}
		})
	}
}
