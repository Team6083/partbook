package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/partbook/internal/roles"
)

// stubVerifier maps token strings to principals.
type stubVerifier map[string]*Principal

func (s stubVerifier) Verify(_ context.Context, tok string) (*Principal, error) {
	switch tok {
	case "upstream":
		return nil, ErrUpstream
	}
	if p, ok := s[tok]; ok {
		cp := *p
		return &cp, nil
	}
	return nil, errors.New("bad token")
}

func mustRoles(t *testing.T, s string) roles.List {
	t.Helper()
	l, err := roles.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestProtect(t *testing.T) {
	verifier := stubVerifier{
		"nobody":     {Sub: "1", Roles: roles.Held{Realm: []string{"guest"}}},
		"user":       {Sub: "2", Roles: roles.Held{Realm: []string{"staff"}}},
		"clientuser": {Sub: "3", Roles: roles.Held{Client: map[string][]string{"partbook-api": {"user"}}}},
		"maint":      {Sub: "4", Roles: roles.Held{Client: map[string][]string{"partbook-api": {"maintainer"}}}},
		"admin":      {Sub: "5", Roles: roles.Held{Client: map[string][]string{"partbook-api": {"admin"}}}},
		// A client role named like a realm role must not match a realm entry.
		"wrongscope": {Sub: "6", Roles: roles.Held{Client: map[string][]string{"partbook-api": {"staff"}}}},
	}
	rc := RoleConfig{
		Allowed:    mustRoles(t, "staff,partbook-api:user"),
		Maintainer: mustRoles(t, "partbook-api:maintainer"),
		Admin:      mustRoles(t, "partbook-api:admin"),
	}
	open := RoleConfig{Maintainer: rc.Maintainer, Admin: rc.Admin} // ALLOWED_ROLES unset

	tests := []struct {
		name     string
		rc       RoleConfig
		level    Level
		header   string
		wantCode int
		wantErr  string
	}{
		{"no header", rc, User, "", 401, "unauthenticated"},
		{"basic scheme", rc, User, "Basic abc", 401, "unauthenticated"},
		{"empty bearer", rc, User, "Bearer ", 401, "unauthenticated"},
		{"invalid token", rc, User, "Bearer zzz", 401, "unauthenticated"},
		{"idp down", rc, User, "Bearer upstream", 503, "upstream_unavailable"},
		{"lowercase scheme ok", rc, User, "bearer user", 200, ""},

		{"missing_role", rc, User, "Bearer nobody", 403, "missing_role"},
		{"authenticated route needs no allowed role", rc, Authenticated, "Bearer nobody", 200, ""},
		{"authenticated route needs a token", rc, Authenticated, "", 401, "unauthenticated"},
		{"client role does not match realm entry", rc, User, "Bearer wrongscope", 403, "missing_role"},
		{"realm allowed role", rc, User, "Bearer user", 200, ""},
		{"client allowed role", rc, User, "Bearer clientuser", 200, ""},
		{"maintainer satisfies ALLOWED_ROLES", rc, User, "Bearer maint", 200, ""},
		{"admin satisfies ALLOWED_ROLES", rc, User, "Bearer admin", 200, ""},
		{"unset ALLOWED_ROLES lets everyone in", open, User, "Bearer nobody", 200, ""},

		// missing_role is checked before forbidden.
		{"nobody on maintainer route gets missing_role", rc, Maintainer, "Bearer nobody", 403, "missing_role"},
		{"user on maintainer route", rc, Maintainer, "Bearer user", 403, "forbidden"},
		{"maintainer on maintainer route", rc, Maintainer, "Bearer maint", 200, ""},
		{"admin implies maintainer", rc, Maintainer, "Bearer admin", 200, ""},
		{"unset ALLOWED_ROLES, plain caller on maintainer route", open, Maintainer, "Bearer nobody", 403, "forbidden"},
		{"maintainer on admin route", rc, Admin, "Bearer maint", 403, "forbidden"},
		{"admin on admin route", rc, Admin, "Bearer admin", 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(verifier, tt.rc)
			h := a.Protect(tt.level, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if PrincipalFrom(r.Context()) == nil {
					t.Error("principal missing in handler")
				}
				w.WriteHeader(200)
			}))
			req := httptest.NewRequest("GET", "/x", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.wantCode {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.wantCode, rec.Body)
			}
			if tt.wantErr != "" {
				var body struct {
					Error struct{ Code string } `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error.Code != tt.wantErr {
					t.Fatalf("body %s, want code %s", rec.Body, tt.wantErr)
				}
			}
			if tt.wantCode == 401 && rec.Header().Get("WWW-Authenticate") == "" {
				t.Error("401 without WWW-Authenticate")
			}
		})
	}
}

func TestPrincipalFlags(t *testing.T) {
	verifier := stubVerifier{
		"maint": {Sub: "4", Roles: roles.Held{Realm: []string{"m"}}},
		"admin": {Sub: "5", Roles: roles.Held{Realm: []string{"a"}}},
		"user":  {Sub: "6"},
	}
	a := New(verifier, RoleConfig{Maintainer: mustRoles(t, "m"), Admin: mustRoles(t, "a")})
	want := map[string][2]bool{"maint": {true, false}, "admin": {true, true}, "user": {false, false}}
	for tok, w := range want {
		var got *Principal
		h := a.Authenticate(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = PrincipalFrom(r.Context()) }))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got == nil || got.IsMaintainer != w[0] || got.IsAdmin != w[1] {
			t.Errorf("%s: %+v want maintainer=%v admin=%v", tok, got, w[0], w[1])
		}
	}
}
