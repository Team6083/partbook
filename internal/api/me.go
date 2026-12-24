package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
)

type meResponse struct {
	Sub   string  `json:"sub"`
	Name  string  `json:"name"`
	Email *string `json:"email"`
	// Roles are the roles of this service in effect for the caller, not the
	// identity provider's role names.
	Roles        []string `json:"roles"`
	Allowed      bool     `json:"allowed"`
	IsMaintainer bool     `json:"isMaintainer"`
	IsAdmin      bool     `json:"isAdmin"`
}

// getMe implements GET /me: who the caller is and what they may do.
func getMe(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	out := meResponse{
		Sub: p.Sub, Name: p.Name, Roles: []string{},
		Allowed: p.Allowed, IsMaintainer: p.IsMaintainer, IsAdmin: p.IsAdmin,
	}
	if p.Email != "" {
		out.Email = &p.Email
	}
	for _, role := range []struct {
		level auth.Level
		held  bool
	}{
		{auth.User, p.Allowed}, {auth.Maintainer, p.IsMaintainer}, {auth.Admin, p.IsAdmin},
		{auth.SourcePreview, p.CanPreviewSource}, {auth.SourceApply, p.CanApplySource},
	} {
		if role.held {
			out.Roles = append(out.Roles, role.level.String())
		}
	}
	apierr.WriteJSON(w, http.StatusOK, out)
}
