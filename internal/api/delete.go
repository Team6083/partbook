package api

import (
	"context"
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/store"
)

// deleteHandler serves the DELETE endpoints (admin only): the
// object version comes from If-Match (see httpx.IfMatch), the
// service does the delete and its audit event, and success is 204 No Content.
func deleteHandler(w http.ResponseWriter, r *http.Request,
	del func(ctx context.Context, actor store.Actor, id string, version int) error) {
	version, err := httpx.IfMatch(r)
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

// writeVersioned writes v as JSON and sets the strong ETag of the object it
// describes (its version).
func writeVersioned(w http.ResponseWriter, status, version int, v any) {
	httpx.SetETag(w, version)
	apierr.WriteJSON(w, status, v)
}

// writeCreated is writeVersioned with 201 and the Location of the new object:
// the id under its collection path (relative to Prefix).
func writeCreated(w http.ResponseWriter, collection, id string, version int, v any) {
	w.Header().Set("Location", Prefix+collection+"/"+id)
	writeVersioned(w, http.StatusCreated, version, v)
}
