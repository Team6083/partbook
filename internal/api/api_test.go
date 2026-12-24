package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/openapitest"
	"github.com/team6083/partbook/internal/roles"
)

// fakeVerifier accepts "Bearer <name>" for the principals in the map.
type fakeVerifier map[string]*auth.Principal

func (f fakeVerifier) Verify(_ context.Context, tok string) (*auth.Principal, error) {
	if tok == "idp-down" {
		return nil, auth.ErrUpstream
	}
	p, ok := f[tok]
	if !ok {
		return nil, errors.New("invalid")
	}
	cp := *p
	return &cp, nil
}

func parse(t *testing.T, s string) roles.List {
	t.Helper()
	l, err := roles.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// newHandler builds the real handler with three users and ALLOWED_ROLES=staff.
func newHandler(t *testing.T) http.Handler {
	t.Helper()
	v := fakeVerifier{
		"alice": {Sub: "sub-alice", Name: "Alice", Email: "alice@example.com", Roles: roles.Held{Realm: []string{"staff"}}},
		"bob":   {Sub: "sub-bob", Name: "Bob", Roles: roles.Held{Realm: []string{"staff", "maint"}}},
		"carol": {Sub: "sub-carol", Name: "Carol", Roles: roles.Held{Realm: []string{"admin"}}},
		"dave":  {Sub: "sub-dave", Name: "Dave", Roles: roles.Held{Realm: []string{"stranger"}}},
		"pat":   {Sub: "sub-pat", Name: "Pat", Roles: roles.Held{Realm: []string{"sync-preview"}}},
		"ann":   {Sub: "sub-ann", Name: "Ann", Roles: roles.Held{Realm: []string{"sync-apply"}}},
	}
	a := auth.New(v, auth.RoleConfig{
		Allowed: parse(t, "staff"), Maintainer: parse(t, "maint"), Admin: parse(t, "admin"),
		SourcePreview: parse(t, "sync-preview"), SourceApply: parse(t, "sync-apply"),
	})
	return api.NewHandler(a, api.Deps{}, api.Options{
		Version: "1.2.3", Commit: "abc1234", Logger: slog.New(slog.DiscardHandler),
	})
}

// do performs a request and validates the response against the OpenAPI spec.
func do(t *testing.T, h http.Handler, spec *openapitest.Spec, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	spec.AssertResponse(t, req, rec)
	return rec
}

func TestRoutesMatchOpenAPI(t *testing.T) {
	spec := openapitest.Load(t)
	var impl []string
	for _, r := range api.Routes(api.Deps{}) {
		impl = append(impl, r.Method+" "+r.Path)
	}
	sort.Strings(impl)
	specOps := spec.Operations()

	in := func(list []string, s string) bool {
		for _, x := range list {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, op := range impl {
		if !in(specOps, op) {
			t.Errorf("route %q is registered but missing from api/openapi.yaml", op)
		}
	}
	for _, op := range specOps {
		if !in(impl, op) {
			t.Errorf("operation %q is in api/openapi.yaml but not implemented", op)
		}
	}
	// Route patterns must be unique and begin with the API prefix.
	seen := map[string]bool{}
	for _, r := range api.Routes(api.Deps{}) {
		if seen[r.Pattern()] || !strings.HasPrefix(r.Pattern(), r.Method+" "+api.Prefix+"/") {
			t.Errorf("bad or duplicate pattern %q", r.Pattern())
		}
		seen[r.Pattern()] = true
	}
}

func TestMe(t *testing.T) {
	h := newHandler(t)
	spec := openapitest.Load(t)

	tests := []struct {
		name, token string
		wantStatus  int
		wantCode    string
		wantBody    map[string]any
	}{
		{"plain user", "alice", 200, "", map[string]any{"sub": "sub-alice", "name": "Alice", "email": "alice@example.com",
			"roles": []any{"user"}, "allowed": true, "isMaintainer": false, "isAdmin": false}},
		{"maintainer", "bob", 200, "", map[string]any{"sub": "sub-bob", "name": "Bob", "email": nil,
			"roles": []any{"user", "maintainer"}, "allowed": true, "isMaintainer": true, "isAdmin": false}},
		{"admin is also maintainer", "carol", 200, "", map[string]any{"sub": "sub-carol", "name": "Carol",
			"roles": []any{"user", "maintainer", "admin"}, "allowed": true, "isMaintainer": true, "isAdmin": true}},
		{"preview role", "pat", 200, "", map[string]any{"sub": "sub-pat", "allowed": true,
			"roles": []any{"user", "external_source_preview"}, "isMaintainer": false, "isAdmin": false}},
		{"apply role includes preview", "ann", 200, "", map[string]any{"sub": "sub-ann", "allowed": true,
			"roles": []any{"user", "external_source_preview", "external_source_apply"}, "isMaintainer": false, "isAdmin": false}},
		{"no token", "", 401, "unauthenticated", nil},
		{"bad token", "mallory", 401, "unauthenticated", nil},
		{"not allowed", "dave", 200, "", map[string]any{"sub": "sub-dave", "roles": []any{}, "allowed": false,
			"isMaintainer": false, "isAdmin": false}},
		{"idp down", "idp-down", 503, "upstream_unavailable", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, spec, "GET", "/api/v1/me", tt.token)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if tt.wantBody != nil {
				for k, v := range tt.wantBody {
					if !reflect.DeepEqual(body[k], v) {
						t.Errorf("%s = %v, want %v", k, body[k], v)
					}
				}
				return
			}
			if got := body["error"].(map[string]any)["code"]; got != tt.wantCode {
				t.Errorf("code = %v, want %v", got, tt.wantCode)
			}
		})
	}
}

func TestEveryResponseHasCommonHeaders(t *testing.T) {
	h := newHandler(t)
	for _, path := range []string{"/api/v1/me", "/api/v1/nope", "/elsewhere"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		for k, want := range map[string]string{
			"X-App-Version": "1.2.3", "X-App-Commit": "abc1234", "X-Content-Type-Options": "nosniff",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", path, k, got, want)
			}
		}
		if rec.Header().Get("X-Request-ID") == "" {
			t.Errorf("%s: no X-Request-ID", path)
		}
	}
}

func TestContractHelperDetectsDrift(t *testing.T) {
	spec := openapitest.Load(t)
	req := httptest.NewRequest("GET", "/api/v1/me", nil)
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	rec.WriteHeader(200)
	_, _ = rec.WriteString(`{"sub":"x","name":"y","email":null,"roles":[],"allowed":true,"isMaintainer":"yes","isAdmin":false}`)
	ft := &fakeTB{TB: t}
	func() {
		defer func() { _ = recover() }()
		spec.AssertResponse(ft, req, rec)
	}()
	if !ft.failed {
		t.Fatal("helper accepted a response that violates the schema")
	}
}

// fakeTB records Fatalf instead of failing the real test.
type fakeTB struct {
	testing.TB
	failed bool
}

func (f *fakeTB) Helper() {}
func (f *fakeTB) Fatalf(string, ...any) {
	f.failed = true
	panic("fatal")
}

func TestContractHelperDetectsMissingHeaderAndUnknownRoute(t *testing.T) {
	spec := openapitest.Load(t)
	cases := []struct {
		name, path string
		status     int
		headers    map[string]string
		body       string
	}{
		{"missing required headers", "/api/v1/me", 200, map[string]string{"Content-Type": "application/json"},
			`{"sub":"x","name":"y","email":null,"roles":[],"allowed":true,"isMaintainer":true,"isAdmin":false}`},
		{"undeclared status", "/api/v1/me", 418, map[string]string{"Content-Type": "application/json"}, `{}`},
		{"unknown path", "/api/v1/nope", 200, map[string]string{"Content-Type": "application/json"}, `{}`},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", c.path, nil)
		rec := httptest.NewRecorder()
		for k, v := range c.headers {
			rec.Header().Set(k, v)
		}
		rec.WriteHeader(c.status)
		_, _ = rec.WriteString(c.body)
		ft := &fakeTB{TB: t}
		func() {
			defer func() { _ = recover() }()
			spec.AssertResponse(ft, req, rec)
		}()
		if !ft.failed {
			t.Errorf("%s: helper accepted the response", c.name)
		}
	}
}

func TestListUnits(t *testing.T) {
	h := newHandler(t)
	spec := openapitest.Load(t)

	rec := do(t, h, spec, "GET", "/api/v1/units", "alice")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Items []struct {
			Symbol, Category string
			Aliases          []string
			IsBase           bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) == 0 || body.Items[0].Symbol != "mm" || body.Items[0].Category != "length" || !body.Items[0].IsBase {
		t.Errorf("first item = %+v", body.Items)
	}
	cats := map[string]bool{}
	for _, it := range body.Items {
		cats[it.Category] = true
		if it.Aliases == nil {
			t.Errorf("%s: aliases is null, want array", it.Symbol)
		}
	}
	if len(cats) != 14 {
		t.Errorf("%d categories, want 14", len(cats))
	}
	if strings.Contains(rec.Body.String(), "factor") {
		t.Error("response exposes factors")
	}

	if rec := do(t, h, spec, "GET", "/api/v1/units", ""); rec.Code != 401 {
		t.Errorf("no token: status %d, want 401", rec.Code)
	}
	if rec := do(t, h, spec, "GET", "/api/v1/units", "dave"); rec.Code != 403 {
		t.Errorf("missing role: status %d, want 403", rec.Code)
	}
}
