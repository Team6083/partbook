// Package openapitest validates real HTTP responses against api/openapi.yaml.
// It is a test helper: handler tests call AssertResponse on every response
// they produce, so any drift between implementation and spec fails the test.
package openapitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
)

// Spec is the loaded OpenAPI document with a validator.
type Spec struct {
	model     *v3.Document
	validator validator.Validator
}

var (
	once    sync.Once
	loaded  *Spec
	loadErr error
)

// Load reads and validates api/openapi.yaml (found by walking up from the
// test's working directory to the module root). The result is cached.
func Load(t testing.TB) *Spec {
	t.Helper()
	once.Do(func() { loaded, loadErr = load() })
	if loadErr != nil {
		t.Fatalf("openapi: %v", loadErr)
	}
	return loaded
}

func load() (*Spec, error) {
	root, err := moduleRoot()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	doc, err := libopenapi.NewDocument(raw)
	if err != nil {
		return nil, fmt.Errorf("parse openapi.yaml: %w", err)
	}
	v, errs := validator.NewValidator(doc)
	if len(errs) > 0 {
		return nil, fmt.Errorf("build validator: %v", errs)
	}
	if ok, verrs := v.ValidateDocument(); !ok {
		var msgs []string
		for _, e := range verrs {
			msgs = append(msgs, e.Message+": "+e.Reason)
		}
		return nil, fmt.Errorf("openapi.yaml is not a valid OpenAPI document:\n  %s", strings.Join(msgs, "\n  "))
	}
	model, merrs := doc.BuildV3Model()
	if model == nil {
		return nil, fmt.Errorf("build model: %v", merrs)
	}
	return &Spec{model: &model.Model, validator: v}, nil
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above the working directory")
		}
		dir = parent
	}
}

// Operations returns every "METHOD /path" in the spec (paths relative to the
// server URL, i.e. without /api/v1), sorted.
func (s *Spec) Operations() []string {
	var ops []string
	for path, item := range s.model.Paths.PathItems.FromOldest() {
		for method := range item.GetOperations().FromOldest() {
			ops = append(ops, strings.ToUpper(method)+" "+path)
		}
	}
	sort.Strings(ops)
	return ops
}

// AssertResponse fails the test when the response recorded in rec is not
// described by the spec for req: unknown path or method, undeclared status,
// wrong content type, body not matching the schema, or missing required
// headers. req must carry the full URL path including /api/v1.
func (s *Spec) AssertResponse(t testing.TB, req *http.Request, rec *httptest.ResponseRecorder) {
	t.Helper()
	ok, errs := s.validator.ValidateHttpResponse(req, rec.Result())
	if ok {
		return
	}
	var b strings.Builder
	for _, e := range errs {
		fmt.Fprintf(&b, "\n  - %s: %s", e.Message, e.Reason)
		for _, se := range e.SchemaValidationErrors {
			fmt.Fprintf(&b, "\n      %s", se.Reason)
		}
	}
	t.Fatalf("%s %s -> %d does not match api/openapi.yaml:%s\nbody: %s",
		req.Method, req.URL.Path, rec.Code, b.String(), rec.Body.String())
}
