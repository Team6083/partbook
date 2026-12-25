package api_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/openapitest"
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

// Who may call each route. A route without an entry fails the test, so adding
// one means saying here who may call it. No route of the API is public.
var routeAccess = map[string]auth.Level{
	"GET /me":    auth.Authenticated,
	"GET /units": auth.User,

	"GET /categories":                  auth.User,
	"POST /categories":                 auth.Maintainer,
	"GET /categories/{id}":             auth.User,
	"PATCH /categories/{id}":           auth.Maintainer,
	"DELETE /categories/{id}":          auth.Admin,
	"GET /categories/{id}/parameters":  auth.User,
	"PUT /categories/{id}/parameters":  auth.Maintainer,
	"GET /parameter-templates":         auth.User,
	"POST /parameter-templates":        auth.Maintainer,
	"GET /parameter-templates/{id}":    auth.User,
	"PATCH /parameter-templates/{id}":  auth.Maintainer,
	"DELETE /parameter-templates/{id}": auth.Admin,

	"GET /parts":         auth.User,
	"POST /parts":        auth.Maintainer,
	"GET /parts/{id}":    auth.User,
	"PATCH /parts/{id}":  auth.Maintainer,
	"DELETE /parts/{id}": auth.Admin,
	"PUT /parts/{id}/parameters/{templateId}":    auth.Maintainer,
	"DELETE /parts/{id}/parameters/{templateId}": auth.Maintainer,
	"POST /parts/{id}/deactivate":                auth.Maintainer,
	"POST /parts/{id}/activate":                  auth.Maintainer,
	"GET /parts/{id}/variants":                   auth.User,
	"GET /parts/{id}/manufacturer-parts":         auth.User,
	"POST /parts/{id}/manufacturer-parts":        auth.Maintainer,
	"GET /parts/{id}/supplier-parts":             auth.User,
	"POST /parts/{id}/supplier-parts":            auth.Maintainer,

	"GET /companies":         auth.User,
	"POST /companies":        auth.Maintainer,
	"GET /companies/{id}":    auth.User,
	"PATCH /companies/{id}":  auth.Maintainer,
	"DELETE /companies/{id}": auth.Admin,

	"GET /manufacturer-parts":                  auth.User,
	"GET /manufacturer-parts/{id}":             auth.User,
	"PATCH /manufacturer-parts/{id}":           auth.Maintainer,
	"DELETE /manufacturer-parts/{id}":          auth.Admin,
	"POST /manufacturer-parts/{id}/deactivate": auth.Maintainer,
	"POST /manufacturer-parts/{id}/activate":   auth.Maintainer,
	"GET /supplier-parts":                      auth.User,
	"GET /supplier-parts/{id}":                 auth.User,
	"PATCH /supplier-parts/{id}":               auth.Maintainer,
	"DELETE /supplier-parts/{id}":              auth.Admin,
	"POST /supplier-parts/{id}/deactivate":     auth.Maintainer,
	"POST /supplier-parts/{id}/activate":       auth.Maintainer,

	"POST /imports":     auth.Maintainer,
	"GET /audit-events": auth.Maintainer,

	"GET /external-sources/{name}":          auth.User,
	"POST /external-sources/{name}/preview": auth.SourcePreview,
	"PUT /external-sources/{name}/state":    auth.SourceApply,
}

// Every route refuses, before its handler runs, a caller without a token, one
// without an allowed role and one without the role of the route.
func TestEveryRouteRefusesCallers(t *testing.T) {
	h := newHandler(t)
	spec := openapitest.Load(t)
	routes := api.Routes(api.Deps{})
	if len(routes) != len(routeAccess) {
		t.Errorf("%d routes, %d entries in routeAccess", len(routes), len(routeAccess))
	}
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	for _, rt := range routes {
		name := rt.Method + " " + rt.Path
		level, ok := routeAccess[name]
		if !ok {
			t.Errorf("%s: no entry in routeAccess", name)
			continue
		}
		if rt.Access != level {
			t.Errorf("%s: route requires %s, want %s", name, rt.Access, level)
		}
		path := api.Prefix + placeholder.ReplaceAllString(rt.Path, "x")
		refused := func(token string, status int, code string) {
			t.Helper()
			rec := do(t, h, spec, rt.Method, path, token)
			if rec.Code != status || !strings.Contains(rec.Body.String(), `"code":"`+code+`"`) {
				t.Errorf("%s as %q: %d %s, want %d %s", name, token, rec.Code, rec.Body, status, code)
			}
		}
		refused("", 401, "unauthenticated")
		refused("mallory", 401, "unauthenticated")
		if level != auth.Authenticated {
			refused("dave", 403, "missing_role")
		}
		// These follow from the method alone, so that a wrong entry above
		// cannot let a reader write or a maintainer delete an object. A value
		// of a part is not an object: a maintainer may clear it.
		write := rt.Method != http.MethodGet
		if write || level > auth.User {
			refused("alice", 403, "forbidden")
		}
		adminOnly := rt.Method == http.MethodDelete && name != "DELETE /parts/{id}/parameters/{templateId}"
		if adminOnly || level == auth.Admin || level == auth.SourcePreview || level == auth.SourceApply {
			refused("bob", 403, "forbidden")
		}
		if level == auth.SourceApply {
			refused("pat", 403, "forbidden")
		}
	}
}
