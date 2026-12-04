package pagination

import (
	"errors"
	"net/url"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
)

func TestParseLimit(t *testing.T) {
	tests := []struct {
		query   string
		max     int
		want    int
		wantErr bool
	}{
		{"", 200, 50, false},
		{"limit=", 200, 50, false},
		{"", 20, 20, false}, // default clamped to a small endpoint max
		{"limit=10", 200, 10, false},
		{"limit=200", 200, 200, false},
		{"limit=1000", 200, 200, false},
		{"limit=0", 200, 0, true},
		{"limit=-5", 200, 0, true},
		{"limit=abc", 200, 0, true},
		{"limit=1.5", 200, 0, true},
	}
	for _, tt := range tests {
		q, _ := url.ParseQuery(tt.query)
		got, err := ParseLimit(q, tt.max)
		if (err != nil) != tt.wantErr {
			t.Errorf("%q: err=%v wantErr=%v", tt.query, err, tt.wantErr)
			continue
		}
		if err != nil {
			var ae *apierr.Error
			if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != "invalid_request" {
				t.Errorf("%q: want 400 invalid_request, got %v", tt.query, err)
			}
			continue
		}
		if got != tt.want {
			t.Errorf("%q: got %d want %d", tt.query, got, tt.want)
		}
	}
}

type cur struct {
	Name string `json:"n"`
	ID   string `json:"id"`
}

func TestCursorRoundTrip(t *testing.T) {
	in := cur{Name: "608 軸承", ID: "abc"}
	s, err := EncodeCursor(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range s {
		if c == '=' || c == '+' || c == '/' {
			t.Fatalf("cursor %q is not base64url without padding", s)
		}
	}
	var out cur
	if err := DecodeCursor(s, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("got %+v want %+v", out, in)
	}
}

func TestDecodeCursorErrors(t *testing.T) {
	var out cur
	for _, bad := range []string{"!!!", "bm90LWpzb24"} { // not base64 / not JSON
		err := DecodeCursor(bad, &out)
		var ae *apierr.Error
		if !errors.As(err, &ae) || ae.Status != 400 {
			t.Errorf("%q: want 400, got %v", bad, err)
		}
	}
	if err := DecodeCursor("", &out); err != nil {
		t.Errorf("empty cursor: %v", err)
	}
}
