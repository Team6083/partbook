package api

import (
	"context"
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/store"
)

// deleteHandler serves the DELETE endpoints (admin only, spec 4.4 and 6): the
// object version comes from ?version= (400 when missing or invalid), the
// service does the delete and its audit event, and success is 204 No Content.
func deleteHandler(w http.ResponseWriter, r *http.Request,
	del func(ctx context.Context, actor store.Actor, id string, version int) error) {
	version, err := httpx.Version(r, nil)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := del(r.Context(), actor(r), r.PathValue("id"), version); err != nil {
		apierr.Write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
