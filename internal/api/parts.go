package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/parts"
)

// partHandlers serve parts, their parameter values and variants. They only
// decode the request, call the parts service and encode the result.
type partHandlers struct{ svc *parts.Service }

func (h *partHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/parts", Access: auth.User, Handler: h.list},
		{Method: http.MethodPost, Path: "/parts", Access: auth.Maintainer, Handler: h.create},
		{Method: http.MethodGet, Path: "/parts/{id}", Access: auth.User, Handler: h.get},
		{Method: http.MethodPatch, Path: "/parts/{id}", Access: auth.Maintainer, Handler: h.patch},
		{Method: http.MethodPut, Path: "/parts/{id}/parameters/{templateId}", Access: auth.Maintainer, Handler: h.putParameter},
		{Method: http.MethodDelete, Path: "/parts/{id}/parameters/{templateId}", Access: auth.Maintainer, Handler: h.deleteParameter},
		{Method: http.MethodPost, Path: "/parts/{id}/deactivate", Access: auth.Maintainer, Handler: h.status(parts.StatusInactive)},
		{Method: http.MethodPost, Path: "/parts/{id}/activate", Access: auth.Maintainer, Handler: h.status(parts.StatusActive)},
		{Method: http.MethodDelete, Path: "/parts/{id}", Access: auth.Admin, Handler: h.delete},
		{Method: http.MethodGet, Path: "/parts/{id}/variants", Access: auth.User, Handler: h.variants},
	}
}

func (h *partHandlers) list(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.List(r.Context(), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}

func (h *partHandlers) variants(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.Variants(r.Context(), r.PathValue("id"), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}

func (h *partHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in parts.PartCreate
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.Create(r.Context(), actor(r), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusCreated, p.Version, p)
}

func (h *partHandlers) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p)
}

func (h *partHandlers) patch(w http.ResponseWriter, r *http.Request) {
	var in parts.PartPatch
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.Update(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p)
}

func (h *partHandlers) putParameter(w http.ResponseWriter, r *http.Request) {
	var in parts.ParameterPut
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.SetParameter(r.Context(), actor(r), r.PathValue("id"), r.PathValue("templateId"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p)
}

func (h *partHandlers) deleteParameter(w http.ResponseWriter, r *http.Request) {
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.DeleteParameter(r.Context(), actor(r), r.PathValue("id"), r.PathValue("templateId"), version)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p)
}

// status serves deactivate (to = inactive) or activate (to = active).
func (h *partHandlers) status(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		version, err := httpx.IfMatch(r)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		p, err := h.svc.SetStatus(r.Context(), actor(r), r.PathValue("id"), version, to)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		writeVersioned(w, http.StatusOK, p.Version, p)
	}
}

func (h *partHandlers) delete(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.Delete)
}
