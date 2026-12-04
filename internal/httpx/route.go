package httpx

import (
	"context"
	"net/http"
)

type routeKey struct{}

type routeHolder struct{ route string }

func withRouteHolder(ctx context.Context, h *routeHolder) context.Context {
	return context.WithValue(ctx, routeKey{}, h)
}

// LabelRoute records the matched route pattern for the access log and
// metrics, taken from r.Pattern (set by http.ServeMux when it dispatches).
// Call it from a handler that is registered on the mux. Requests that never
// reach it keep the label "unmatched".
func LabelRoute(r *http.Request) {
	if h, ok := r.Context().Value(routeKey{}).(*routeHolder); ok && r.Pattern != "" {
		h.route = r.Pattern
	}
}
