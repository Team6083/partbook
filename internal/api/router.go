// Package api wires the business HTTP API: the route table, the middleware
// stack and the handlers.
package api

import (
	"net/http"
	"sort"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/httpx"
)

// Prefix is the path prefix of every API route (the OpenAPI server URL).
const Prefix = "/api/v1"

// Route is one entry of the route table. Adding an endpoint means adding one
// line to Routes: the auth requirement is part of the declaration, so a
// handler cannot be registered without saying who may call it.
type Route struct {
	Method string // GET, POST, ...
	Path   string // relative to Prefix, using {name} wildcards, e.g. "/parts/{id}"
	// Access is the minimum role. All routes require a valid token, and all
	// but auth.Authenticated ones ALLOWED_ROLES (see auth.Authenticator.Protect).
	Access auth.Level
	// MaxBody is the request body cap in bytes; 0 means httpx.MaxBodyBytes.
	MaxBody int64
	Handler http.HandlerFunc
}

// Pattern is the ServeMux pattern, e.g. "GET /api/v1/me". It is also the
// route label in logs and metrics.
func (r Route) Pattern() string { return r.Method + " " + Prefix + r.Path }

// Mount registers routes on a new ServeMux. protect applies authentication
// and the role requirement to a handler; the body cap of the route is applied
// outside it, so a declared length over the cap is refused at once (nothing is
// read before authentication either way). Besides the routes themselves it
// installs, per path, a 405 method_not_allowed fallback (with Allow), and a
// catch-all 404 not_found; both answer in the standard error format.
func Mount(routes []Route, protect func(auth.Level, http.Handler) http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	methods := map[string][]string{} // path -> methods
	for _, rt := range routes {
		limit := rt.MaxBody
		if limit == 0 {
			limit = httpx.MaxBodyBytes
		}
		h := httpx.MaxBody(limit)(protect(rt.Access, rt.Handler))
		mux.Handle(rt.Pattern(), labelRoute(h))
		methods[rt.Path] = append(methods[rt.Path], rt.Method)
	}
	for path, ms := range methods {
		allow := allowHeader(ms)
		mux.Handle(Prefix+path, capped(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			apierr.Write(w, r, apierr.MethodNotAllowed())
		}))
	}
	mux.Handle("/", capped(func(w http.ResponseWriter, r *http.Request) {
		apierr.Write(w, r, apierr.NotFound("no such route"))
	}))
	return mux
}

// capped applies the default body cap to a fallback handler.
func capped(h http.HandlerFunc) http.Handler { return httpx.MaxBody(httpx.MaxBodyBytes)(h) }

func labelRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.LabelRoute(r)
		next.ServeHTTP(w, r)
	})
}

func allowHeader(methods []string) string {
	set := map[string]bool{}
	for _, m := range methods {
		set[m] = true
		if m == http.MethodGet {
			set[http.MethodHead] = true
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
