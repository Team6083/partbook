// Package app implements the partbook command line: the serve and migrate
// subcommands.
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
	"github.com/team6083/partbook/internal/store"
)

const usage = `usage: partbook [command]

commands:
  serve     run the API server (default)
  migrate   create the MongoDB indexes and upgrade stored data (idempotent), then exit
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
	switch cmd {
	case "serve", "migrate":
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
		return 1
	}
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	logger.Info("starting", "command", cmd, "version", build.Version, "commit", build.Commit, "config", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	switch cmd {
	case "migrate":
		err = Migrate(ctx, cfg, logger)
	default:
		err = Serve(ctx, cfg, ServeOptions{Logger: logger, Build: build})
	}
	if err != nil {
		logger.Error(cmd+" failed", "error", err.Error())
		return 1
	}
	return 0
}

// OSLookup is os.LookupEnv.
func OSLookup(key string) (string, bool) { return os.LookupEnv(key) }

// Migrate creates the MongoDB indexes. It is idempotent.
func Migrate(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	st, err := store.Open(ctx, cfg.MongoURI)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(context.Background()) }()
	if err := store.Migrate(ctx, st.DB); err != nil {
		return err
	}
	logger.Info("migration complete", "database", cfg.MongoDatabase)
	return nil
}
