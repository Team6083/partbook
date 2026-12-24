package api

import (
	"log/slog"
	"net/http"

	"github.com/team6083/partbook/internal/audit"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
)

// Deps are the collaborators the handlers need. Routes may be called with the zero Deps (the route table does not use
// them until a request arrives).
type Deps struct {
	Catalog  *catalog.Service
	Parts    *parts.Service
	Sourcing *sourcing.Service
	Audit    *audit.Service
	Imports  *imports.Service
	External *external.Service
	// ExternalSources are the configured sources, name to URL ("" for none);
	// a state of one holds at most ExternalMaxRecords records.
	ExternalSources    map[string]string
	ExternalMaxRecords int
}

// Routes is the route table of the API. Every route must also be described
// in api/openapi.yaml; TestRoutesMatchOpenAPI enforces both directions.
func Routes(d Deps) []Route {
	routes := []Route{
		{Method: http.MethodGet, Path: "/me", Access: auth.Authenticated, Handler: getMe},
		{Method: http.MethodGet, Path: "/units", Access: auth.User, Handler: listUnits},
	}
	routes = append(routes, (&catalogHandlers{svc: d.Catalog}).routes()...)
	routes = append(routes, (&partHandlers{svc: d.Parts}).routes()...)
	routes = append(routes, (&sourcingHandlers{svc: d.Sourcing}).routes()...)
	routes = append(routes, (&importHandlers{svc: d.Imports}).routes()...)
	routes = append(routes, (&externalHandlers{svc: d.External, sources: d.ExternalSources, maxRecords: d.ExternalMaxRecords}).routes()...)
	return append(routes, (&auditHandlers{svc: d.Audit}).routes()...)
}

// Options configure the HTTP handler.
type Options struct {
	Version, Commit string
	CORSOrigins     []string
	Logger          *slog.Logger
	// Observe receives one Observation per finished request (metrics).
	Observe func(httpx.Observation)
}

// NewHandler builds the complete API handler: middleware stack around the
// route table. a authenticates and authorizes each route.
func NewHandler(a *auth.Authenticator, d Deps, o Options) http.Handler {
	mux := Mount(Routes(d), func(l auth.Level, h http.Handler) http.Handler { return a.Protect(l, h) })
	return httpx.Chain(mux,
		httpx.RequestID(),
		httpx.VersionHeaders(o.Version, o.Commit),
		httpx.Instrument(httpx.InstrumentOptions{Logger: o.Logger, Observe: o.Observe}),
		httpx.Recover(),
		httpx.CORS(o.CORSOrigins),
	)
}
