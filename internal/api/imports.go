package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/imports"
)

// importHandlers serve the batch import. They decode the request, call the
// import service and encode its report.
type importHandlers struct{ svc *imports.Service }

func (h *importHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodPost, Path: "/imports", Access: auth.Maintainer, Handler: h.run},
	}
}

// parseDryRun reads ?dryRun: absent means true, otherwise only true or false.
func parseDryRun(r *http.Request) (bool, error) {
	q := r.URL.Query()
	if !q.Has("dryRun") {
		return true, nil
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

// failedImport is the body of a real run that found errors: the report
// (spec section 7) plus the standard error object.
type failedImport struct {
	imports.Report
	Error importError `json:"error"`
}

type importError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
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
		apierr.WriteJSON(w, http.StatusBadRequest, failedImport{Report: *rep, Error: importError{
			Code:    apierr.CodeInvalidRequest,
			Message: "the import has errors; nothing was written",
			Details: map[string]any{"errorCount": rep.Summary.Errors},
		}})
		return
	}
	apierr.WriteJSON(w, http.StatusOK, rep)
}
