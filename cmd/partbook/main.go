// Command partbook is the parts master data service.
package main

import (
	"os"

	"github.com/team6083/partbook/internal/app"
)

// Set at build time: -ldflags "-X main.version=1.2.3 -X main.commit=abc1234".
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	os.Exit(app.Main(os.Args[1:], app.OSLookup, os.Stdout, os.Stderr,
		app.BuildInfo{Version: version, Commit: commit}))
}
