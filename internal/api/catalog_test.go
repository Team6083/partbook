package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/api"
	"github.com/team6083/partbook/internal/audit"
	"github.com/team6083/partbook/internal/auth"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/openapitest"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/roles"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

// env is a handler on a fresh, migrated database.
type env struct {
	t    *testing.T
	h    http.Handler
	st   *store.Store
	spec *openapitest.Spec
	ext  *external.Service
}

type obj = map[string]any

func newEnv(t *testing.T) *env { return newEnvLimit(t, 1000) }

// newEnvLimit is newEnv with IMPORT_MAX_ITEMS set to maxItems.
func newEnvLimit(t *testing.T, maxItems int) *env { return newEnvLimits(t, maxItems, 60000) }

// newEnvLimits also sets EXTERNAL_SOURCE_MAX_RECORDS. The external sources are
// "repo", which has a URL, and "other"; pat may preview and ann apply.
func newEnvLimits(t *testing.T, maxItems, maxRecords int) *env {
	t.Helper()
	st := testutil.NewStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	v := fakeVerifier{
		"alice": {Sub: "sub-alice", Name: "Alice", Roles: roles.Held{Realm: []string{"staff"}}},
		"bob":   {Sub: "sub-bob", Name: "Bob", Roles: roles.Held{Realm: []string{"staff", "maint"}}},
		"carol": {Sub: "sub-carol", Name: "Carol", Roles: roles.Held{Realm: []string{"admin"}}},
		"dave":  {Sub: "sub-dave", Name: "Dave", Roles: roles.Held{Realm: []string{"stranger"}}},
		"pat":   {Sub: "sub-pat", Name: "Pat", Roles: roles.Held{Realm: []string{"sync-preview"}}},
		"ann":   {Sub: "sub-ann", Name: "Ann", Roles: roles.Held{Realm: []string{"sync-apply"}}},
	}
	a := auth.New(v, auth.RoleConfig{Allowed: parse(t, "staff"), Maintainer: parse(t, "maint"), Admin: parse(t, "admin"),
		SourcePreview: parse(t, "sync-preview"), SourceApply: parse(t, "sync-apply")})
	cs, ps, ss := catalog.New(st), parts.New(st), sourcing.New(st)
	deps := api.Deps{Catalog: cs, Parts: ps, Sourcing: ss, Audit: audit.New(st), Imports: imports.New(st, cs, ps, ss, maxItems),
		External: external.New(st), ExternalMaxRecords: maxRecords,
		ExternalSources: map[string]string{"repo": "https://git.example.com/data/blob/main", "other": ""}}
	h := api.NewHandler(a, deps, api.Options{Version: "1", Commit: "c", Logger: slog.New(slog.DiscardHandler)})
	return &env{t: t, h: h, st: st, spec: openapitest.Load(t), ext: deps.External}
}

// call performs a request as token, checks the response against the OpenAPI
// spec and returns the status and decoded JSON body.
//
// Most tests state the version an object was read at the way the old API
// took it: `version` in a PATCH/PUT/action body, `?version=` on DELETE. call
// turns that into the standard protocol (an If-Match header carrying the
// strong ETag, no body field) so those tests exercise If-Match; the import
// endpoint keeps its own item versions. Use callH to control the headers.
func (e *env) call(method, path, token string, body any) (int, obj) {
	e.t.Helper()
	body, path, hdr := ifMatchFromVersion(method, path, body)
	return e.callH(method, path, token, body, hdr)
}

// ifMatchFromVersion moves a version given as test input into If-Match.
func ifMatchFromVersion(method, path string, body any) (any, string, map[string]string) {
	hdr := map[string]string{}
	if strings.HasPrefix(path, "/imports") {
		return body, path, hdr
	}
	if method == http.MethodDelete {
		if base, q, ok := strings.Cut(path, "?version="); ok {
			hdr["If-Match"] = `"` + q + `"`
			path = base
		}
		return body, path, hdr
	}
	m, ok := body.(obj)
	if !ok {
		return body, path, hdr
	}
	v, has := m["version"]
	if !has {
		return body, path, hdr
	}
	hdr["If-Match"] = fmt.Sprintf(`"%v"`, v)
	rest := obj{}
	for k, val := range m {
		if k != "version" {
			rest[k] = val
		}
	}
	if len(rest) == 0 && (strings.HasSuffix(path, "/activate") || strings.HasSuffix(path, "/deactivate")) {
		return nil, path, hdr
	}
	return rest, path, hdr
}

// callH is call with explicit extra request headers and no translation.
func (e *env) callH(method, path, token string, body any, hdr map[string]string) (int, obj) {
	e.t.Helper()
	code, out, _ := e.callFull(method, path, token, body, hdr)
	return code, out
}

// callFull is callH that also returns the response headers.
func (e *env) callFull(method, path, token string, body any, hdr map[string]string) (int, obj, http.Header) {
	e.t.Helper()
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.spec.AssertResponse(e.t, req, rec)
	var out obj
	if rec.Body.Len() == 0 { // 204 No Content
		return rec.Code, nil, rec.Header()
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("%s %s: body is not JSON: %v: %s", method, path, err, rec.Body)
	}
	return rec.Code, out, rec.Header()
}

// ok calls as maintainer and requires the status.
func (e *env) ok(want int, method, path string, body any) obj {
	e.t.Helper()
	code, out := e.call(method, path, "bob", body)
	if code != want {
		e.t.Fatalf("%s %s: status %d, want %d: %v", method, path, code, want, out)
	}
	return out
}

func (e *env) category(name string, parent any) obj {
	e.t.Helper()
	b := obj{"name": name}
	if parent != nil {
		b["parentId"] = parent
	}
	return e.ok(201, "POST", "/categories", b)
}

func (e *env) template(body obj) obj {
	e.t.Helper()
	return e.ok(201, "POST", "/parameter-templates", body)
}

// errCode asserts an error response and returns its code and details.
func errBody(t *testing.T, code int, want int, wantCode string, body obj) obj {
	t.Helper()
	if code != want {
		t.Fatalf("status %d, want %d: %v", code, want, body)
	}
	e := body["error"].(obj)
	if e["code"] != wantCode {
		t.Fatalf("error code %v, want %s: %v", e["code"], wantCode, body)
	}
	return e["details"].(obj)
}

func (e *env) expectErr(method, path string, body any, wantStatus int, wantCode string) obj {
	e.t.Helper()
	code, out := e.call(method, path, "bob", body)
	return errBody(e.t, code, wantStatus, wantCode, out)
}

func fieldCodes(details obj) map[string]string {
	out := map[string]string{}
	for _, f := range details["fields"].([]any) {
		fm := f.(obj)
		out[fm["field"].(string)] = fm["code"].(string)
	}
	return out
}

// audit returns the audit events matching filter, oldest first. Values inside
// changes are normalized to the JSON-like types (maps, slices).
func (e *env) audit(filter bson.D) []store.AuditEvent {
	e.t.Helper()
	cur, err := e.st.DB.Collection(store.AuditEvents).Find(context.Background(), filter,
		options.Find().SetSort(bson.D{{Key: "at", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		e.t.Fatal(err)
	}
	var evs []store.AuditEvent
	if err := cur.All(context.Background(), &evs); err != nil {
		e.t.Fatal(err)
	}
	for _, ev := range evs {
		for i, c := range ev.Changes {
			ev.Changes[i] = store.Change{Field: c.Field, From: store.JSONValue(c.From), To: store.JSONValue(c.To)}
		}
	}
	return evs
}

// byField indexes audit changes by their field path.
func byField(changes []store.Change) map[string]store.Change {
	out := make(map[string]store.Change, len(changes))
	for _, c := range changes {
		out[c.Field] = c
	}
	return out
}

// blockerCounts returns the count per objectType of details.blockers.
func blockerCounts(t *testing.T, details obj) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, b := range details["blockers"].([]any) {
		m := b.(obj)
		out[m["objectType"].(string)] = int(m["count"].(float64))
	}
	return out
}

func (e *env) count(coll string) int64 {
	e.t.Helper()
	n, err := e.st.DB.Collection(coll).CountDocuments(context.Background(), bson.D{})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

var rfc3339ms = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

func TestCategoryCreateGetList(t *testing.T) {
	e := newEnv(t)
	root := e.category("Hardware", nil)
	child := e.ok(201, "POST", "/categories", obj{"name": "screws", "description": "all screws", "parentId": root["id"]})

	if child["version"] != float64(1) || child["parentId"] != root["id"] || child["description"] != "all screws" {
		t.Errorf("child: %v", child)
	}
	if !reflect.DeepEqual(child["ancestorIds"], []any{root["id"]}) || !reflect.DeepEqual(root["ancestorIds"], []any{}) {
		t.Errorf("ancestorIds: %v / %v", child["ancestorIds"], root["ancestorIds"])
	}
	if root["parentId"] != nil {
		t.Errorf("root parentId = %v", root["parentId"])
	}
	for _, k := range []string{"createdAt", "updatedAt"} {
		if !rfc3339ms.MatchString(child[k].(string)) {
			t.Errorf("%s = %v is not RFC 3339 UTC with ms", k, child[k])
		}
	}
	if !reflect.DeepEqual(child["createdBy"], obj{"id": "sub-bob", "name": "Bob"}) || !reflect.DeepEqual(child["updatedBy"], child["createdBy"]) {
		t.Errorf("createdBy = %v", child["createdBy"])
	}

	got := e.ok(200, "GET", "/categories/"+child["id"].(string), nil)
	if !reflect.DeepEqual(got, child) {
		t.Errorf("GET differs from POST:\n%v\n%v", got, child)
	}

	e.category("alpha", nil)
	e.category("Beta", nil)
	list := e.ok(200, "GET", "/categories", nil)["items"].([]any)
	var names []string
	for _, it := range list {
		names = append(names, it.(obj)["name"].(string))
	}
	// Sorted by name, case-insensitively.
	if !reflect.DeepEqual(names, []string{"alpha", "Beta", "Hardware", "screws"}) {
		t.Errorf("list order %v", names)
	}
	// Regular users read.
	if code, _ := e.call("GET", "/categories", "alice", nil); code != 200 {
		t.Errorf("user list: %d", code)
	}
	if code, _ := e.call("GET", "/categories/"+child["id"].(string), "alice", nil); code != 200 {
		t.Errorf("user get: %d", code)
	}
}

func TestEmptyListsAreArrays(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/categories", "/parameter-templates"} {
		out := e.ok(200, "GET", p, nil)
		if items, ok := out["items"].([]any); !ok || len(items) != 0 {
			t.Errorf("%s: items = %v", p, out["items"])
		}
	}
}

func TestCategoryValidation(t *testing.T) {
	e := newEnv(t)
	long := string(bytes.Repeat([]byte("x"), 101))
	tests := []struct {
		name   string
		body   any
		status int
		code   string
		fields map[string]string
	}{
		{"missing name", obj{}, 400, "invalid_request", map[string]string{"name": "required"}},
		{"empty name", obj{"name": ""}, 400, "invalid_request", map[string]string{"name": "required"}},
		{"leading space", obj{"name": " a"}, 400, "invalid_request", map[string]string{"name": "surrounding_whitespace"}},
		{"trailing space", obj{"name": "a "}, 400, "invalid_request", map[string]string{"name": "surrounding_whitespace"}},
		{"too long", obj{"name": long}, 400, "invalid_request", map[string]string{"name": "too_long"}},
		{"long description", obj{"name": "a", "description": string(bytes.Repeat([]byte("x"), 2001))}, 400, "invalid_request", map[string]string{"description": "too_long"}},
		{"all errors at once", obj{"name": "", "description": string(bytes.Repeat([]byte("x"), 2001)), "parentId": "zz"}, 400, "invalid_request",
			map[string]string{"name": "required", "description": "too_long", "parentId": "invalid"}},
		{"parent does not exist", obj{"name": "a", "parentId": bson.NewObjectID().Hex()}, 400, "invalid_request", map[string]string{"parentId": "not_found"}},
		{"unknown field", obj{"name": "a", "color": "red"}, 400, "invalid_request", nil},
		{"wrong type", obj{"name": 5}, 400, "invalid_request", nil},
		{"not json", "{", 400, "invalid_request", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := e.expectErr("POST", "/categories", tt.body, tt.status, tt.code)
			if tt.fields != nil && !reflect.DeepEqual(fieldCodes(d), tt.fields) {
				t.Errorf("fields %v, want %v", fieldCodes(d), tt.fields)
			}
		})
	}
	if n := e.count(store.Categories); n != 0 {
		t.Errorf("%d categories stored after failed requests", n)
	}
	// Names with inner spaces and non-ASCII are fine; 100 runes is the limit.
	e.category("M3 螺絲", nil)
	e.category(string(bytes.Repeat([]byte("電"), 100)), nil)
}

func TestCategoryPatchVersionRules(t *testing.T) {
	e := newEnv(t)
	c := e.category("a", nil)
	id := "/categories/" + c["id"].(string)

	e.expectErr("PATCH", id, obj{"name": "b"}, 428, "if_match_required")
	// Version 0 can never be current.
	e.expectErr("PATCH", id, obj{"name": "b", "version": 0}, 412, "version_conflict")

	upd := e.ok(200, "PATCH", id, obj{"version": 1, "name": "b"})
	if upd["version"] != float64(2) || upd["name"] != "b" || upd["updatedAt"].(string) < c["updatedAt"].(string) {
		t.Errorf("updated: %v", upd)
	}
	d := e.expectErr("PATCH", id, obj{"version": 1, "name": "c"}, 412, "version_conflict")
	if d["version"] != float64(2) {
		t.Errorf("conflict details: %v", d)
	}
	if got := e.ok(200, "GET", id, nil); got["name"] != "b" {
		t.Errorf("conflicting patch was applied: %v", got)
	}

	// No-op patch: nothing written.
	same := e.ok(200, "PATCH", id, obj{"version": 2, "name": "b"})
	if same["version"] != float64(2) {
		t.Errorf("no-op patch bumped the version: %v", same)
	}
	if n := len(e.audit(bson.D{{Key: "objectId", Value: c["id"]}})); n != 2 {
		t.Errorf("%d audit events, want 2 (create, one update)", n)
	}

	// Unknown and malformed ids are 404 not_found.
	e.expectErr("PATCH", "/categories/"+bson.NewObjectID().Hex(), obj{"version": 1}, 404, "not_found")
	e.expectErr("PATCH", "/categories/not-an-id", obj{"version": 1}, 404, "not_found")
	e.expectErr("GET", "/categories/not-an-id", nil, 404, "not_found")
	e.expectErr("GET", "/categories/"+bson.NewObjectID().Hex(), nil, 404, "not_found")

	// Field patch semantics: description present, name absent.
	p := e.ok(200, "PATCH", id, obj{"version": 2, "description": "hello"})
	if p["name"] != "b" || p["description"] != "hello" {
		t.Errorf("partial patch: %v", p)
	}
	p = e.ok(200, "PATCH", id, obj{"version": 3, "description": nil})
	if p["description"] != "" {
		t.Errorf("description null: %v", p)
	}
	e.expectErr("PATCH", id, obj{"version": 4, "name": nil}, 400, "invalid_request")
	e.expectErr("PATCH", id, obj{"version": 4, "name": " x"}, 400, "invalid_request")
}

func TestCategoryDuplicateSibling(t *testing.T) {
	e := newEnv(t)
	a := e.category("Fasteners", nil)
	b := e.category("Electronics", nil)
	e.category("Screws", a["id"])

	d := e.expectErr("POST", "/categories", obj{"name": "SCREWS", "parentId": a["id"]}, 409, "duplicate")
	if fieldCodes(d)["name"] != "duplicate" {
		t.Errorf("details %v", d)
	}
	e.category("Screws", b["id"]) // same name under another parent is fine
	e.expectErr("POST", "/categories", obj{"name": "fasteners"}, 409, "duplicate")

	// Rename and move into a conflict.
	other := e.category("Other", a["id"])
	e.expectErr("PATCH", "/categories/"+other["id"].(string), obj{"version": 1, "name": "screws"}, 409, "duplicate")
	moved := e.category("Screws", nil)
	e.expectErr("PATCH", "/categories/"+moved["id"].(string), obj{"version": 1, "parentId": a["id"]}, 409, "duplicate")
	if got := e.ok(200, "GET", "/categories/"+moved["id"].(string), nil); got["version"] != float64(1) || got["parentId"] != nil {
		t.Errorf("failed move changed the category: %v", got)
	}
	// A failed write leaves no audit event.
	if n := len(e.audit(bson.D{{Key: "objectId", Value: moved["id"]}})); n != 1 {
		t.Errorf("%d audit events for the unmoved category, want 1", n)
	}
}

func ancestors(o obj) []any { return o["ancestorIds"].([]any) }

func TestCategoryMove(t *testing.T) {
	e := newEnv(t)
	a := e.category("a", nil)
	b := e.category("b", a["id"])
	c := e.category("c", b["id"])
	d := e.category("d", c["id"])
	x := e.category("x", nil)
	get := func(o obj) obj { return e.ok(200, "GET", "/categories/"+o["id"].(string), nil) }
	path := func(o obj) string { return "/categories/" + o["id"].(string) }

	// Under itself or a descendant: 409 invalid_parent, nothing changes.
	e.expectErr("PATCH", path(a), obj{"version": 1, "parentId": a["id"]}, 409, "invalid_parent")
	e.expectErr("PATCH", path(a), obj{"version": 1, "parentId": d["id"]}, 409, "invalid_parent")
	e.expectErr("PATCH", path(b), obj{"version": 1, "parentId": c["id"]}, 409, "invalid_parent")
	if got := get(a); got["version"] != float64(1) {
		t.Errorf("rejected move bumped version: %v", got)
	}
	e.expectErr("PATCH", path(b), obj{"version": 1, "parentId": bson.NewObjectID().Hex()}, 400, "invalid_request")

	// Move b (with c, d below) under x.
	moved := e.ok(200, "PATCH", path(b), obj{"version": 1, "parentId": x["id"]})
	if moved["version"] != float64(2) || !reflect.DeepEqual(ancestors(moved), []any{x["id"]}) {
		t.Errorf("moved: %v", moved)
	}
	if got := get(c); !reflect.DeepEqual(ancestors(got), []any{x["id"], b["id"]}) || got["version"] != float64(1) {
		t.Errorf("c after move: %v", got)
	}
	if got := get(d); !reflect.DeepEqual(ancestors(got), []any{x["id"], b["id"], c["id"]}) || got["version"] != float64(1) {
		t.Errorf("d after move: %v", got)
	}
	// Only the moved category has a new audit event; descendants stay silent.
	if n := len(e.audit(bson.D{{Key: "objectId", Value: c["id"]}})); n != 1 {
		t.Errorf("descendant has %d audit events, want 1", n)
	}
	evs := e.audit(bson.D{{Key: "objectId", Value: b["id"]}, {Key: "action", Value: "update"}})
	if len(evs) != 1 {
		t.Fatalf("%d update events for b", len(evs))
	}
	changes := byField(evs[0].Changes)
	for field := range changes {
		if field != "parentId" && !strings.HasPrefix(field, "ancestorIds[") {
			t.Errorf("unexpected change of move: %s", field)
		}
	}
	if _, ok := changes["parentId"]; !ok || len(changes) < 2 {
		t.Errorf("changes of move: %v", changes)
	}

	// Move to the root with parentId: null.
	root := e.ok(200, "PATCH", path(b), obj{"version": 2, "parentId": nil})
	if root["parentId"] != nil || len(ancestors(root)) != 0 {
		t.Errorf("root move: %v", root)
	}
	if got := get(d); !reflect.DeepEqual(ancestors(got), []any{b["id"], c["id"]}) {
		t.Errorf("d after move to root: %v", got)
	}
	// Moving a subtree under a deeper node of another tree.
	e.ok(200, "PATCH", path(x), obj{"version": 1, "parentId": d["id"]})
	if got := get(x); !reflect.DeepEqual(ancestors(got), []any{b["id"], c["id"], d["id"]}) {
		t.Errorf("x under d: %v", got)
	}
}

func TestWritesNeedMaintainer(t *testing.T) {
	e := newEnv(t)
	c := e.category("a", nil)
	tpl := e.template(obj{"name": "t", "type": "text"})
	cid, tid := c["id"].(string), tpl["id"].(string)
	writes := []struct{ method, path string }{
		{"POST", "/categories"}, {"PATCH", "/categories/" + cid}, {"PUT", "/categories/" + cid + "/parameters"},
		{"POST", "/parameter-templates"}, {"PATCH", "/parameter-templates/" + tid},
	}
	for _, w := range writes {
		code, out := e.call(w.method, w.path, "alice", obj{"version": 1, "name": "z", "type": "text", "parameters": []any{}})
		errBody(t, code, 403, "forbidden", out)
	}
	for _, p := range []string{"/categories", "/categories/" + cid, "/categories/" + cid + "/parameters",
		"/parameter-templates", "/parameter-templates/" + tid} {
		if code, out := e.call("GET", p, "alice", nil); code != 200 {
			t.Errorf("GET %s as user: %d %v", p, code, out)
		}
	}
	if code, out := e.call("GET", "/categories", "", nil); code != 401 {
		t.Errorf("no token: %d %v", code, out)
	}
	if n := e.count(store.Categories); n != 1 {
		t.Errorf("%d categories, want only the maintainer's", n)
	}
}

func TestTemplateCreateValidationAndRead(t *testing.T) {
	e := newEnv(t)
	n := e.template(obj{"name": "Length", "type": "number", "unit": "inch", "description": "overall"})
	if n["unit"] != "in" || n["type"] != "number" || !reflect.DeepEqual(n["choices"], []any{}) || n["version"] != float64(1) {
		t.Errorf("number template: %v", n)
	}
	c := e.template(obj{"name": "Color", "type": "choice", "choices": []string{"red", "Green"}})
	if c["unit"] != nil || !reflect.DeepEqual(c["choices"], []any{"red", "Green"}) {
		t.Errorf("choice template: %v", c)
	}
	e.template(obj{"name": "Notes", "type": "text"})
	e.template(obj{"name": "armed", "type": "boolean"})

	list := e.ok(200, "GET", "/parameter-templates", nil)["items"].([]any)
	var names []string
	for _, it := range list {
		names = append(names, it.(obj)["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"armed", "Color", "Length", "Notes"}) {
		t.Errorf("list order %v", names)
	}
	got := e.ok(200, "GET", "/parameter-templates/"+n["id"].(string), nil)
	if !reflect.DeepEqual(got["usage"], obj{"categoryCount": float64(0), "partCount": float64(0)}) {
		t.Errorf("usage %v", got["usage"])
	}
	e.expectErr("GET", "/parameter-templates/"+bson.NewObjectID().Hex(), nil, 404, "not_found")
	e.expectErr("GET", "/parameter-templates/zz", nil, 404, "not_found")

	tests := []struct {
		name   string
		body   obj
		status int
		code   string
		fields map[string]string
	}{
		{"missing type", obj{"name": "n1"}, 400, "invalid_request", map[string]string{"type": "invalid"}},
		{"bad type", obj{"name": "n1", "type": "color"}, 400, "invalid_request", map[string]string{"type": "invalid"}},
		{"unit on text", obj{"name": "n1", "type": "text", "unit": "mm"}, 400, "invalid_request", map[string]string{"unit": "invalid"}},
		{"unit on choice", obj{"name": "n1", "type": "choice", "unit": "mm", "choices": []string{"a"}}, 400, "invalid_request", map[string]string{"unit": "invalid"}},
		{"unknown unit", obj{"name": "n1", "type": "number", "unit": "parsec"}, 400, "unknown_unit", nil},
		{"empty unit", obj{"name": "n1", "type": "number", "unit": ""}, 400, "invalid_request", map[string]string{"unit": "invalid"}},
		{"choices on number", obj{"name": "n1", "type": "number", "choices": []string{"a"}}, 400, "invalid_request", map[string]string{"choices": "invalid"}},
		{"choice without choices", obj{"name": "n1", "type": "choice"}, 400, "invalid_request", map[string]string{"choices": "required"}},
		{"duplicate choices", obj{"name": "n1", "type": "choice", "choices": []string{"a", "a"}}, 400, "invalid_request", map[string]string{"choices[1]": "duplicate"}},
		{"choice whitespace", obj{"name": "n1", "type": "choice", "choices": []string{"a "}}, 400, "invalid_request", map[string]string{"choices[0]": "surrounding_whitespace"}},
		{"name whitespace and bad type", obj{"name": " n1", "type": "x"}, 400, "invalid_request", map[string]string{"name": "surrounding_whitespace", "type": "invalid"}},
		{"duplicate name ci", obj{"name": "LENGTH", "type": "text"}, 409, "duplicate", map[string]string{"name": "duplicate"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := e.expectErr("POST", "/parameter-templates", tt.body, tt.status, tt.code)
			if tt.fields != nil && !reflect.DeepEqual(fieldCodes(d), tt.fields) {
				t.Errorf("fields %v, want %v", fieldCodes(d), tt.fields)
			}
		})
	}
	if n := e.count(store.ParameterTemplates); n != 4 {
		t.Errorf("%d templates, want 4", n)
	}
}

func (e *env) insertPart(tmpl obj, value string, unit any) {
	e.t.Helper()
	tid, _ := bson.ObjectIDFromHex(tmpl["id"].(string))
	p := bson.M{"templateId": tid, "value": value, "unit": unit}
	_, err := e.st.DB.Collection(store.Parts).InsertOne(context.Background(), bson.M{
		"_id": bson.NewObjectID(), "name": "raw", "parameters": []bson.M{p},
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestTemplatePatchRules(t *testing.T) {
	e := newEnv(t)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	color := e.template(obj{"name": "Color", "type": "choice", "choices": []string{"a", "b"}})
	e.insertPart(length, "5", "mm")
	e.insertPart(length, "1/2", "in")
	e.insertPart(color, "b", nil)
	lp, cp := "/parameter-templates/"+length["id"].(string), "/parameter-templates/"+color["id"].(string)

	// Name and description never need the part scan.
	r := e.ok(200, "PATCH", lp, obj{"version": 1, "name": "Overall length", "description": "d"})
	if r["name"] != "Overall length" || r["version"] != float64(2) {
		t.Errorf("rename: %v", r)
	}
	// Same category unit change is always fine (mm -> in), alias normalized.
	r = e.ok(200, "PATCH", lp, obj{"version": 2, "unit": "inch"})
	if r["unit"] != "in" || r["version"] != float64(3) {
		t.Errorf("unit change within category: %v", r)
	}
	// Different category / type / dropping the unit: two parts hold values.
	for name, body := range map[string]obj{
		"unit category": {"version": 3, "unit": "g"},
		"unit removed":  {"version": 3, "unit": nil},
		"type text":     {"version": 3, "type": "text", "unit": nil},
		"type boolean":  {"version": 3, "type": "boolean", "unit": nil},
	} {
		d := e.expectErr("PATCH", lp, body, 409, "blocked_by_dependency")
		if blockerCounts(t, d)["part"] != 2 {
			t.Errorf("%s: details %v", name, d)
		}
	}
	// Unit type mismatch caught by validation, not blocked_by_dependency.
	d := e.expectErr("PATCH", lp, obj{"version": 3, "type": "text"}, 400, "invalid_request")
	if fieldCodes(d)["unit"] != "invalid" {
		t.Errorf("type text without clearing unit: %v", d)
	}
	e.expectErr("PATCH", lp, obj{"version": 3, "unit": "parsec"}, 400, "unknown_unit")
	if got := e.ok(200, "GET", lp, nil); got["version"] != float64(3) || got["unit"] != "in" {
		t.Errorf("refused patches changed the template: %v", got)
	}

	// Choices: removing a used one is refused, adding is fine.
	d = e.expectErr("PATCH", cp, obj{"version": 1, "choices": []string{"a", "c"}}, 409, "blocked_by_dependency")
	if blockerCounts(t, d)["part"] != 1 {
		t.Errorf("choices: %v", d)
	}
	e.expectErr("PATCH", cp, obj{"version": 1, "type": "boolean", "choices": nil}, 409, "blocked_by_dependency")
	r = e.ok(200, "PATCH", cp, obj{"version": 1, "choices": []string{"a", "b", "c"}})
	if !reflect.DeepEqual(r["choices"], []any{"a", "b", "c"}) {
		t.Errorf("choices added: %v", r)
	}
	// Choices that no part uses can be changed freely.
	e.ok(200, "PATCH", cp, obj{"version": 2, "choices": []string{"b"}})
	e.expectErr("PATCH", cp, obj{"version": 3, "choices": []string{}}, 400, "invalid_request")
	// Usage counts parts.
	if got := e.ok(200, "GET", cp, nil); !reflect.DeepEqual(got["usage"], obj{"categoryCount": float64(0), "partCount": float64(1)}) {
		t.Errorf("usage %v", got["usage"])
	}

	// A template nobody uses can change type freely.
	free := e.template(obj{"name": "Free", "type": "number", "unit": "mm"})
	r = e.ok(200, "PATCH", "/parameter-templates/"+free["id"].(string), obj{"version": 1, "type": "text", "unit": nil})
	if r["type"] != "text" || r["unit"] != nil {
		t.Errorf("free type change: %v", r)
	}

	// Version rules and duplicates.
	e.expectErr("PATCH", lp, obj{"name": "x"}, 428, "if_match_required")
	d = e.expectErr("PATCH", lp, obj{"version": 1, "name": "x"}, 412, "version_conflict")
	if d["version"] != float64(3) {
		t.Errorf("conflict %v", d)
	}
	e.expectErr("PATCH", lp, obj{"version": 3, "name": "COLOR"}, 409, "duplicate")
	e.expectErr("PATCH", "/parameter-templates/"+bson.NewObjectID().Hex(), obj{"version": 1}, 404, "not_found")
}

func TestTemplateUnitlessValuesBlockAddingUnit(t *testing.T) {
	e := newEnv(t)
	n := e.template(obj{"name": "Count", "type": "number"})
	e.insertPart(n, "3", nil)
	d := e.expectErr("PATCH", "/parameter-templates/"+n["id"].(string), obj{"version": 1, "unit": "mm"}, 409, "blocked_by_dependency")
	if blockerCounts(t, d)["part"] != 1 {
		t.Errorf("details %v", d)
	}
}
