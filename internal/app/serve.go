package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/audit"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/config"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/ops"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// ShutdownGrace is how long the server keeps accepting connections after a
// termination signal, with /readyz already answering 503, so that load
// balancers notice before the listener closes. A variable so tests can
// shorten it.
var ShutdownGrace = 5 * time.Second

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
)

// ServeOptions are the non-configuration inputs of Serve.
type ServeOptions struct {
	Logger *slog.Logger
	Build  BuildInfo
	// OnListen, when set, is called once both listeners are bound; opsAddr is
	// nil when the ops server is disabled. Used by tests with ":0" addresses.
	OnListen func(apiAddr, opsAddr net.Addr)
}

// Serve runs the API and ops servers until ctx is cancelled (SIGTERM/SIGINT)
// or a server fails. Cancellation performs the graceful shutdown sequence and
// returns nil; startup failures and server errors are returned.
func Serve(ctx context.Context, cfg config.Config, o ServeOptions) error {
	logger := o.Logger
	if logger == nil {
		logger = slog.Default()
	}

	st, err := store.Open(ctx, cfg.MongoURI)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(context.Background()) }()

	apiLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on LISTEN_ADDR: %w", err)
	}
	var opsLn net.Listener
	if cfg.MetricsEnabled() {
		if opsLn, err = net.Listen("tcp", cfg.MetricsListenAddr); err != nil {
			_ = apiLn.Close()
			return fmt.Errorf("listen on METRICS_LISTEN_ADDR: %w", err)
		}
	}

	opsState := ops.New(st, logger)
	verifier := auth.NewVerifier(auth.VerifierConfig{
		Issuer: cfg.OIDCIssuer, Audience: cfg.OIDCAudience, ClockSkew: cfg.OIDCClockSkew, Logger: logger,
	})
	authn := auth.New(verifier, auth.RoleConfig{
		Allowed: cfg.AllowedRoles, Maintainer: cfg.MaintainerRoles, Admin: cfg.AdminRoles,
		SourcePreview: cfg.ExternalSourcePreviewRoles, SourceApply: cfg.ExternalSourceApplyRoles,
	})
	catalogSvc, partsSvc, sourcingSvc := catalog.New(st), parts.New(st), sourcing.New(st)
	deps := api.Deps{
		Catalog: catalogSvc, Parts: partsSvc, Sourcing: sourcingSvc, Audit: audit.New(st),
		Imports:  imports.New(st, catalogSvc, partsSvc, sourcingSvc, cfg.ImportMaxItems),
		External: external.New(st), ExternalSources: cfg.ExternalSources, ExternalMaxRecords: cfg.ExternalSourceMaxRecords,
	}
	apiSrv := newServer(api.NewHandler(authn, deps, api.Options{
		Version: o.Build.Version, Commit: o.Build.Commit, CORSOrigins: cfg.CORSAllowedOrigins,
		Logger: logger, Observe: opsState.Observe,
	}), logger)

	errCh := make(chan error, 2)
	go func() {
		if err := ignoreClosed(apiSrv.Serve(apiLn)); err != nil {
			errCh <- fmt.Errorf("api server: %w", err)
		}
	}()
	var opsSrv *http.Server
	var opsAddr net.Addr
	if opsLn != nil {
		// The standard puts the version headers on every response, ops included.
		opsSrv = newServer(httpx.VersionHeaders(o.Build.Version, o.Build.Commit)(opsState.Handler()), logger)
		opsAddr = opsLn.Addr()
		go func() {
			if err := ignoreClosed(opsSrv.Serve(opsLn)); err != nil {
				errCh <- fmt.Errorf("ops server: %w", err)
			}
		}()
	}
	logger.Info("listening", "api_addr", apiLn.Addr().String(), "ops_addr", addrString(opsAddr))
	if o.OnListen != nil {
		o.OnListen(apiLn.Addr(), opsAddr)
	}

	var serveErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received", "grace", ShutdownGrace.String())
		opsState.SetNotReady()
		// Keep serving while probes and load balancers notice.
		select {
		case <-time.After(ShutdownGrace):
		case serveErr = <-errCh:
		}
	case serveErr = <-errCh:
	}

	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	opsState.SetNotReady()
	shutdownErr := apiSrv.Shutdown(sctx)
	if opsSrv != nil {
		shutdownErr = errors.Join(shutdownErr, opsSrv.Shutdown(sctx))
	}
	if shutdownErr != nil {
		_ = apiSrv.Close()
		if opsSrv != nil {
			_ = opsSrv.Close()
		}
	}
	logger.Info("shutdown complete")
	return errors.Join(serveErr, shutdownErr)
}

func newServer(h http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
}

func ignoreClosed(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func addrString(a net.Addr) string {
	if a == nil {
		return "off"
	}
	return a.String()
}
