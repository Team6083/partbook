package api

import (
	"net/http"
	"net/url"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/imports"
)

// importHandlers serve the batch import. They decode the request, call the
// import service and encode its report.
type importHandlers struct{ svc *imports.Service }

// maxImportBytes is the body cap of POST /imports, above the default because
// one request carries a whole batch.
const maxImportBytes = 10 << 20

func (h *importHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodPost, Path: "/imports", Access: auth.Maintainer, MaxBody: maxImportBytes, Handler: h.run},
	}
}

// parseQuery is r.URL.Query() for requests that can write: it refuses a
// malformed query string, of which Query silently drops the bad pairs.
func parseQuery(r *http.Request) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, apierr.InvalidRequest("the query string is malformed")
	}
	return q, nil
}

// parseDryRun reads ?dryRun: absent means true, otherwise only true or false,
// once. Guessing which of two values was meant could write data.
func parseDryRun(r *http.Request) (bool, error) {
	q, err := parseQuery(r)
	if err != nil {
		return false, err
	}
	if !q.Has("dryRun") {
		return true, nil
	}
	if len(q["dryRun"]) > 1 {
		return false, apierr.InvalidRequest("dryRun must be given at most once",
			apierr.FieldError{Field: "dryRun", Code: "invalid", Message: "must be given at most once"})
	}
	switch q.Get("dryRun") {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, apierr.InvalidRequest("dryRun must be true or false",
		apierr.FieldError{Field: "dryRun", Code: "invalid", Message: "must be true or false"})
}

func (h *importHandlers) run(w http.ResponseWriter, r *http.Request) {
	dryRun, err := parseDryRun(r)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	var req imports.Request
	if err := httpx.DecodeJSON(r, &req); err != nil {
		apierr.Write(w, r, err)
		return
	}
	rep, err := h.svc.Run(r.Context(), actor(r), dryRun, req)
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	if rep.Failed() && !dryRun {
		apierr.Write(w, r, rep.FailureError())
		return
	}
	apierr.WriteJSON(w, http.StatusOK, rep)
}
