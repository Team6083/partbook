package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// sourcingHandlers serve companies, manufacturer parts and supplier parts.
// They only decode the request, call the sourcing service and encode the
// result; validation and rules live in internal/sourcing.
type sourcingHandlers struct{ svc *sourcing.Service }

func (h *sourcingHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/companies", Access: auth.User, Handler: h.listCompanies},
		{Method: http.MethodPost, Path: "/companies", Access: auth.Maintainer, Handler: h.createCompany},
		{Method: http.MethodGet, Path: "/companies/{id}", Access: auth.User, Handler: h.getCompany},
		{Method: http.MethodPatch, Path: "/companies/{id}", Access: auth.Maintainer, Handler: h.patchCompany},
		{Method: http.MethodDelete, Path: "/companies/{id}", Access: auth.Admin, Handler: h.deleteCompany},

		{Method: http.MethodGet, Path: "/parts/{id}/manufacturer-parts", Access: auth.User, Handler: h.listPartMPs},
		{Method: http.MethodPost, Path: "/parts/{id}/manufacturer-parts", Access: auth.Maintainer, Handler: h.createMP},
		{Method: http.MethodGet, Path: "/manufacturer-parts", Access: auth.User, Handler: h.listMPs},
		{Method: http.MethodGet, Path: "/manufacturer-parts/{id}", Access: auth.User, Handler: h.getMP},
		{Method: http.MethodPatch, Path: "/manufacturer-parts/{id}", Access: auth.Maintainer, Handler: h.patchMP},
		{Method: http.MethodDelete, Path: "/manufacturer-parts/{id}", Access: auth.Admin, Handler: h.deleteMP},
		{Method: http.MethodPost, Path: "/manufacturer-parts/{id}/deactivate", Access: auth.Maintainer, Handler: h.mpStatus(store.StatusInactive)},
		{Method: http.MethodPost, Path: "/manufacturer-parts/{id}/activate", Access: auth.Maintainer, Handler: h.mpStatus(store.StatusActive)},

		{Method: http.MethodGet, Path: "/parts/{id}/supplier-parts", Access: auth.User, Handler: h.listPartSPs},
		{Method: http.MethodPost, Path: "/parts/{id}/supplier-parts", Access: auth.Maintainer, Handler: h.createSP},
		{Method: http.MethodGet, Path: "/supplier-parts", Access: auth.User, Handler: h.listSPs},
		{Method: http.MethodGet, Path: "/supplier-parts/{id}", Access: auth.User, Handler: h.getSP},
		{Method: http.MethodPatch, Path: "/supplier-parts/{id}", Access: auth.Maintainer, Handler: h.patchSP},
		{Method: http.MethodDelete, Path: "/supplier-parts/{id}", Access: auth.Admin, Handler: h.deleteSP},
		{Method: http.MethodPost, Path: "/supplier-parts/{id}/deactivate", Access: auth.Maintainer, Handler: h.spStatus(store.StatusInactive)},
		{Method: http.MethodPost, Path: "/supplier-parts/{id}/activate", Access: auth.Maintainer, Handler: h.spStatus(store.StatusActive)},
	}
}

// ----- companies -----

func (h *sourcingHandlers) listCompanies(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.ListCompanies(r.Context(), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}

func (h *sourcingHandlers) createCompany(w http.ResponseWriter, r *http.Request) {
	var in sourcing.CompanyCreate
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	c, err := h.svc.CreateCompany(r.Context(), actor(r), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeCreated(w, "/companies", c.ID.Hex(), c.Version, c.View())
}

func (h *sourcingHandlers) getCompany(w http.ResponseWriter, r *http.Request) {
	c, err := h.svc.GetCompany(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, c.Version, c.View())
}

func (h *sourcingHandlers) patchCompany(w http.ResponseWriter, r *http.Request) {
	var in sourcing.CompanyPatch
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	c, err := h.svc.UpdateCompany(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, c.Version, c.View())
}

// ----- manufacturer parts -----

type manufacturerPartList struct {
	Items []sourcing.ManufacturerPartView `json:"items"`
}

func (h *sourcingHandlers) listPartMPs(w http.ResponseWriter, r *http.Request) {
	ms, err := h.svc.ListPartManufacturerParts(r.Context(), r.PathValue("id"), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := manufacturerPartList{Items: make([]sourcing.ManufacturerPartView, len(ms))}
	for i, m := range ms {
		out.Items[i] = m.View()
	}
	apierr.WriteJSON(w, http.StatusOK, out)
}

func (h *sourcingHandlers) createMP(w http.ResponseWriter, r *http.Request) {
	var in sourcing.ManufacturerPartRequest
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	m, sp, err := h.svc.CreateManufacturerPartWithSupplierPart(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := sourcing.ManufacturerPartCreated{ManufacturerPartView: m.View()}
	if sp != nil {
		v := sp.View()
		out.SupplierPart = &v
	}
	writeCreated(w, "/manufacturer-parts", m.ID.Hex(), m.Version, out)
}

func (h *sourcingHandlers) listMPs(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.ListManufacturerParts(r.Context(), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}

func (h *sourcingHandlers) getMP(w http.ResponseWriter, r *http.Request) {
	m, err := h.svc.GetManufacturerPart(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, m.Version, m.View())
}

func (h *sourcingHandlers) patchMP(w http.ResponseWriter, r *http.Request) {
	var in sourcing.ManufacturerPartPatch
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	m, err := h.svc.UpdateManufacturerPart(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, m.Version, m.View())
}

// mpStatus serves deactivate (to = inactive) or activate (to = active).
func (h *sourcingHandlers) mpStatus(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		version, err := httpx.IfMatch(r)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		m, err := h.svc.SetManufacturerPartStatus(r.Context(), actor(r), r.PathValue("id"), version, to)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		writeVersioned(w, http.StatusOK, m.Version, m.View())
	}
}

// ----- supplier parts -----

type supplierPartList struct {
	Items []sourcing.SupplierPartView `json:"items"`
}

func (h *sourcingHandlers) listPartSPs(w http.ResponseWriter, r *http.Request) {
	ps, err := h.svc.ListPartSupplierParts(r.Context(), r.PathValue("id"), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := supplierPartList{Items: make([]sourcing.SupplierPartView, len(ps))}
	for i, p := range ps {
		out.Items[i] = p.View()
	}
	apierr.WriteJSON(w, http.StatusOK, out)
}

func (h *sourcingHandlers) createSP(w http.ResponseWriter, r *http.Request) {
	var in sourcing.SupplierPartCreate
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.CreateSupplierPart(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeCreated(w, "/supplier-parts", p.ID.Hex(), p.Version, p.View())
}

func (h *sourcingHandlers) listSPs(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.ListSupplierParts(r.Context(), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}

func (h *sourcingHandlers) getSP(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.GetSupplierPart(r.Context(), r.PathValue("id"))
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p.View())
}

func (h *sourcingHandlers) patchSP(w http.ResponseWriter, r *http.Request) {
	var in sourcing.SupplierPartPatch
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		apierr.Write(w, r, err)
		return
	}
	p, err := h.svc.UpdateSupplierPart(r.Context(), actor(r), r.PathValue("id"), version, in)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	writeVersioned(w, http.StatusOK, p.Version, p.View())
}

// spStatus serves deactivate (to = inactive) or activate (to = active).
func (h *sourcingHandlers) spStatus(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		version, err := httpx.IfMatch(r)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		p, err := h.svc.SetSupplierPartStatus(r.Context(), actor(r), r.PathValue("id"), version, to)
		if err != nil {
			apierr.Write(w, r, err)
			return
		}
		writeVersioned(w, http.StatusOK, p.Version, p.View())
	}
}

// ----- deletes (admin) -----

func (h *sourcingHandlers) deleteCompany(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.DeleteCompany)
}

func (h *sourcingHandlers) deleteMP(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.DeleteManufacturerPart)
}

func (h *sourcingHandlers) deleteSP(w http.ResponseWriter, r *http.Request) {
	deleteHandler(w, r, h.svc.DeleteSupplierPart)
}
