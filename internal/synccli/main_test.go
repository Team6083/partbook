package synccli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/audit"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/roles"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }

type obj = map[string]any

// fakeVerifier accepts the name of a principal as its token.
type fakeVerifier map[string]*auth.Principal

func (f fakeVerifier) Verify(_ context.Context, tok string) (*auth.Principal, error) {
	p, ok := f[tok]
	if !ok {
		return nil, errors.New("invalid")
	}
	cp := *p
	return &cp, nil
}

type server struct {
	t   *testing.T
	url string

	mu       sync.Mutex
	requests []string // method and path
}

// newServer is the API on a fresh database with the source "sample". The
// tokens are "admin-token" and "apply-token".
func newServer(t *testing.T) *server {
	t.Helper()
	st := testutil.NewStore(t)
	if err := store.Migrate(context.Background(), st.DB); err != nil {
		t.Fatal(err)
	}
	list := func(s string) roles.List {
		l, err := roles.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	a := auth.New(fakeVerifier{
		"admin-token": {Sub: "a", Name: "Admin", Roles: roles.Held{Realm: []string{"admin"}}},
		"apply-token": {Sub: "s", Name: "Sync", Roles: roles.Held{Realm: []string{"apply"}}},
	}, auth.RoleConfig{Admin: list("admin"), Maintainer: list("maint"), SourcePreview: list("preview"), SourceApply: list("apply")})
	cs, ps, ss := catalog.New(st), parts.New(st), sourcing.New(st)
	h := api.NewHandler(a, api.Deps{
		Catalog: cs, Parts: ps, Sourcing: ss, Audit: audit.New(st), Imports: imports.New(st, cs, ps, ss, 1000),
		External: external.New(st), ExternalMaxRecords: 60000, ExternalSources: map[string]string{"sample": "", "other": ""},
	}, api.Options{Version: "1", Commit: "c", Logger: slog.New(slog.DiscardHandler)})
	s := &server{t: t}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	s.url = ts.URL
	return s
}

func (s *server) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

func (s *server) env() map[string]string {
	return map[string]string{"PARTBOOK_URL": s.url, "PARTBOOK_TOKEN": "apply-token"}
}

// call sends an admin's request and returns the body.
func (s *server) call(method, path string, body any, version int) obj {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.url+"/api/v1"+path, rd)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-token")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if version > 0 {
		req.Header.Set("If-Match", `"`+show(version)+`"`)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out obj
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 || len(raw) > 0 && json.Unmarshal(raw, &out) != nil {
		s.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	return out
}

// create posts an object and returns its id.
func (s *server) create(path string, body obj) string {
	s.t.Helper()
	return s.call("POST", path, body, 0)["id"].(string)
}

type result struct {
	code           int
	stdout, stderr string
}

func run(env map[string]string, args ...string) result {
	var out, errs bytes.Buffer
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	code := Main(context.Background(), args, lookup, &out, &errs, "test-build")
	return result{code, out.String(), errs.String()}
}

func expect(t *testing.T, r result, code int, contains ...string) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, code, r.stdout, r.stderr)
	}
	for _, s := range contains {
		if !strings.Contains(r.stdout+r.stderr, s) {
			t.Errorf("no %q in\nstdout: %s\nstderr: %s", s, r.stdout, r.stderr)
		}
	}
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// sample is a copy of the sample data directory.
func sample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/sync-repo")); err != nil {
		t.Fatal(err)
	}
	return dir
}

const samplePart = "parts/electronics/resistors/r-10k-0402.yaml"
