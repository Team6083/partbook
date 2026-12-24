// Package auth verifies OIDC access tokens (bearer tokens issued by the
// identity provider) and enforces role requirements.
package auth

import (
	"context"

	"github.com/team6083/partbook/internal/roles"
)

// Principal is the authenticated caller.
type Principal struct {
	Sub  string
	Name string // token "name", else "preferred_username", else sub
	// Email is the token "email", empty when it has none. Never log it.
	Email string
	// Roles are the roles carried by the token (realm + client roles).
	Roles roles.Held

	// IsMaintainer is true for MAINTAINER_ROLES or ADMIN_ROLES holders.
	IsMaintainer bool
	// IsAdmin is true for ADMIN_ROLES holders.
	IsAdmin bool
	// CanApplySource is true for EXTERNAL_SOURCE_APPLY_ROLES holders,
	// CanPreviewSource for them and EXTERNAL_SOURCE_PREVIEW_ROLES holders.
	CanPreviewSource bool
	CanApplySource   bool
	// Allowed is true for callers who pass ALLOWED_ROLES: everyone when it is
	// unset, and always maintainers, admins and holders of a source role.
	Allowed bool
}

type ctxKey struct{}

// WithPrincipal returns a context carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// PrincipalFrom returns the authenticated principal, or nil if the request
// did not pass through authentication.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
