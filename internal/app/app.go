// Package app implements the partbook command line: the serve, migrate and
// check-variants subcommands.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/team6083/partbook/internal/config"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
)

const usage = `usage: partbook [command]

commands:
  serve     run the API server (default)
  migrate   create the MongoDB indexes, upgrade stored data and rebuild the
            search text of parts (idempotent), then exit
  check-variants
            list the variants with values their template part does not list in
            variantParameters; read-only; exit 0 none, 1 some, 2 failure
  help      show this help

Configuration is read from environment variables; see docs/configuration.md.
`

// BuildInfo identifies the running binary.
type BuildInfo struct {
	Version string
	Commit  string
}

// Main runs the command line and returns the process exit code.
func Main(args []string, getenv func(string) (string, bool), stdout, stderr io.Writer, build BuildInfo) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	// The exit code of a failure, and where the log goes: check-variants keeps
	// 1 for "found some" and stdout for its report.
	failed, logs := 1, stdout
	if cmd == "check-variants" {
		failed, logs = 2, stderr
	}
	switch cmd {
	case "serve", "migrate", "check-variants":
	case "help", "-h", "--help":
		_, _ = io.WriteString(stdout, usage)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "partbook: unknown command %q\n\n%s", cmd, usage)
		return 2
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "partbook:", err)
		return failed
	}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	logger.Info("starting", "command", cmd, "version", build.Version, "commit", build.Commit, "config", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	found := false
	switch cmd {
	case "check-variants":
		found, err = CheckVariants(ctx, cfg, stdout)
	case "migrate":
		err = Migrate(ctx, cfg, logger)
	default:
		err = Serve(ctx, cfg, ServeOptions{Logger: logger, Build: build})
	}
	if err != nil {
		logger.Error(cmd+" failed", "error", err.Error())
		return failed
	}
	if found {
		return 1
	}
	return 0
}

// OSLookup is os.LookupEnv.
func OSLookup(key string) (string, bool) { return os.LookupEnv(key) }

// Migrate creates the MongoDB indexes, upgrades stored data and brings the
// search text of every part up to date. It is idempotent.
func Migrate(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	st, err := store.Open(ctx, cfg.MongoURI)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(context.Background()) }()
	if err := store.Migrate(ctx, st.DB); err != nil {
		return err
	}
	changed, truncated, err := search.Rebuild(ctx, st)
	if err != nil {
		return fmt.Errorf("rebuild the search text of parts: %w", err)
	}
	for _, id := range truncated {
		logger.Warn("the search text of a part is too long and was cut; q does not find the part by the rest", "partId", id.Hex())
	}
	logger.Info("rebuilt the search text of parts", "changed", changed)
	logger.Info("migration complete", "database", cfg.MongoDatabase)
	return nil
}
