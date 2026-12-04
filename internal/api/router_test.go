package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/auth"
)

func TestMountNotFoundAndMethodNotAllowed(t *testing.T) {
	h := newHandler(t)
	// Unknown route under /api/v1 and elsewhere: 404 in the standard format.
	for _, path := range []string{"/api/v1/nope", "/api/v1/", "/", "/api/v1/me/extra"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"code":"not_found"`) ||
			rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	// Wrong method on a known path: 405 method_not_allowed + Allow.
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, "/api/v1/me", nil))
		if rec.Code != 405 || !strings.Contains(rec.Body.String(), `"code":"method_not_allowed"`) ||
			rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d allow=%q %s", m, rec.Code, rec.Header().Get("Allow"), rec.Body)
		}
	}
}

func TestMountAppliesAccessPerRoute(t *testing.T) {
	var gotLevels []auth.Level
	protect := func(l auth.Level, h http.Handler) http.Handler {
		gotLevels = append(gotLevels, l)
		return h
	}
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }
	mux := api.Mount([]api.Route{
		{Method: "GET", Path: "/a/{id}", Access: auth.User, Handler: ok},
		{Method: "POST", Path: "/a/{id}", Access: auth.Maintainer, Handler: ok},
		{Method: "DELETE", Path: "/a/{id}", Access: auth.Admin, Handler: ok},
	}, protect)
	if len(gotLevels) != 3 || gotLevels[0] != auth.User || gotLevels[1] != auth.Maintainer || gotLevels[2] != auth.Admin {
		t.Fatalf("levels %v", gotLevels)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("PATCH", "/api/v1/a/1", nil))
	if rec.Code != 405 || rec.Header().Get("Allow") != "DELETE, GET, HEAD, POST" {
		t.Errorf("%d %q", rec.Code, rec.Header().Get("Allow"))
	}
}
