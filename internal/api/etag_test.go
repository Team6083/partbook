package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// etagOf returns the ETag header of a response and fails when it is absent.
func etagOf(t *testing.T, h http.Header, what string) string {
	t.Helper()
	v := h.Get("ETag")
	if v == "" {
		t.Fatalf("%s: no ETag header", what)
	}
	return v
}

// versioned is one versioned resource with the requests to read and modify it.
type versioned struct {
	name   string
	create func(e *env) obj
	prefix string
	patch  obj    // a body that changes the object
	action string // "x" when the object has deactivate and activate
}

func versionedResources() []versioned {
	return []versioned{
		{name: "category", prefix: "/categories", patch: obj{"name": "renamed"},
			create: func(e *env) obj { return e.category("c", nil) }},
		{name: "template", prefix: "/parameter-templates", patch: obj{"name": "renamed"},
			create: func(e *env) obj { return e.template(obj{"name": "t", "type": "text"}) }},
		{name: "part", prefix: "/parts", patch: obj{"name": "renamed"}, action: "x",
			create: func(e *env) obj { return e.newPart("p", e.category("c", nil), nil) }},
		{name: "company", prefix: "/companies", patch: obj{"name": "renamed"},
			create: func(e *env) obj { return e.company("co", true, true) }},
		{name: "manufacturer part", prefix: "/manufacturer-parts", patch: obj{"mpn": "renamed"}, action: "x",
			create: func(e *env) obj {
				part := e.newPart("p", e.category("c", nil), nil)
				return e.mpart(part, e.company("co", true, true), "mpn-1", nil)
			}},
		{name: "supplier part", prefix: "/supplier-parts", patch: obj{"sku": "renamed"}, action: "x",
			create: func(e *env) obj {
				part := e.newPart("p", e.category("c", nil), nil)
				return e.spart(part, e.company("co", true, true), obj{"sku": "sku-1"})
			}},
	}
}

// Every versioned resource: GET of one object, and every write that returns
// it, carry a strong ETag equal to the version in quotes; a body `version`
// is ignored on input.
func TestETagOnGetAndWrites(t *testing.T) {
	for _, r := range versionedResources() {
		t.Run(r.name, func(t *testing.T) {
			e := newEnv(t)
			o := e.create0(r)
			p := path(r.prefix, o)

			code, got, h := e.callFull("GET", p, "alice", nil, nil)
			if code != 200 || etagOf(t, h, "GET") != `"1"` || got["version"] != float64(1) {
				t.Fatalf("GET: %d %v %v", code, h, got)
			}

			// PATCH: the ETag of the response is the new version; a `version`
			// in the body is read-only and ignored.
			body := obj{"version": 99}
			for k, v := range r.patch {
				body[k] = v
			}
			code, got, h = e.callFull("PATCH", p, "bob", body, map[string]string{"If-Match": `"1"`})
			if code != 200 || etagOf(t, h, "PATCH") != `"2"` || got["version"] != float64(2) {
				t.Fatalf("PATCH: %d %v %v", code, h, got)
			}
			// The old ETag is stale now.
			d := e.expectErrH("PATCH", p, r.patch, map[string]string{"If-Match": `"1"`}, 412, "version_conflict")
			if d["version"] != float64(2) {
				t.Errorf("details: %v", d)
			}
			// A GET after the write shows the same ETag.
			_, _, h = e.callFull("GET", p, "alice", nil, nil)
			if etagOf(t, h, "GET after PATCH") != `"2"` {
				t.Errorf("GET ETag %v", h)
			}
			// Lists carry the read-only version per item, no ETag.
			_, _, h = e.callFull("GET", r.prefix, "alice", nil, nil)
			if h.Get("ETag") != "" {
				t.Errorf("list has an ETag: %v", h)
			}
		})
	}
}

// create0 creates the resource.
func (e *env) create0(r versioned) obj { e.t.Helper(); return r.create(e) }

func (e *env) expectErrH(method, path string, body any, hdr map[string]string, wantStatus int, wantCode string) obj {
	e.t.Helper()
	code, out := e.callH(method, path, "bob", body, hdr)
	return errBody(e.t, code, wantStatus, wantCode, out)
}

// POST create answers 201 with the ETag of the new object.
func TestETagOnCreate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	co := e.company("co", true, true)
	for _, c := range []struct {
		path string
		body obj
	}{
		{"/categories", obj{"name": "x"}},
		{"/parameter-templates", obj{"name": "t", "type": "text"}},
		{"/parts", obj{"name": "x", "categoryId": cat["id"]}},
		{"/companies", obj{"name": "x", "isSupplier": true}},
		{"/parts/" + part["id"].(string) + "/manufacturer-parts", obj{"companyId": co["id"], "mpn": "m"}},
		{"/parts/" + part["id"].(string) + "/supplier-parts", obj{"companyId": co["id"], "sku": "s"}},
	} {
		code, _, h := e.callFull("POST", c.path, "bob", c.body, nil)
		if code != 201 || etagOf(t, h, c.path) != `"1"` {
			t.Errorf("POST %s: %d %v", c.path, code, h)
		}
	}
}

// 428 without If-Match, 400 when it is malformed, 412 when it does not match
// (also weak tags and several tags); `*` is 428 with an explanatory message.
func TestIfMatchRules(t *testing.T) {
	for _, r := range versionedResources() {
		t.Run(r.name, func(t *testing.T) {
			e := newEnv(t)
			o := e.create0(r)
			p := path(r.prefix, o)
			type req struct {
				method, path string
				body         any
				token        string
			}
			reqs := []req{{"PATCH", p, r.patch, "bob"}, {"DELETE", p, nil, "carol"}}
			if r.action != "" {
				reqs = append(reqs, req{"POST", p + "/deactivate", nil, "bob"}, req{"POST", p + "/activate", nil, "bob"})
			}
			for _, q := range reqs {
				do := func(hdr map[string]string, status int, code string) obj {
					t.Helper()
					got, out := e.callH(q.method, q.path, q.token, q.body, hdr)
					return errBody(t, got, status, code, out)
				}
				do(nil, 428, "if_match_required")
				do(map[string]string{"If-Match": ""}, 428, "if_match_required")
				do(map[string]string{"If-Match": "*"}, 428, "if_match_required")
				if _, out := e.callH(q.method, q.path, q.token, q.body, map[string]string{"If-Match": "*"}); !strings.Contains(out["error"].(obj)["message"].(string), "specific ETag") {
					t.Errorf("%s %s: message %v", q.method, q.path, out)
				}
				d := do(map[string]string{"If-Match": "1"}, 400, "invalid_request")
				if fieldCodes(d)["If-Match"] != "invalid" {
					t.Errorf("%s %s unquoted: %v", q.method, q.path, d)
				}
				do(map[string]string{"If-Match": `"1`}, 400, "invalid_request")
				d = do(map[string]string{"If-Match": `"1", "2"`}, 400, "invalid_request")
				if fieldCodes(d)["If-Match"] != "invalid" {
					t.Errorf("%s %s list: %v", q.method, q.path, d)
				}
				for _, stale := range []string{`"7"`, `W/"1"`, `"abc"`, `"0"`} {
					d = do(map[string]string{"If-Match": stale}, 412, "version_conflict")
					if d["version"] != float64(1) {
						t.Errorf("%s %s If-Match %s: details %v", q.method, q.path, stale, d)
					}
				}
			}
			// None of the failures changed anything.
			if got := e.ok(200, "GET", p, nil); got["version"] != float64(1) {
				t.Errorf("object changed: %v", got)
			}
			// W/ and * do not make a request succeed, a strong match does.
			if code, _ := e.callH("PATCH", p, "bob", r.patch, map[string]string{"If-Match": `W/"1"`}); code != 412 {
				t.Errorf("weak tag: %d", code)
			}
			if code, _, h := e.callFull("PATCH", p, "bob", r.patch, map[string]string{"If-Match": `"1"`}); code != 200 || h.Get("ETag") != `"2"` {
				t.Errorf("strong tag: %d %v", code, h)
			}
		})
	}
}

// Deactivate and activate need If-Match like a modification, take no body and
// answer with the new ETag.
func TestActionsETag(t *testing.T) {
	for _, r := range versionedResources() {
		if r.action == "" {
			continue
		}
		t.Run(r.name, func(t *testing.T) {
			e := newEnv(t)
			o := e.create0(r)
			p := path(r.prefix, o)
			code, got, h := e.callFull("POST", p+"/deactivate", "bob", nil, map[string]string{"If-Match": `"1"`})
			if code != 200 || etagOf(t, h, "deactivate") != `"2"` || got["status"] != "inactive" || got["version"] != float64(2) {
				t.Fatalf("deactivate: %d %v %v", code, h, got)
			}
			// A version in the body is ignored; the header decides.
			code, got, h = e.callFull("POST", p+"/activate", "bob", obj{"version": 1}, map[string]string{"If-Match": `"2"`})
			if code != 200 || etagOf(t, h, "activate") != `"3"` || got["status"] != "active" {
				t.Fatalf("activate: %d %v %v", code, h, got)
			}
			// Repeating is a transition error, not a conflict, when the ETag is current.
			e.expectErrH("POST", p+"/activate", nil, map[string]string{"If-Match": `"3"`}, 409, "invalid_transition")
		})
	}
}

// Part parameter values use the part's ETag, and the responses carry the new one.
func TestPartParameterUsesPartETag(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.template(obj{"name": "Color", "type": "text"})
	part := e.newPart("p", cat, nil)
	pp := paramPath(part, tmpl)

	e.expectErrH("PUT", pp, obj{"value": "red"}, nil, 428, "if_match_required")
	d := e.expectErrH("PUT", pp, obj{"value": "red"}, map[string]string{"If-Match": `"5"`}, 412, "version_conflict")
	if d["version"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	code, got, h := e.callFull("PUT", pp, "bob", obj{"value": "red"}, map[string]string{"If-Match": `"1"`})
	if code != 200 || etagOf(t, h, "PUT") != `"2"` || got["version"] != float64(2) {
		t.Fatalf("PUT: %d %v %v", code, h, got)
	}
	// The part's own ETag is what a PATCH needs now.
	_, _, h = e.callFull("GET", partPath(part), "alice", nil, nil)
	if etagOf(t, h, "GET part") != `"2"` {
		t.Errorf("GET ETag %v", h)
	}
	e.expectErrH("DELETE", pp, nil, nil, 428, "if_match_required")
	e.expectErrH("DELETE", pp, nil, map[string]string{"If-Match": `"1"`}, 412, "version_conflict")
	code, got, h = e.callFull("DELETE", pp, "bob", nil, map[string]string{"If-Match": `"2"`})
	if code != 200 || etagOf(t, h, "DELETE parameter") != `"3"` || got["version"] != float64(3) {
		t.Fatalf("DELETE parameter: %d %v %v", code, h, got)
	}
}

// GET /categories/{id}/parameters is tied to the category's version: it
// returns the category's ETag, and PUT takes and returns it.
func TestCategoryBindingsUseCategoryETag(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.template(obj{"name": "T", "type": "text"})
	bp := path("/categories", cat) + "/parameters"

	code, got, h := e.callFull("GET", bp, "alice", nil, nil)
	if code != 200 || etagOf(t, h, "GET bindings") != `"1"` || got["version"] != float64(1) {
		t.Fatalf("GET: %d %v %v", code, h, got)
	}
	body := obj{"parameters": []obj{binding(tmpl, true)}}
	e.expectErrH("PUT", bp, body, nil, 428, "if_match_required")
	d := e.expectErrH("PUT", bp, body, map[string]string{"If-Match": `"3"`}, 412, "version_conflict")
	if d["version"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	code, got, h = e.callFull("PUT", bp, "bob", body, map[string]string{"If-Match": `"1"`})
	if code != 200 || etagOf(t, h, "PUT bindings") != `"2"` || got["version"] != float64(2) {
		t.Fatalf("PUT: %d %v %v", code, h, got)
	}
	// The category itself has the same ETag, so the binding change makes a
	// PATCH based on the old category read fail.
	_, _, h = e.callFull("GET", path("/categories", cat), "alice", nil, nil)
	if etagOf(t, h, "GET category") != `"2"` {
		t.Errorf("category ETag %v", h)
	}
	e.expectErrH("PATCH", path("/categories", cat), obj{"name": "x"}, map[string]string{"If-Match": `"1"`}, 412, "version_conflict")
	// Replacing with identical bindings changes nothing: same ETag.
	code, _, h = e.callFull("PUT", bp, "bob", body, map[string]string{"If-Match": `"2"`})
	if code != 200 || h.Get("ETag") != `"2"` {
		t.Errorf("identical PUT: %d %v", code, h)
	}
}
