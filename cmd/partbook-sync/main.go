// Command partbook-sync syncs a directory of YAML files to partbook as an
// external source.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/team6083/partbook/internal/synccli"
)

// version can be set at build time: -ldflags "-X main.version=1.2.3".
var version string

func main() {
	if version == "" {
		version = "dev"
		// go install and go run of a released module record its version.
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			version = info.Main.Version
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	code := synccli.Main(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr, version)
	stop()
	os.Exit(code)
}
