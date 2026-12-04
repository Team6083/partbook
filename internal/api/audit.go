package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/audit"
	"github.com/team6083/partbook/internal/auth"
)

// auditReadAccess is who may read the audit log (GET /audit-events). The
// owner's answer to spec section 9, A4 is "maintainer and above" (admins are
// always maintainers too). To open the log to every user, or to restrict it
// to admins, change this one constant.
const auditReadAccess = auth.Maintainer

// auditHandlers serve the audit log. They only decode the request, call the
// audit service and encode the result.
type auditHandlers struct{ svc *audit.Service }

func (h *auditHandlers) routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/audit-events", Access: auditReadAccess, Handler: h.list},
	}
}

func (h *auditHandlers) list(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.List(r.Context(), r.URL.Query())
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	apierr.WriteJSON(w, http.StatusOK, page)
}
