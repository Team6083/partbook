// Package synccli implements partbook-sync, which checks the files of an
// external source, previews and applies them, and exports data to them.
package synccli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/syncrepo"
)

// Exit codes.
const (
	exitOK       = 0
	exitData     = 1 // the data has problems
	exitFailed   = 2 // usage, configuration, network, server
	exitConflict = 3 // the source moved on: start over
)

const usage = `usage: partbook-sync <command> [flags]

commands:
  check      check the files without a server
  version    print the source's version number
  preview    show what applying the files would change
  apply      make the server's data of the source equal to the files
  export     write data that partbook manages as files, to be taken over
  help       show this help

flags:
  --dir DIR          data directory, with partbook.yaml (all commands; default .)
  --max-removals N   preview, apply: how many records may be deactivated or
                     deleted (default: the server's, 20)
  --markdown FILE    preview: also write a report for a pull request comment
  --version N        apply: the version the files are applied on (required)
  --category ID      export: only parts of this category and below (repeatable)
  --no-adopt         export: leave out adopt, for files that are applied to
                     another server

"partbook-sync --version" prints the version of this program.

apply never reads the version itself. Read it with "partbook-sync version"
BEFORE fetching the newest main branch, then apply what you fetched with it.
In any other order an older job can overwrite newer data.

environment (not needed by check):
  PARTBOOK_URL        base URL of the server, such as https://partbook.example.com
  PARTBOOK_TOKEN      an access token; or instead of it, for client credentials:
  OIDC_ISSUER, OIDC_CLIENT_ID, OIDC_CLIENT_SECRET

exit codes:
  0  success
  1  the data has problems (check or report errors, too many removals)
  2  anything else (usage, configuration, network, server)
  3  version conflict: the source moved on, start over
`

type cli struct {
	ctx            context.Context
	getenv         func(string) (string, bool)
	stdout, stderr io.Writer
	redactor       *redactor

	dir, markdown string
	maxRemovals   int // -1: not given
	version       int // 0: not given
	categories    []string
	noAdopt       bool

	// unknownOutcome is set when a request failed in a way that does not tell
	// whether the server carried it out.
	unknownOutcome bool
}

// Main runs the command line and returns the process exit code. build is the
// version of this program.
func Main(ctx context.Context, args []string, getenv func(string) (string, bool), stdout, stderr io.Writer, build string) int {
	r := &redactor{}
	c := &cli{ctx: ctx, getenv: getenv, redactor: r, stdout: redactWriter{stdout, r}, stderr: redactWriter{stderr, r}}
	if len(args) == 0 {
		printf(c.stderr, "%s", usage)
		return exitFailed
	}
	cmd, args := args[0], args[1:]
	run := map[string]func() int{
		"check": c.check, "version": c.sourceVersion, "preview": c.preview, "apply": c.apply, "export": c.export,
	}[cmd]
	switch {
	case cmd == "--version" || cmd == "-version":
		printf(c.stdout, "%s\n", build)
		return exitOK
	case cmd == "help" || cmd == "-h" || cmd == "--help":
		printf(c.stdout, "partbook-sync %s\n\n%s", build, usage)
		return exitOK
	case run == nil:
		printf(c.stderr, "partbook-sync: unknown command %q\n\n%s", cmd, usage)
		return exitFailed
	}

	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.dir, "dir", ".", "")
	c.maxRemovals = -1
	number := func(name string, min int, out *int) {
		fs.Func(name, "", func(s string) error {
			n, err := strconv.Atoi(s)
			if err != nil || n < min {
				return fmt.Errorf("must be a whole number of %d or more", min)
			}
			*out = n
			return nil
		})
	}
	switch cmd {
	case "preview":
		number("max-removals", 0, &c.maxRemovals)
		fs.StringVar(&c.markdown, "markdown", "", "")
	case "apply":
		number("max-removals", 0, &c.maxRemovals)
		number("version", 1, &c.version)
	case "export":
		fs.BoolVar(&c.noAdopt, "no-adopt", false, "")
		fs.Func("category", "", func(s string) error {
			c.categories = append(c.categories, s)
			return nil
		})
	}
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		printf(c.stdout, "%s", usage)
		return exitOK
	case err != nil:
		printf(c.stderr, "partbook-sync %s: %s\n", cmd, clean(err.Error()))
		return exitFailed
	case fs.NArg() > 0:
		printf(c.stderr, "partbook-sync %s: unexpected argument %q\n", cmd, fs.Arg(0))
		return exitFailed
	}
	if cmd == "apply" && c.version == 0 {
		printf(c.stderr, "partbook-sync apply: --version is required. Read it with \"partbook-sync version\" BEFORE\n"+
			"fetching the newest main branch, so that an older job cannot overwrite newer data.\n")
		return exitFailed
	}
	return run()
}

// fail prints err and returns the exit code it stands for.
func (c *cli) fail(err error) int {
	var api *apiError
	if !errors.As(err, &api) {
		printf(c.stderr, "partbook-sync: %s\n", err)
		return exitFailed
	}
	printAPIError(c.stderr, api)
	switch api.Code {
	case apierr.CodeVersionConflict:
		return exitConflict
	case apierr.CodeInvalidRequest, apierr.CodeTooManyRemovals, apierr.CodeDuplicate, apierr.CodePayloadTooLarge:
		return exitData
	}
	if api.Status == http.StatusNotFound {
		printf(c.stderr, "Is the source of partbook.yaml listed in the server's EXTERNAL_SOURCES?\n")
	}
	return exitFailed
}

func (c *cli) load() (*syncrepo.Repo, bool) {
	repo, err := syncrepo.Load(c.dir)
	if err != nil {
		printf(c.stderr, "partbook-sync: %s\n", clean(err.Error()))
		return nil, false
	}
	return repo, true
}

func (c *cli) check() int {
	repo, ok := c.load()
	if !ok {
		return exitFailed
	}
	if problems := repo.Check(); len(problems) > 0 {
		printProblems(c.stdout, problems)
		printf(c.stderr, "%d problems\n", len(problems))
		return exitData
	}
	printf(c.stdout, "ok: %d records of source %s\n", repo.State.Count(), repo.Source)
	return exitOK
}

func sourcePath(source string) string { return "/external-sources/" + url.PathEscape(source) }

func (c *cli) sourceVersion() int {
	repo, ok := c.load()
	if !ok {
		return exitFailed
	}
	client, err := newClient(c.getenv, c.redactor)
	if err != nil {
		return c.fail(err)
	}
	var out struct {
		Version int `json:"version"`
	}
	if err := client.call(c.ctx, requestTimeout, http.MethodGet, sourcePath(repo.Source), nil, nil, &out); err != nil {
		return c.fail(err)
	}
	if out.Version < 1 {
		return c.fail(errors.New("the server did not answer with a version"))
	}
	printf(c.stdout, "%d\n", out.Version)
	return exitOK
}

// send loads and checks the files, then sends them. The returned code is
// meaningful when the report is nil.
func (c *cli) send(method, suffix string, header map[string]string) (*external.Report, int) {
	repo, ok := c.load()
	if !ok {
		return nil, exitFailed
	}
	if problems := repo.Check(); len(problems) > 0 {
		return nil, c.refuse(repo.Source, problems)
	}
	problems, err := repo.PinImages(c.ctx)
	if err != nil {
		return nil, c.fail(err)
	}
	if len(problems) > 0 {
		return nil, c.refuse(repo.Source, problems)
	}
	client, err := newClient(c.getenv, c.redactor)
	if err != nil {
		return nil, c.fail(err)
	}
	body, err := json.Marshal(repo.State)
	if err != nil {
		return nil, c.fail(err)
	}
	// Fetched here, so that a failure is not taken for one of the request.
	if _, err := client.accessToken(c.ctx); err != nil {
		return nil, c.fail(err)
	}
	path := sourcePath(repo.Source) + suffix
	if c.maxRemovals >= 0 {
		path += "?maxRemovals=" + strconv.Itoa(c.maxRemovals)
	}
	var rep external.Report
	if err := client.call(c.ctx, stateTimeout, method, path, body, header, &rep); err != nil {
		code := c.fail(err)
		var api *apiError
		c.unknownOutcome = !errors.As(err, &api) || api.Status >= http.StatusInternalServerError
		return nil, code
	}
	if rep.Source != repo.Source || rep.BaseVersion < 1 {
		c.unknownOutcome = true
		return nil, c.fail(errors.New("the server did not answer with a report"))
	}
	return &rep, exitOK
}

// refuse reports problems of the files, which are then not sent.
func (c *cli) refuse(source string, problems []syncrepo.Problem) int {
	printProblems(c.stderr, problems)
	printf(c.stderr, "%d problems; nothing was sent\n", len(problems))
	if !c.writeMarkdown(checkMarkdown(source, problems)) {
		return exitFailed
	}
	return exitData
}

// writeMarkdown writes the report file, if one is wanted.
func (c *cli) writeMarkdown(content string) bool {
	if c.markdown == "" {
		return true
	}
	if err := os.WriteFile(c.markdown, []byte(c.redactor.redact(content)), 0o644); err != nil {
		printf(c.stderr, "partbook-sync: write the report: %s\n", err)
		return false
	}
	return true
}

func (c *cli) preview() int {
	// Replaced below; stays when the preview fails before there is a report.
	if !c.writeMarkdown(markdownTitle + "**The preview failed.** See the log of the job.\n") {
		return exitFailed
	}
	rep, code := c.send(http.MethodPost, "/preview", nil)
	if rep == nil {
		return code
	}
	printReport(c.stdout, rep)
	if !c.writeMarkdown(reportMarkdown(rep)) {
		return exitFailed
	}
	switch {
	case rep.Failed():
		printf(c.stderr, "the state has errors\n")
		return exitData
	case rep.Removals > rep.MaxRemovals:
		printf(c.stderr, "%d removals are more than the maximum of %d; if that is intended, pass --max-removals\n",
			rep.Removals, rep.MaxRemovals)
		return exitData
	}
	return exitOK
}

func (c *cli) apply() int {
	rep, code := c.send(http.MethodPut, "/state", map[string]string{"If-Match": `"` + strconv.Itoa(c.version) + `"`})
	switch {
	case rep != nil:
		printReport(c.stdout, rep)
		printf(c.stdout, "\nthe source is now at version %d\n", rep.Version)
		return exitOK
	case code == exitConflict:
		printf(c.stderr, "Another apply ran since the version was read. Start over: read the version,\n"+
			"then fetch the newest main branch, then apply.\n")
	case c.unknownOutcome:
		printf(c.stderr, "The state may or may not have been applied: start over\n"+
			"(read the version, fetch, apply) rather than sending it again.\n")
	}
	return code
}
