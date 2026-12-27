package synccli

// Tests of the workflows of the data repository template: the scripts are taken
// from the YAML files, so that the shipped text is what runs.

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const templateDir = "../../examples/sync-repo"

type step struct {
	Name, Uses, Run, Shell string
}

type job struct {
	If          string
	Needs       any
	Environment string
	Permissions map[string]string
	Timeout     int `yaml:"timeout-minutes"`
	Steps       []step
}

type workflow struct {
	On          map[string]any
	Permissions map[string]string
	Jobs        map[string]job
}

func loadWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	var w workflow
	if err := yaml.Unmarshal([]byte(read(t, filepath.Join(templateDir, ".github/workflows", name))), &w); err != nil {
		t.Fatal(err)
	}
	return w
}

// script is the script of the named step, as GitHub runs it with "shell: bash".
func script(t *testing.T, file, jobName, stepName string) []string {
	t.Helper()
	for _, s := range loadWorkflow(t, file).Jobs[jobName].Steps {
		if s.Name != stepName {
			continue
		}
		if s.Shell != "bash" {
			t.Fatalf("shell of %q is %q; the test runs it as bash", stepName, s.Shell)
		}
		name := filepath.Join(t.TempDir(), "step.sh")
		put(t, filepath.Dir(name), filepath.Base(name), s.Run)
		return []string{"bash", "--noprofile", "--norc", "-eo", "pipefail", name}
	}
	t.Fatalf("no step %q in %s", stepName, file)
	return nil
}

func need(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

// execute runs argv in dir with env added to the environment.
func execute(t *testing.T, dir string, env []string, argv ...string) result {
	t.Helper()
	var out, errs strings.Builder
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &errs
	cmd.Env = append(os.Environ(), env...)
	code := 0
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil {
			t.Fatal(err)
		}
		code = cmd.ProcessState.ExitCode()
	}
	return result{code, out.String(), errs.String()}
}

func writeProgram(t *testing.T, dir, name, content string) {
	t.Helper()
	put(t, dir, name, content)
	if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowStructure(t *testing.T) {
	preview, apply := loadWorkflow(t, "preview.yml"), loadWorkflow(t, "apply.yml")
	raw := read(t, filepath.Join(templateDir, ".github/workflows/preview.yml"))
	for _, s := range []string{"PARTBOOK_APPLY", "partbook-apply", "environment:"} {
		if strings.Contains(raw, s) {
			t.Errorf("preview.yml mentions %q", s)
		}
	}
	if _, ok := preview.On["pull_request"]; !ok || len(preview.On) != 1 {
		t.Errorf("preview.yml runs on %v", preview.On)
	}
	// edited: the base branch of a pull request can change.
	on, _ := preview.On["pull_request"].(map[string]any)
	if types, _ := on["types"].([]any); !slices.Contains(types, any("edited")) {
		t.Errorf("preview.yml: types %v", types)
	}
	// The script test sets HEAD_SHA itself, so look at where it comes from.
	if !strings.Contains(raw, "HEAD_SHA: ${{ github.event.pull_request.head.sha }}") {
		t.Error("preview.yml does not pass the head commit to the comment")
	}
	// The merge needs the branches, and the script test sets BASE_REF itself.
	// The comment names the base branch too.
	for part, want := range map[string]int{"fetch-depth: 0": 2, "BASE_REF: ${{ github.event.pull_request.base.ref }}": 3} {
		if n := strings.Count(raw, part); n != want {
			t.Errorf("preview.yml: %q is there %d times", part, n)
		}
	}
	// The URLs of images need the whole history.
	if s := read(t, filepath.Join(templateDir, ".github/workflows/apply.yml")); strings.Count(s, "fetch-depth: 0") != 1 {
		t.Error("apply.yml has no fetch-depth: 0")
	}
	if apply.Jobs["apply"].Environment != "partbook-apply" || apply.Jobs["apply"].If != "github.ref == 'refs/heads/main'" {
		t.Errorf("apply job: %+v", apply.Jobs["apply"])
	}
	read1 := map[string]string{"contents": "read"}
	permissions := map[string]map[string]string{
		"check": read1, "apply": read1,
		"preview": {"contents": "read", "pull-requests": "write"},
	}
	for _, w := range []workflow{preview, apply} {
		if w.Permissions == nil || len(w.Permissions) != 0 {
			t.Errorf("workflow permissions: %v", w.Permissions)
		}
		for name, j := range w.Jobs {
			if got, want := j.Permissions, permissions[name]; len(want) == 0 || !maps.Equal(got, want) {
				t.Errorf("%s: permissions %v", name, got)
			}
			// A skipped required check counts as passed.
			if j.Needs != nil {
				t.Errorf("%s needs %v", name, j.Needs)
			}
			if j.Timeout <= int(stateTimeout.Minutes()) {
				t.Errorf("%s: timeout %d", name, j.Timeout)
			}
		}
	}

	var action struct{ Runs struct{ Steps []step } }
	actionFile := filepath.Join(templateDir, ".github/actions/setup-partbook-sync/action.yml")
	if err := yaml.Unmarshal([]byte(read(t, actionFile)), &action); err != nil {
		t.Fatal(err)
	}
	steps := action.Runs.Steps
	for _, w := range []workflow{preview, apply} {
		for _, j := range w.Jobs {
			steps = append(steps, j.Steps...)
		}
	}
	for _, s := range steps {
		if strings.Contains(s.Run, "${{") {
			t.Errorf("an expression in the script of %q", s.Name)
		}
		if s.Uses != "" && !strings.HasPrefix(s.Uses, "actions/") && s.Uses != "./.github/actions/setup-partbook-sync" {
			t.Errorf("uses %s", s.Uses)
		}
	}

	expect(t, run(nil, "check", "--dir", templateDir), exitOK, "ok: 11 records")
}

func TestSetupRefusesAnUnpinnedVersion(t *testing.T) {
	need(t, "bash")
	var action struct {
		Runs struct {
			Steps []struct {
				Run string
				Env map[string]string
			}
		}
	}
	file := filepath.Join(templateDir, ".github/actions/setup-partbook-sync/action.yml")
	if err := yaml.Unmarshal([]byte(read(t, file)), &action); err != nil {
		t.Fatal(err)
	}
	s := action.Runs.Steps[len(action.Runs.Steps)-1]
	bin := t.TempDir()
	writeProgram(t, bin, "go", "#!/bin/sh\necho \"go $*\"\n")
	for version, ok := range map[string]bool{
		s.Env["PARTBOOK_SYNC_VERSION"]:       false, // as shipped
		"":                                   false,
		"latest":                             false,
		"main":                               false,
		"bc4a141":                            false,
		"v1.2.3":                             true,
		"v1.2.3-rc.1":                        true,
		"v0.0.0-20261220055936-94a07cab7418": true,
		"94a07cab74186728cbc823d3734d7813be82f3fc": true,
	} {
		r := execute(t, bin, []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "PARTBOOK_SYNC_VERSION=" + version},
			"bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", s.Run)
		if ok {
			expect(t, r, 0, "go install github.com/team6083/partbook/cmd/partbook-sync@"+version)
		} else {
			expect(t, r, exitFailed, "::error::Set PARTBOOK_SYNC_VERSION")
		}
	}
}

// requireToken is what GitHub does with a private repository.
func requireToken(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "x-access-token" || pass != gitToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// applyRepo is a data repository as the apply job sees it: a remote that wants
// the token, an author's clone to push from, and the job's clone.
type applyRepo struct {
	t                *testing.T
	s                *server
	author, job, bin string
	script, env      []string
	real             string // the built partbook-sync
}

const gitToken = "git-token"

func newApplyRepo(t *testing.T) *applyRepo {
	t.Helper()
	need(t, "bash", "git")
	root := t.TempDir()
	r := &applyRepo{t: t, s: newServer(t), author: filepath.Join(root, "author"), job: filepath.Join(root, "job"),
		bin: filepath.Join(root, "bin"), script: script(t, "apply.yml", "apply", "Apply the newest main")}
	r.real = filepath.Join(root, "real", "partbook-sync")
	if out, err := exec.Command("go", "build", "-o", r.real, "../../cmd/partbook-sync").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Records the calls, and runs hooks/<n> before the n-th apply.
	writeProgram(t, r.bin, "partbook-sync", `#!/bin/sh
echo "$*" >> "$BIN/calls"
if [ "$1" = apply ]; then
  n=$(grep -c '^apply' "$BIN/calls")
  if [ -f "$BIN/hooks/$n" ]; then sh -e "$BIN/hooks/$n" >&2 || exit 99; fi
fi
exec "$REAL" "$@"
`)
	r.env = []string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com",
		"PATH=" + r.bin + ":" + os.Getenv("PATH"), "BIN=" + r.bin, "REAL=" + r.real,
		"PARTBOOK_URL=" + r.s.url, "PARTBOOK_TOKEN=apply-token",
		"AUTHOR=" + r.author,
	}

	bare := filepath.Join(root, "remote", "data.git")
	r.git(root, "init", "--quiet", "--bare", "--initial-branch=main", bare)
	if err := os.CopyFS(r.author, os.DirFS(templateDir)); err != nil {
		t.Fatal(err)
	}
	r.git(r.author, "init", "--quiet", "--initial-branch=main")
	r.git(r.author, "remote", "add", "origin", bare)
	r.push("first")

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1"}}
	ts := httptest.NewServer(requireToken(backend))
	t.Cleanup(ts.Close)
	r.git(root, "clone", "--quiet", "file://"+bare, r.job)
	r.git(r.job, "remote", "set-url", "origin", ts.URL+"/data.git")
	return r
}

func (r *applyRepo) git(dir string, args ...string) string {
	r.t.Helper()
	res := execute(r.t, dir, r.env, append([]string{"git"}, args...)...)
	if res.code != 0 {
		r.t.Fatalf("git %v: %s", args, res.stderr)
	}
	return strings.TrimSpace(res.stdout)
}

func (r *applyRepo) push(message string) {
	r.t.Helper()
	r.git(r.author, "add", "-A")
	r.git(r.author, "commit", "--quiet", "-m", message)
	r.git(r.author, "push", "--quiet", "origin", "main")
}

// run runs the step as the job would, and returns the calls of partbook-sync.
func (r *applyRepo) run(maxRemovals string, env ...string) (result, []string) {
	r.t.Helper()
	calls := filepath.Join(r.bin, "calls")
	_ = os.Remove(calls)
	env = append(slices.Concat(r.env, []string{"GIT_TOKEN=" + gitToken, "MAX_REMOVALS=" + maxRemovals}), env...)
	res := execute(r.t, r.job, env, r.script...)
	data, _ := os.ReadFile(calls)
	return res, strings.FieldsFunc(string(data), func(c rune) bool { return c == '\n' })
}

func (r *applyRepo) version() int {
	r.t.Helper()
	res := run(r.s.env(), "version", "--dir", r.author)
	n, err := strconv.Atoi(strings.TrimSpace(res.stdout))
	if err != nil {
		r.t.Fatalf("version: %+v", res)
	}
	return n
}

// hook makes another job run before the n-th apply: it changes a company, and
// applies that.
func (r *applyRepo) hook(n int) {
	r.t.Helper()
	put(r.t, r.bin, "hooks/"+strconv.Itoa(n), `cd "$AUTHOR"
echo "description: other job $(git rev-list --count HEAD)" > line
grep -v '^description:' companies/acme.yaml > new
cat new line > companies/acme.yaml
rm new line
git commit --quiet -am other
git push --quiet origin main
"$REAL" apply --version "$("$REAL" version)"
`)
}

func (r *applyRepo) company(name string) string {
	r.t.Helper()
	for _, c := range r.s.items("/companies?limit=200") {
		if c["name"] == name {
			d, _ := c["description"].(string)
			return d
		}
	}
	r.t.Fatalf("no company %s", name)
	return ""
}

func TestApplyScript(t *testing.T) {
	r := newApplyRepo(t)

	res, calls := r.run("")
	expect(t, res, exitOK, "create 11,", "now at version 2")
	if len(calls) != 2 || calls[0] != "version" || calls[1] != "apply --version 1" {
		t.Errorf("calls: %q", calls)
	}
	// The token is not left behind.
	if config := read(t, filepath.Join(r.job, ".git/config")); strings.Contains(config, gitToken) || strings.Contains(config, "helper") {
		t.Errorf("config:\n%s", config)
	}

	// Another job applies between the version and the apply, and yet another
	// commit is pushed: the retry applies the newest.
	r.hook(1)
	hook := read(t, filepath.Join(r.bin, "hooks/1"))
	put(t, r.bin, "hooks/1", hook+`echo "description: newest" >> companies/corner-shop.yaml
git commit --quiet -am newest
git push --quiet origin main
`)
	res, calls = r.run("")
	expect(t, res, exitOK, "version_conflict", "now at version 4")
	if want := []string{"version", "apply --version 2", "version", "apply --version 3"}; !slices.Equal(calls, want) {
		t.Errorf("calls: %q, want %q", calls, want)
	}
	if got := r.company("Corner Shop"); got != "newest" {
		t.Errorf("description %q", got)
	}
	if head, main := r.git(r.job, "rev-parse", "HEAD"), r.git(r.author, "rev-parse", "main"); head != main {
		t.Errorf("job at %s, main is %s", head, main)
	}
	if err := os.RemoveAll(filepath.Join(r.bin, "hooks")); err != nil {
		t.Fatal(err)
	}

	// It gives up after 5 conflicts.
	for n := 1; n <= 6; n++ {
		r.hook(n)
	}
	before := r.version()
	res, calls = r.run("")
	expect(t, res, exitConflict, "version_conflict")
	if len(calls) != 10 || r.version() != before+5 {
		t.Errorf("calls: %q, version %d, was %d", calls, r.version(), before)
	}
}

// An image is applied with the URL of the commit that changed it, and a later
// commit does not change the part.
func TestApplyScriptWithAnImage(t *testing.T) {
	r := newApplyRepo(t)
	put(t, r.author, "partbook.yaml", "formatVersion: 1\nsource: sample\nimageUrl: https://raw.example.com/{commit}/{path}\n")
	put(t, r.author, samplePart, read(t, filepath.Join(r.author, samplePart))+"\nimages:\n  - path: ./r.png\n")
	put(t, r.author, filepath.Join(filepath.Dir(samplePart), "r.png"), "\x89PNG\r\n\x1a\n")
	r.push("image")
	commit := r.git(r.author, "rev-parse", "HEAD")
	res, _ := r.run("")
	expect(t, res, exitOK)
	image := func() any {
		t.Helper()
		for _, p := range r.s.items("/parts") {
			if list := p["images"].([]any); len(list) > 0 {
				return list[0].(obj)["url"]
			}
		}
		return nil
	}
	want := "https://raw.example.com/" + commit + "/" + filepath.ToSlash(filepath.Dir(samplePart)) + "/r.png"
	if got := image(); got != want {
		t.Errorf("url %v, want %s", got, want)
	}
	put(t, r.author, "README.md", "changed")
	r.push("other")
	res, _ = r.run("")
	expect(t, res, exitOK)
	if got := image(); got != want {
		t.Errorf("after another commit: %v", got)
	}

	// Not committed: nothing is sent.
	put(t, r.author, filepath.Join(filepath.Dir(samplePart), "r.png"), "\x89PNG\r\n\x1a\nnew")
	r.s.taken()
	report := filepath.Join(t.TempDir(), "report.md")
	expect(t, run(r.s.env(), "preview", "--dir", r.author, "--markdown", report), exitData, "images[0].path: the image is not committed", "nothing was sent")
	if got := r.s.taken(); len(got) > 0 || !strings.Contains(read(t, report), "not committed") {
		t.Errorf("requests %v, report %s", got, read(t, report))
	}
}

// "git fetch origin main" takes a tag named main before the branch, and leaves
// origin/main behind.
func TestApplyScriptWithATagNamedMain(t *testing.T) {
	r := newApplyRepo(t)
	r.git(r.author, "push", "--quiet", "origin", "refs/heads/main:refs/tags/main")
	const file = "companies/corner-shop.yaml"
	put(t, r.author, file, read(t, filepath.Join(r.author, file))+"description: newest\n")
	r.git(r.author, "commit", "--quiet", "-am", "newest")
	r.git(r.author, "push", "--quiet", "origin", "refs/heads/main")

	res, _ := r.run("")
	expect(t, res, exitOK)
	if head, main := r.git(r.job, "rev-parse", "HEAD"), r.git(r.author, "rev-parse", "refs/heads/main"); head != main {
		t.Errorf("job at %s, main is %s", head, main)
	}
	if got := r.company("Corner Shop"); got != "newest" {
		t.Errorf("description %q", got)
	}
}

func TestApplyScriptFailuresAndMaxRemovals(t *testing.T) {
	r := newApplyRepo(t)
	res, _ := r.run("")
	expect(t, res, exitOK)

	// Failures end the job with their code, without a retry.
	res, calls := r.run("", "PARTBOOK_TOKEN=wrong")
	expect(t, res, exitFailed, "unauthenticated")
	if len(calls) != 1 {
		t.Errorf("calls: %q", calls)
	}
	// Without the token the private remote refuses.
	res, calls = r.run("", "GIT_TOKEN=wrong")
	if res.code == 0 || len(calls) != 1 {
		t.Errorf("exit %d, calls %q\n%s", res.code, calls, res.stderr)
	}

	// Removing the part is 3 removals.
	if err := os.Remove(filepath.Join(r.author, filepath.FromSlash(samplePart))); err != nil {
		t.Fatal(err)
	}
	r.push("remove")

	for _, invalid := range []string{"-1", "abc", "1.5", " 3", "3; touch injected", "$(touch injected)", "3\n4", "99999999999999999999"} {
		res, calls = r.run(invalid)
		expect(t, res, exitFailed, "max_removals must be a whole number")
		if len(calls) != 0 {
			t.Errorf("%q: calls %q", invalid, calls)
		}
	}
	if _, err := os.Stat(filepath.Join(r.job, "injected")); err == nil {
		t.Error("the input was run")
	}
	before := r.version()
	res, calls = r.run("0")
	expect(t, res, exitData, "too_many_removals")
	if len(calls) != 2 || !strings.HasSuffix(calls[1], " --max-removals 0") || r.version() != before {
		t.Errorf("calls: %q", calls)
	}
	res, _ = r.run("3")
	expect(t, res, exitOK, "removals: 3 (maximum 3)")
	res, calls = r.run("")
	expect(t, res, exitOK)
	if len(calls) != 2 || strings.Contains(calls[1], "max-removals") {
		t.Errorf("calls: %q", calls)
	}
}

// commentStub answers "gh api" from the files of $STUB: pages/*.json are the
// pages of comments, and writes are recorded.
const commentStub = `#!/usr/bin/env bash
set -euo pipefail
[ "$GH_TOKEN" = gh-token ] && [ "$1" = api ] || exit 90
shift
method=GET paginate= filter= field= path=
while [ $# -gt 0 ]; do
  case "$1" in
    --method) method=$2; shift 2 ;;
    --paginate) paginate=1; shift ;;
    --jq) filter=$2; shift 2 ;;
    -F) field=$2; shift 2 ;;
    *) path=$1; shift ;;
  esac
done
echo "$method $path" >> "$STUB/calls"
if [ "$path" = repos/o/r/pulls/7 ]; then
  jq -r "$filter" "$STUB/pull.json"
elif [ "$method" = GET ]; then
  for page in "$STUB"/pages/*.json; do
    jq -r "$filter" "$page"
    [ -n "$paginate" ] || break
  done
else
  [ "${field%%=@*}" = body ] || exit 91
  cp "${field#body=@}" "$STUB/body"
fi
`

func TestCommentScript(t *testing.T) {
	need(t, "bash", "git", "jq")
	argv := script(t, "preview.yml", "preview", "Comment on the pull request")
	const (
		nasty  = "## partbook preview\n\n`a` \"b\" 'c' $(touch injected) ${HOME} `touch injected` %s \\n\n@"
		marker = "<!-- partbook-preview -->\n"
		head   = "0123456789abcdef0123456789abcdef01234567"
		bot    = "github-actions[bot]"
		pull   = "GET repos/o/r/pulls/7"
		list   = "GET repos/o/r/issues/7/comments"
		post   = "POST repos/o/r/issues/7/comments"
	)
	// The job's checkout, for the commit of the base branch.
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		res := execute(t, repo, []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"},
			append([]string{"git", "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		if res.code != 0 {
			t.Fatalf("git %v: %s", args, res.stderr)
		}
		return strings.TrimSpace(res.stdout)
	}
	git("init", "--quiet")
	git("commit", "--quiet", "--allow-empty", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	commit := "Preview of merging commit " + head + " into main (" + git("rev-parse", "HEAD") + ").\n\n"
	comment := func(id int, login, body string) obj {
		return obj{"id": id, "user": obj{"login": login}, "body": body}
	}
	person := comment(1, "someone", marker+"mine")
	quoted := comment(2, bot, "quoting "+marker)
	other := comment(3, bot, "another workflow")
	empty := obj{"id": 4, "user": obj{"login": bot}, "body": nil}
	for name, tt := range map[string]struct {
		pages [][]obj
		want  string
	}{
		"no comments":  {[][]obj{{}}, post},
		"none its own": {[][]obj{{person, quoted, other, empty}}, post},
		"its own": {[][]obj{{person, comment(5, bot, marker+"old")}},
			"PATCH repos/o/r/issues/comments/5"},
		"on a later page": {[][]obj{{person}, {other}, {comment(6, bot, marker), comment(8, bot, marker)}},
			"PATCH repos/o/r/issues/comments/6"},
	} {
		t.Run(name, func(t *testing.T) {
			stub, temp := t.TempDir(), t.TempDir()
			writeProgram(t, stub, "gh", commentStub)
			for i, page := range tt.pages {
				raw, err := json.Marshal(page)
				if err != nil {
					t.Fatal(err)
				}
				put(t, stub, "pages/"+strconv.Itoa(i)+".json", string(raw))
			}
			put(t, stub, "pull.json", `{"state": "open"}`)
			put(t, temp, "preview.md", nasty)
			summary := filepath.Join(temp, "summary")
			env := []string{"PATH=" + stub + ":" + os.Getenv("PATH"), "STUB=" + stub, "RUNNER_TEMP=" + temp, "HEAD_SHA=" + head, "BASE_REF=main",
				"GITHUB_STEP_SUMMARY=" + summary, "GITHUB_REPOSITORY=o/r", "PR_NUMBER=7", "GH_TOKEN=gh-token"}
			expect(t, execute(t, repo, env, argv...), 0)
			if got, want := read(t, filepath.Join(stub, "calls")), list+"\n"+pull+"\n"+tt.want+"\n"; got != want {
				t.Errorf("calls %q, want %q", got, want)
			}
			for _, file := range []string{filepath.Join(stub, "body"), summary} {
				if got := read(t, file); got != marker+commit+nasty {
					t.Errorf("%s: %q", file, got)
				}
			}
			if _, err := os.Stat(filepath.Join(repo, "injected")); err == nil {
				t.Error("the report was run")
			}

			// The checkout failed.
			expect(t, execute(t, temp, env, argv...), 0)
			if got := read(t, filepath.Join(stub, "body")); !strings.Contains(got, " into main (unknown).\n") {
				t.Errorf("body %q", got)
			}

			// Without a report the preview failed before writing one.
			if err := os.Remove(filepath.Join(temp, "preview.md")); err != nil {
				t.Fatal(err)
			}
			expect(t, execute(t, repo, env, argv...), 0)
			if got := read(t, filepath.Join(stub, "body")); !strings.HasPrefix(got, marker+commit) || !strings.Contains(got, "The preview failed") {
				t.Errorf("body %q", got)
			}

			// Merged while the preview ran: the comment is what was reviewed.
			put(t, stub, "pull.json", `{"state": "closed"}`)
			if err := os.Remove(filepath.Join(stub, "calls")); err != nil {
				t.Fatal(err)
			}
			expect(t, execute(t, repo, env, argv...), 0)
			if got := read(t, filepath.Join(stub, "calls")); got != list+"\n"+pull+"\n" {
				t.Errorf("calls for a closed pull request: %q", got)
			}

			// A failing request is not a closed pull request.
			if err := os.Remove(filepath.Join(stub, "pull.json")); err != nil {
				t.Fatal(err)
			}
			if got := execute(t, repo, env, argv...); got.code == 0 {
				t.Errorf("the step passes although the state is unknown: %+v", got)
			}
		})
	}
}

// The job starts at a merge commit with the old base branch, as GitHub leaves it
// after the base branch of a pull request was changed.
func TestMergeScript(t *testing.T) {
	need(t, "bash", "git")
	for _, jobName := range []string{"check", "preview"} {
		t.Run(jobName, func(t *testing.T) {
			argv := script(t, "preview.yml", jobName, "Merge into the current base branch")
			root := t.TempDir()
			remote, checkout := filepath.Join(root, "remote"), filepath.Join(root, "job")
			base := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
			git := func(dir string, args ...string) string {
				t.Helper()
				args = append([]string{"git", "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)
				res := execute(t, dir, base, args...)
				if res.code != 0 {
					t.Fatalf("%v: %s", args, res.stderr)
				}
				return strings.TrimSpace(res.stdout)
			}
			commit := func(branch, from, file, content string) {
				t.Helper()
				git(remote, "checkout", "--quiet", "-B", branch, from)
				put(t, remote, file, content)
				git(remote, "add", "-A")
				git(remote, "commit", "--quiet", "-m", branch)
			}
			git(root, "init", "--quiet", "--initial-branch=main", remote)
			put(t, remote, "first", "first")
			git(remote, "add", "-A")
			git(remote, "commit", "--quiet", "-m", "first")
			commit("old-base", "main", "old", "old")
			commit("head", "main", "change", "change")
			commit("conflict", "main", "change", "other")
			git(remote, "checkout", "--quiet", "-B", "stale", "old-base")
			git(remote, "merge", "--quiet", "--no-edit", "head")
			commit("main", "main", "newest", "newest")
			env := append(slices.Clone(base), "HEAD_SHA="+git(remote, "rev-parse", "head"))
			// As with a fork: the head is only in the history of the merge commit.
			git(remote, "branch", "--quiet", "-D", "head")
			git(root, "clone", "--quiet", "--branch=stale", remote, checkout)

			expect(t, execute(t, checkout, append(env, "BASE_REF=main"), argv...), 0)
			if got := git(checkout, "ls-files"); got != "change\nfirst\nnewest" {
				t.Errorf("files: %q", got)
			}
			res := execute(t, checkout, append(env, "BASE_REF=conflict"), argv...)
			if res.code == 0 || !strings.Contains(res.stdout, "::error::The pull request cannot be merged into conflict.") {
				t.Errorf("conflict: %+v", res)
			}
		})
	}
}

func TestPreviewScript(t *testing.T) {
	need(t, "bash")
	argv := script(t, "preview.yml", "preview", "Preview")
	bin := t.TempDir()
	writeProgram(t, bin, "partbook-sync", "#!/bin/sh\necho \"$*\"\nexit 1\n")
	for label, flags := range map[string]string{"false": "", "true": " --max-removals 1000000000"} {
		env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "RUNNER_TEMP=/tmp/r", "LARGE_REMOVAL=" + label}
		r := execute(t, bin, env, argv...)
		if want := "preview --markdown /tmp/r/preview.md" + flags + "\n"; r.code != exitData || r.stdout != want {
			t.Errorf("label %s: exit %d, %q", label, r.code, r.stdout)
		}
	}
}
