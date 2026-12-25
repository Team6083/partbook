package api

import (
	"net/http"
	"strconv"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/httpx"
)

// externalHandlers serve the configured external sources. They decode the
// request, call the engine and encode its report.
type externalHandlers struct {
	svc        *external.Service
	sources    map[string]string // name to URL, "" for none
	maxRecords int
}

const (
	// maxStateBytes is the body cap of a preview or apply, which carries
	// everything a source has.
	maxStateBytes      = 32 << 20
	defaultMaxRemovals = 20
)

func (h *externalHandlers) routes() []Route {
	const path = "/external-sources/{name}"
	return []Route{
		{Method: http.MethodGet, Path: path, Access: auth.User, Handler: h.get},
		{Method: http.MethodPost, Path: path + "/preview", Access: auth.SourcePreview, MaxBody: maxStateBytes, Handler: h.preview},
		{Method: http.MethodPut, Path: path + "/state", Access: auth.SourceApply, MaxBody: maxStateBytes, Handler: h.apply},
	}
}

type externalSource struct {
	Name    string  `json:"name"`
	URL     *string `json:"url"`
	Version int     `json:"version"`
}

// source returns the configured source named in the path.
func (h *externalHandlers) source(r *http.Request) (name, url string, err error) {
	name = r.PathValue("name")
	url, ok := h.sources[name]
	if !ok {
		return "", "", apierr.NotFound("no such external source")
	}
	return name, url, nil
}

func (h *externalHandlers) get(w http.ResponseWriter, r *http.Request) {
	name, url, err := h.source(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	version, err := h.svc.Version(r.Context(), name)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	out := externalSource{Name: name, Version: version}
	if url != "" {
		out.URL = &url
	}
	httpx.SetETag(w, version)
	apierr.WriteJSON(w, http.StatusOK, out)
}

func parseMaxRemovals(r *http.Request) (int, error) {
	q, err := parseQuery(r)
	if err != nil {
		return 0, err
	}
	if !q.Has("maxRemovals") {
		return defaultMaxRemovals, nil
	}
	n, err := strconv.Atoi(q.Get("maxRemovals"))
	code := domain.FieldInvalid
	switch {
	case err == nil && n >= 0:
		return n, nil
	case err == nil:
		code = domain.FieldOutOfRange
	}
	return 0, apierr.InvalidRequest("maxRemovals must be an integer of 0 or more",
		apierr.FieldError{Field: "maxRemovals", Code: code, Message: "must be an integer of 0 or more"})
}

// state decodes the body. The four lists are required: one that is left out
// must not mean that the source has no records of that kind any more.
func (h *externalHandlers) state(r *http.Request) (external.State, error) {
	var s external.State
	if err := httpx.DecodeJSON(r, &s); err != nil {
		return s, err
	}
	var missing []apierr.FieldError
	for _, list := range []struct {
		field  string
		absent bool
	}{
		{"categories", s.Categories == nil}, {"parameterTemplates", s.ParameterTemplates == nil},
		{"companies", s.Companies == nil}, {"parts", s.Parts == nil},
	} {
		if list.absent {
			missing = append(missing, apierr.FieldError{Field: list.field, Code: domain.FieldRequired,
				Message: "is required; send [] when the source has none"})
		}
	}
	if len(missing) > 0 {
		return s, apierr.InvalidRequest("the state is incomplete", missing...)
	}
	if n := s.Count(); n > h.maxRecords {
		return s, apierr.PayloadTooLarge("the state has more records than allowed").
			WithDetails("items", n).WithDetails("maxItems", h.maxRecords)
	}
	return s, nil
}

func (h *externalHandlers) preview(w http.ResponseWriter, r *http.Request) {
	name, _, err := h.source(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	maxRemovals, err := parseMaxRemovals(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	state, err := h.state(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	rep, err := h.svc.Preview(r.Context(), actor(r), name, maxRemovals, state)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, rep)
}

func (h *externalHandlers) apply(w http.ResponseWriter, r *http.Request) {
	name, _, err := h.source(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	version, err := httpx.IfMatch(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	maxRemovals, err := parseMaxRemovals(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	state, err := h.state(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	rep, err := h.svc.Apply(r.Context(), actor(r), name, version, maxRemovals, state)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if rep.Failed() {
		apierr.Write(w, r, rep.FailureError())
		return
	}
	httpx.SetETag(w, rep.Version)
	apierr.WriteJSON(w, http.StatusOK, rep)
}
