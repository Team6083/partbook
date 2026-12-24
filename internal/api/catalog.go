package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/store"
)

// catalogHandlers serve categories, parameter templates and bindings. They
// only decode the request, call the catalog service and encode the result;
// validation and rules live in internal/domain and internal/catalog.
type catalogHandlers struct{ svc *catalog.Service }

func (h *catalogHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/categories", Access: auth.User, Handler: h.listCategories},
		{Method: http.MethodPost, Path: "/categories", Access: auth.Maintainer, Handler: h.createCategory},
		{Method: http.MethodGet, Path: "/categories/{id}", Access: auth.User, Handler: h.getCategory},
		{Method: http.MethodPatch, Path: "/categories/{id}", Access: auth.Maintainer, Handler: h.patchCategory},
		{Method: http.MethodDelete, Path: "/categories/{id}", Access: auth.Admin, Handler: h.deleteCategory},
		{Method: http.MethodGet, Path: "/categories/{id}/parameters", Access: auth.User, Handler: h.getBindings},
		{Method: http.MethodPut, Path: "/categories/{id}/parameters", Access: auth.Maintainer, Handler: h.putBindings},
		{Method: http.MethodGet, Path: "/parameter-templates", Access: auth.User, Handler: h.listTemplates},
		{Method: http.MethodPost, Path: "/parameter-templates", Access: auth.Maintainer, Handler: h.createTemplate},
		{Method: http.MethodGet, Path: "/parameter-templates/{id}", Access: auth.User, Handler: h.getTemplate},
		{Method: http.MethodPatch, Path: "/parameter-templates/{id}", Access: auth.Maintainer, Handler: h.patchTemplate},
		{Method: http.MethodDelete, Path: "/parameter-templates/{id}", Access: auth.Admin, Handler: h.deleteTemplate},
	}
}

// actor is the caller as recorded in createdBy / updatedBy / audit events.
func actor(r *http.Request) store.Actor { return store.ActorFrom(auth.PrincipalFrom(r.Context())) }

type categoryList struct {
	Items []catalog.CategoryView `json:"items"`
}

func (h *catalogHandlers) listCategories(w http.ResponseWriter, r *http.Request) {
	cs, err := h.svc.ListCategories(r.Context())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := categoryList{Items: make([]catalog.CategoryView, len(cs))}
	for i, c := range cs {
		out.Items[i] = c.View()
	}
	apierr.WriteJSON(w, http.StatusOK, out)
}

func (h *catalogHandlers) createCategory(w http.ResponseWriter, r *http.Request) {
	var in catalog.CategoryCreate
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	c, err := h.svc.CreateCategory(r.Context(), actor(r), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeCreated(w, "/categories", c.ID.Hex(), c.Version, c.View())
}

func (h *catalogHandlers) getCategory(w http.ResponseWriter, r *http.Request) {
	c, err := h.svc.GetCategory(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, c.Version, c.View())
}

func (h *catalogHandlers) patchCategory(w http.ResponseWriter, r *http.Request) {
	var in catalog.CategoryPatch
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	c, err := h.svc.UpdateCategory(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, c.Version, c.View())
}

func (h *catalogHandlers) getBindings(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetBindings(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, v.Version, v)
}

func (h *catalogHandlers) putBindings(w http.ResponseWriter, r *http.Request) {
	var in catalog.BindingsPut
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	v, err := h.svc.SetBindings(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, v.Version, v)
}

type templateList struct {
	Items []catalog.TemplateView `json:"items"`
}

type templateDetail struct {
	catalog.TemplateView
	Usage catalog.TemplateUsage `json:"usage"`
}

func (h *catalogHandlers) listTemplates(w http.ResponseWriter, r *http.Request) {
	ts, err := h.svc.ListTemplates(r.Context())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := templateList{Items: make([]catalog.TemplateView, len(ts))}
	for i, t := range ts {
		out.Items[i] = t.View()
	}
	apierr.WriteJSON(w, http.StatusOK, out)
}

func (h *catalogHandlers) createTemplate(w http.ResponseWriter, r *http.Request) {
	var in catalog.TemplateCreate
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	t, err := h.svc.CreateTemplate(r.Context(), actor(r), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeCreated(w, "/parameter-templates", t.ID.Hex(), t.Version, t.View())
}

func (h *catalogHandlers) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := h.svc.GetTemplate(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	usage, err := h.svc.TemplateUsage(r.Context(), t.ID)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, t.Version, templateDetail{TemplateView: t.View(), Usage: usage})
}

func (h *catalogHandlers) patchTemplate(w http.ResponseWriter, r *http.Request) {
	var in catalog.TemplatePatch
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	t, err := h.svc.UpdateTemplate(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, t.Version, t.View())
}

func (h *catalogHandlers) deleteCategory(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.DeleteCategory)
}

func (h *catalogHandlers) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.DeleteTemplate)
}
