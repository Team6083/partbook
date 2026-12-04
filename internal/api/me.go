package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
)

type meResponse struct {
	Sub          string `json:"sub"`
	Name         string `json:"name"`
	IsMaintainer bool   `json:"isMaintainer"`
	IsAdmin      bool   `json:"isAdmin"`
}

// getMe implements GET /me: who the caller is and what they may do.
func getMe(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	apierr.WriteJSON(w, http.StatusOK, meResponse{
		Sub: p.Sub, Name: p.Name, IsMaintainer: p.IsMaintainer, IsAdmin: p.IsAdmin,
	})
}
