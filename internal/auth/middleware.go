package auth

import (
	"errors"
	"net/http"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/roles"
)

// Level is the role a route requires.
type Level int

const (
	// Authenticated: any caller with a valid token, whether or not they pass
	// ALLOWED_ROLES (for telling callers what they may do).
	Authenticated Level = iota - 1
	// User: any authenticated caller who passes ALLOWED_ROLES. It is the zero
	// value.
	User
	// Maintainer: MAINTAINER_ROLES or ADMIN_ROLES.
	Maintainer
	// Admin: ADMIN_ROLES.
	Admin
	// SourcePreview: EXTERNAL_SOURCE_PREVIEW_ROLES or
	// EXTERNAL_SOURCE_APPLY_ROLES. Maintainers and admins do not have it, nor
	// SourceApply: a source's data only changes from the source.
	SourcePreview
	// SourceApply: EXTERNAL_SOURCE_APPLY_ROLES.
	SourceApply
)

func (l Level) String() string {
	switch l {
	case Authenticated:
		return "authenticated"
	case Maintainer:
		return "maintainer"
	case Admin:
		return "admin"
	case SourcePreview:
		return "external_source_preview"
	case SourceApply:
		return "external_source_apply"
	default:
		return "user"
	}
}

// RoleConfig holds the configured role lists.
type RoleConfig struct {
	// Allowed is ALLOWED_ROLES; empty means no restriction.
	Allowed    roles.List
	Maintainer roles.List
	Admin      roles.List
	// SourcePreview and SourceApply are the roles of external sources.
	SourcePreview roles.List
	SourceApply   roles.List
}

// Authenticator applies the checks in order: 401 unauthenticated, 403
// missing_role, 403 forbidden. Roles are evaluated on every request from the
// token; nothing is cached.
type Authenticator struct {
	verifier TokenVerifier
	roles    RoleConfig
}

// New returns an Authenticator.
func New(v TokenVerifier, rc RoleConfig) *Authenticator {
	return &Authenticator{verifier: v, roles: rc}
}

// Protect wraps h with the full chain for the given level.
func (a *Authenticator) Protect(level Level, h http.Handler) http.Handler {
	if level == Authenticated {
		return a.Authenticate(h)
	}
	h = a.requireLevel(level, h)
	h = a.RequireAllowed(h)
	return a.Authenticate(h)
}

// Authenticate validates the bearer token and puts the Principal in the
// request context. Invalid tokens give 401; an unreachable IdP gives 503.
func (a *Authenticator) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearerToken(r)
		if !ok {
			unauthenticated(w, r, "missing or malformed Authorization header")
			return
		}
		p, err := a.verifier.Verify(r.Context(), raw)
		if err != nil {
			if errors.Is(err, ErrUpstream) {
				apierr.Write(w, r, apierr.UpstreamUnavailable(err))
				return
			}
			unauthenticated(w, r, "invalid or expired token")
			return
		}
		p.IsAdmin = a.roles.Admin.Matches(p.Roles)
		p.IsMaintainer = p.IsAdmin || a.roles.Maintainer.Matches(p.Roles)
		p.CanApplySource = a.roles.SourceApply.Matches(p.Roles)
		p.CanPreviewSource = p.CanApplySource || a.roles.SourcePreview.Matches(p.Roles)
		p.Allowed = len(a.roles.Allowed) == 0 || p.IsMaintainer || p.CanPreviewSource || a.roles.Allowed.Matches(p.Roles)
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// RequireAllowed returns 403 missing_role unless the principal satisfies
// ALLOWED_ROLES. Maintainers, admins and holders of an external source role
// always pass; an empty ALLOWED_ROLES means everyone passes. Must run after Authenticate.
func (a *Authenticator) RequireAllowed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := PrincipalFrom(r.Context())
		if p == nil {
			unauthenticated(w, r, "authentication required")
			return
		}
		if !p.Allowed {
			apierr.Write(w, r, apierr.MissingRole())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireMaintainer returns 403 forbidden unless the principal is a
// maintainer (admin implies maintainer). Must run after Authenticate.
func (a *Authenticator) RequireMaintainer(next http.Handler) http.Handler {
	return a.requireLevel(Maintainer, next)
}

// RequireAdmin returns 403 forbidden unless the principal is an admin. Must
// run after Authenticate.
func (a *Authenticator) RequireAdmin(next http.Handler) http.Handler {
	return a.requireLevel(Admin, next)
}

func (a *Authenticator) requireLevel(level Level, next http.Handler) http.Handler {
	if level <= User {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := PrincipalFrom(r.Context())
		if p == nil {
			unauthenticated(w, r, "authentication required")
			return
		}
		if !holds(p, level) {
			apierr.Write(w, r, apierr.Forbidden("this action requires the "+level.String()+" role"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// holds reports whether p has a level above User; an unknown level is held by
// nobody.
func holds(p *Principal, level Level) bool {
	switch level {
	case Maintainer:
		return p.IsMaintainer
	case Admin:
		return p.IsAdmin
	case SourcePreview:
		return p.CanPreviewSource
	case SourceApply:
		return p.CanApplySource
	}
	return false
}

func unauthenticated(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="partbook"`)
	apierr.Write(w, r, apierr.Unauthenticated(msg))
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}
