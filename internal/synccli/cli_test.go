package synccli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUsage(t *testing.T) {
	dir := sample(t)
	expect(t, run(nil), exitFailed, "usage:")
	expect(t, run(nil, "nope"), exitFailed, "unknown command")
	expect(t, run(nil, "help"), exitOK, "test-build", "BEFORE")
	expect(t, run(nil, "apply", "-h"), exitOK, "usage:")
	if r := run(nil, "--version"); r.code != 0 || r.stdout != "test-build\n" {
		t.Errorf("--version: %+v", r)
	}
	expect(t, run(nil, "apply", "--dir", dir), exitFailed, "--version is required", "BEFORE")
	expect(t, run(nil, "apply", "--dir", dir, "--version", "0"), exitFailed, "1 or more")
	expect(t, run(nil, "preview", "--max-removals", "-1"), exitFailed, "0 or more")
	expect(t, run(nil, "check", "--max-removals", "1"), exitFailed, "not defined")
	expect(t, run(nil, "check", "extra"), exitFailed, "unexpected argument")
	// A directory without the marker is never an empty source.
	for _, cmd := range [][]string{{"check"}, {"version"}, {"preview"}, {"apply", "--version", "1"}, {"export"}} {
		expect(t, run(nil, append(cmd, "--dir", t.TempDir())...), exitFailed, "partbook.yaml not found")
	}
}

func TestConfigurationProblemsAreReportedTogether(t *testing.T) {
	dir := sample(t)
	for name, tt := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"nothing": {nil, []string{"PARTBOOK_URL is not set", "no credentials"}},
		"both": {map[string]string{"PARTBOOK_URL": "ftp://x", "PARTBOOK_TOKEN": "t", "OIDC_ISSUER": "https://i"},
			[]string{"PARTBOOK_URL must be", "not both"}},
		"half": {map[string]string{"OIDC_CLIENT_ID": "id"},
			[]string{"PARTBOOK_URL", "OIDC_ISSUER is not set", "OIDC_CLIENT_SECRET is not set"}},
		"user in URL": {map[string]string{"PARTBOOK_URL": "https://u:pw@host", "PARTBOOK_TOKEN": "a b"},
			[]string{"without user", "must not contain spaces"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(tt.env, "version", "--dir", dir)
			expect(t, r, exitFailed, tt.want...)
			if strings.Contains(r.stdout+r.stderr, "pw@") {
				t.Error("a password was printed")
			}
		})
	}
	// check needs no configuration.
	expect(t, run(nil, "check", "--dir", dir), exitOK, "ok: 11 records")
}

func TestPreviewAndApply(t *testing.T) {
	s := newServer(t)
	env, dir := s.env(), sample(t)
	report := filepath.Join(t.TempDir(), "report.md")

	if r := run(env, "version", "--dir", dir); r.code != 0 || r.stdout != "1\n" {
		t.Fatalf("version: %+v", r)
	}
	r := run(env, "preview", "--dir", dir, "--markdown", report)
	expect(t, r, exitOK, "create 11,", "removals: 0 (maximum 20)", "[r-10k-0402] (part)")
	if md := read(t, report); !strings.Contains(md, "create 11,") && !strings.Contains(md, "Create 11,") {
		t.Errorf("report:\n%s", md)
	}
	s.taken()
	r = run(env, "apply", "--dir", dir, "--version", "1")
	expect(t, r, exitOK, "now at version 2")
	// apply must not read the version: that would defeat the order of steps.
	if got := s.taken(); !slices.Equal(got, []string{"PUT /api/v1/external-sources/sample/state"}) {
		t.Errorf("requests of apply: %v", got)
	}
	if r := run(env, "version", "--dir", dir); r.stdout != "2\n" {
		t.Fatalf("version: %+v", r)
	}

	r = run(env, "apply", "--dir", dir, "--version", "1")
	expect(t, r, exitConflict, "version_conflict", "Start over")

	// Changes and removals: two parts of the sample go.
	put(t, dir, "companies/acme.yaml", "key: acme\nname: Acme\nisManufacturer: true\n")
	if err := os.Remove(filepath.Join(dir, samplePart)); err != nil {
		t.Fatal(err)
	}
	r = run(env, "preview", "--dir", dir, "--max-removals", "1", "--markdown", report)
	expect(t, r, exitData, "removals: 3 (maximum 1)", "deactivate:", "aliases[0]", "--max-removals")
	if strings.Index(r.stdout, "deactivate:") > strings.Index(r.stdout, "update:") {
		t.Errorf("removals are not first:\n%s", r.stdout)
	}
	md := read(t, report)
	for _, want := range []string{"removes 3 records", "apply would be refused", "### Removals (3)", "**Deactivate** part `r-10k-0402`", "`aliases[0]`"} {
		if !strings.Contains(md, want) {
			t.Errorf("no %q in\n%s", want, md)
		}
	}
	expect(t, run(env, "apply", "--dir", dir, "--version", "2", "--max-removals", "1"), exitData, "too_many_removals", "removals: 3")
	expect(t, run(env, "apply", "--dir", dir, "--version", "2"), exitOK, "now at version 3")

	// Errors that only the server can see: a name taken by partbook data.
	s.create("/companies", obj{"name": "Elsewhere", "isSupplier": true})
	put(t, dir, "companies/elsewhere.yaml", "key: elsewhere\nname: elsewhere\nisSupplier: true\n")
	expect(t, run(env, "check", "--dir", dir), exitOK)
	r = run(env, "preview", "--dir", dir, "--markdown", report)
	expect(t, r, exitData, "errors 1", "companies/elsewhere.yaml: [elsewhere] name:", "(duplicate)")
	if md := read(t, report); !strings.Contains(md, "**1 errors.**") || !strings.Contains(md, "### Errors (1)") {
		t.Errorf("report:\n%s", md)
	}
	expect(t, run(env, "apply", "--dir", dir, "--version", "3"), exitData, "companies/elsewhere.yaml: [elsewhere] name:")

	// A source the server does not have, and a token that may not apply.
	put(t, dir, "partbook.yaml", "formatVersion: 1\nsource: unknown\n")
	expect(t, run(env, "version", "--dir", dir), exitFailed, "not_found", "EXTERNAL_SOURCES")
	env["PARTBOOK_TOKEN"] = "wrong"
	expect(t, run(env, "preview", "--dir", dir, "--markdown", report), exitFailed, "unauthenticated")
	if md := read(t, report); !strings.Contains(md, "The preview failed") {
		t.Errorf("report:\n%s", md)
	}
	// Also when it fails before a request: no old report is left behind.
	put(t, filepath.Dir(report), "report.md", "old")
	expect(t, run(nil, "preview", "--dir", dir, "--markdown", report), exitFailed, "no credentials")
	if md := read(t, report); !strings.Contains(md, "The preview failed") {
		t.Errorf("report:\n%s", md)
	}
}

func TestCheckFailureSendsNothing(t *testing.T) {
	s := newServer(t)
	dir := sample(t)
	report := filepath.Join(t.TempDir(), "report.md")
	put(t, dir, "parts/bad.yaml", "key: bad\nname: Bad\ncategory: nowhere\ncolour: red\n")
	put(t, dir, "companies/bad.yaml", "key: bad-co\nname: Bad\n")

	r := run(nil, "check", "--dir", dir)
	expect(t, r, exitData, "parts/bad.yaml: [bad] colour: line 4: unknown field", "companies/bad.yaml: [bad-co] isSupplier:")
	for _, args := range [][]string{{"preview", "--markdown", report}, {"apply", "--version", "1"}} {
		expect(t, run(s.env(), append(args, "--dir", dir)...), exitData, "nothing was sent")
	}
	if got := s.taken(); len(got) != 0 {
		t.Errorf("requests: %v", got)
	}
	if md := read(t, report); !strings.Contains(md, "parts/bad.yaml") || !strings.Contains(md, "Nothing was compared") {
		t.Errorf("report:\n%s", md)
	}
}

func TestClientCredentials(t *testing.T) {
	s := newServer(t)
	dir := sample(t)
	const secret = "s3cret/+ value"
	var issuer string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/realm/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(obj{"issuer": issuer, "token_endpoint": issuer + "/token"})
		case "/realm/token":
			id, got, ok := r.BasicAuth()
			if !ok || id != "sync" || got != "s3cret%2F%2B+value" || r.FormValue("grant_type") != "client_credentials" {
				w.WriteHeader(401)
				_ = json.NewEncoder(w).Encode(obj{"error": "invalid_client", "error_description": "bad secret " + secret + " " + got})
				return
			}
			_ = json.NewEncoder(w).Encode(obj{"access_token": "apply-token", "expires_in": 300})
		default:
			w.WriteHeader(404)
		}
	}))
	defer idp.Close()
	issuer = idp.URL + "/realm"
	env := map[string]string{"PARTBOOK_URL": s.url + "/", "OIDC_ISSUER": issuer, "OIDC_CLIENT_ID": "sync", "OIDC_CLIENT_SECRET": secret}

	if r := run(env, "version", "--dir", dir); r.code != 0 || r.stdout != "1\n" {
		t.Fatalf("%+v", r)
	}
	env["OIDC_CLIENT_ID"] = "other"
	r := run(env, "version", "--dir", dir)
	expect(t, r, exitFailed, "token request", "invalid_client", "[redacted]")
	if strings.Contains(r.stderr, "s3cret") {
		t.Errorf("the secret was printed: %s", r.stderr)
	}
	// The issuer must be exactly the configured one.
	env["OIDC_ISSUER"] = issuer + "/"
	expect(t, run(env, "version", "--dir", dir), exitFailed, "the issuer is")
}

func TestRedirectDoesNotCarryTheToken(t *testing.T) {
	var reached bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path+"?ticket=abc", http.StatusTemporaryRedirect)
	}))
	defer front.Close()
	dir := sample(t)
	for _, env := range []map[string]string{
		{"PARTBOOK_URL": front.URL, "PARTBOOK_TOKEN": "tok-en-value"},
		{"PARTBOOK_URL": front.URL, "OIDC_ISSUER": front.URL, "OIDC_CLIENT_ID": "i", "OIDC_CLIENT_SECRET": "sec-ret-value"},
	} {
		for _, args := range [][]string{{"version"}, {"apply", "--version", "1"}} {
			r := run(env, append(args, "--dir", dir)...)
			expect(t, r, exitFailed, "redirect to "+other.URL)
			if strings.Contains(r.stderr, "ticket") || strings.Contains(r.stderr, "value") {
				t.Errorf("printed: %s", r.stderr)
			}
		}
	}
	if reached {
		t.Error("the redirect was followed")
	}
}

func TestAnswersThatAreNotTheAPI(t *testing.T) {
	const token = "very-secret-token"
	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "AUTH", r.Header.Get("Authorization"))))
	}))
	defer srv.Close()
	dir := sample(t)
	env := map[string]string{"PARTBOOK_URL": srv.URL, "PARTBOOK_TOKEN": token}
	for _, tt := range []struct {
		status int
		body   string
		want   string
	}{
		{502, "<html>\nBad gateway AUTH\n</html>", "HTTP 502"},
		{200, "<html>Please sign in AUTH</html>", "HTTP 200"},
		{413, "too large AUTH", "HTTP 413"},
		{400, `{"error":{"code":"odd","message":"echo AUTH","details":{"x":"AUTH"}}}`, "odd: echo Bearer [redacted]"},
	} {
		status, body = tt.status, tt.body
		for _, args := range [][]string{{"version"}, {"preview"}, {"apply", "--version", "1"}} {
			r := run(env, append(args, "--dir", dir)...)
			expect(t, r, exitFailed, tt.want)
			if strings.Contains(r.stdout+r.stderr, token) {
				t.Fatalf("the token was printed: %s", r.stderr)
			}
		}
	}
	srv.Close()
	expect(t, run(env, "apply", "--version", "1", "--dir", dir), exitFailed, "may or may not have been applied")
}

func TestAPIErrorDetails(t *testing.T) {
	var out strings.Builder
	e := &apiError{Status: 409, Code: "blocked_by_dependency", Message: "in use", Details: map[string]json.RawMessage{
		"blockers": json.RawMessage(`[{"objectType":"part","count":7,"sample":[{"id":"1","label":"A\nB"}]}]`),
		"fields":   json.RawMessage(`[{"field":"name","code":"invalid","message":"bad"}]`),
		"new":      json.RawMessage(`3`),
	}}
	printAPIError(&out, e)
	want := "the server refused: blocked_by_dependency: in use (HTTP 409)\n  name: bad (invalid)\n" +
		"  blocked by 7 × part: A\\nB (1), …\n  new: 3\n"
	if out.String() != want {
		t.Errorf("got\n%q\nwant\n%q", out.String(), want)
	}
}
