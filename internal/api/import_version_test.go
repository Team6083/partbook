package api_test

import (
	"testing"
)

// A stale version of an update item is 412 whatever else is wrong with the
// item, and a preview reports it as version_conflict.
func TestImportStaleVersionBeatsOtherErrors(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	part := e.newPart("P", cat, nil)
	e.ok(200, "PATCH", path("/parts", part), obj{"version": 1, "description": "v2"}) // part is at version 2
	co := e.company("Acme", true, true)
	e.ok(200, "PATCH", path("/companies", co), obj{"version": 1, "description": "v2"})
	cat2 := e.category("Other", nil)
	e.ok(200, "PATCH", path("/categories", cat2), obj{"version": 1, "description": "v2"})
	before := e.counts()

	cases := []struct {
		name string
		body obj
		kind string
		want []string // errors of item 0 in a preview
	}{
		{"part with bad name", obj{"parts": []any{obj{"id": part["id"], "version": 1, "name": "bad "}}},
			"parts", []string{"version_conflict:"}},
		{"part with unknown templateRef", obj{"parts": []any{obj{"id": part["id"], "version": 1,
			"parameters": []any{obj{"templateRef": "ghost", "value": "1"}}}}},
			"parts", []string{"version_conflict:"}},
		{"company with unknown field", obj{"companies": []any{obj{"id": co["id"], "version": 1, "status": "inactive"}}},
			"companies", []string{"invalid_request:status", "version_conflict:"}},
		{"category with unknown parentRef", obj{"categories": []any{obj{"id": cat2["id"], "version": 1, "parentRef": "ghost"}}},
			"categories", []string{"version_conflict:"}},
	}
	for _, tc := range cases {
		prev := e.impOK("true", tc.body)
		it := wantErrs(t, prev, tc.kind, 0, tc.want...)
		if it["id"] == nil || it["id"] == "" {
			t.Errorf("%s: report item lost its id: %v", tc.name, it)
		}
		rep := e.impFailWith(412, "version_conflict", tc.body)
		it = wantErrs(t, rep, tc.kind, 0, tc.want...)
		if it["id"] == nil || it["id"] == "" {
			t.Errorf("%s: failed report item lost its id: %v", tc.name, it)
		}
	}
	e.requireUnchanged(before)

	// Current version in the details, and precedence still holds: a missing
	// version elsewhere does not turn the 412 into a 428.
	rep := e.impFailWith(412, "version_conflict", obj{"companies": []any{
		obj{"id": co["id"], "version": 1, "status": "x"},
		obj{"id": co["id"], "description": "no version"},
	}})
	wantErrs(t, rep, "companies", 0, "invalid_request:status", "version_conflict:")
	wantErrs(t, rep, "companies", 1, "if_match_required:version")
	for _, x := range reportItem(t, rep, "companies", 0)["errors"].([]any) {
		if m := x.(obj); m["code"] == "version_conflict" && m["details"].(obj)["version"] != float64(2) {
			t.Errorf("details: %v", m)
		}
	}
}

// An item that refers to a failed item is still checked for its version first.
func TestImportDependentOfFailedItemStillChecksVersion(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Child", nil)
	e.ok(200, "PATCH", path("/categories", cat), obj{"version": 1, "description": "v2"})
	body := obj{"categories": []any{
		obj{"ref": "bad", "name": "Bad", "nope": true}, // fails strict decoding
		obj{"id": cat["id"], "version": 1, "parentRef": "bad"},
	}}
	prev := e.impOK("true", body)
	wantErrs(t, prev, "categories", 0, "invalid_request:nope")
	wantErrs(t, prev, "categories", 1, "version_conflict:")
	e.impFailWith(412, "version_conflict", body)

	// With the right version the item reports its own problem.
	body["categories"].([]any)[1] = obj{"id": cat["id"], "version": 2, "parentRef": "bad"}
	rep := e.impFailWith(400, "invalid_request", body)
	wantErrs(t, rep, "categories", 1, "invalid_request:parentRef")
}

// An update item that fails to decode follows the same precedence as any
// other: no version is 428, an unusable one is 400, and the id is kept.
func TestImportUndecodableUpdateItemVersionRules(t *testing.T) {
	e := newEnv(t)
	co := e.company("Acme", true, true)
	before := e.counts()

	rep := e.impFailWith(428, "if_match_required", obj{"companies": []any{obj{"id": co["id"], "status": "inactive"}}})
	it := wantErrs(t, rep, "companies", 0, "invalid_request:status", "if_match_required:version")
	if it["id"] != co["id"] {
		t.Errorf("item lost its id: %v", it)
	}
	rep = e.impFailWith(428, "if_match_required", obj{"companies": []any{obj{"id": co["id"], "version": nil, "status": "inactive"}}})
	wantErrs(t, rep, "companies", 0, "invalid_request:status", "if_match_required:version")

	rep = e.impFailWith(400, "invalid_request", obj{"companies": []any{obj{"id": co["id"], "version": "x", "status": "inactive"}}})
	it = wantErrs(t, rep, "companies", 0, "invalid_request:status", "invalid_request:version")
	if it["id"] != co["id"] {
		t.Errorf("item lost its id: %v", it)
	}
	e.impFailWith(400, "invalid_request", obj{"companies": []any{obj{"id": co["id"], "version": 0, "status": "inactive"}}})
	e.requireUnchanged(before)
}
