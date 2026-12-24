package imports

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/store"
)

func raws(t *testing.T, items ...string) []json.RawMessage {
	t.Helper()
	out := make([]json.RawMessage, len(items))
	for i, s := range items {
		out[i] = json.RawMessage(s)
	}
	return out
}

func TestParseItemShapes(t *testing.T) {
	tests := []struct {
		name, raw string
		update    bool
		fields    []string // fields of the errors
	}{
		{"create", `{"ref":"a","name":"x"}`, false, nil},
		{"update", `{"id":"abc","version":2,"name":"x"}`, true, nil},
		{"update without version", `{"id":"abc","name":"x"}`, true, []string{"version"}},
		{"update with version 0", `{"id":"abc","version":0}`, true, []string{"version"}},
		{"update with ref", `{"id":"abc","version":1,"ref":"r"}`, true, []string{"ref"}},
		{"empty id", `{"id":"","version":1}`, true, []string{"id"}},
		{"null id", `{"id":null,"version":1}`, true, []string{"id"}},
		{"empty ref", `{"ref":"","name":"x"}`, false, []string{"ref"}},
		{"unknown field", `{"name":"x","status":"inactive"}`, false, []string{"status"}},
		{"version on create", `{"name":"x","version":1}`, false, []string{"version"}},
		{"wrong type", `{"name":5}`, false, []string{"name"}},
		{"not an object", `"x"`, false, []string{""}},
		{"null", `null`, false, []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			it, _ := parseItem(KindCompanies, 3, json.RawMessage(tt.raw))
			if it.isUpdate != tt.update && it.payload != nil {
				t.Errorf("isUpdate = %v", it.isUpdate)
			}
			var got []string
			for _, e := range it.errs {
				got = append(got, e.Field)
				want := apierr.CodeInvalidRequest
				if tt.name == "update without version" {
					want = apierr.CodeIfMatchRequired
				}
				if e.Code != want {
					t.Errorf("code %s, want %s", e.Code, want)
				}
			}
			if !reflect.DeepEqual(got, tt.fields) {
				t.Errorf("error fields %v, want %v", got, tt.fields)
			}
			if it.failed != (len(tt.fields) > 0) {
				t.Errorf("failed = %v", it.failed)
			}
		})
	}
}

func TestNewRunnerRefs(t *testing.T) {
	r := newRunner(&Service{}, store.Actor{}, Request{
		ParameterTemplates: raws(t, `{"ref":"x","name":"a","type":"text"}`),
		Companies:          raws(t, `{"ref":"x","name":"c","isSupplier":true}`, `{"ref":"y","name":"d","bogus":1}`),
	})
	if it := r.items[KindTemplates][0]; it.failed || it.ref != "x" {
		t.Errorf("first holder of a ref: %+v", it)
	}
	if it := r.items[KindCompanies][0]; !it.failed || it.ref != "" || it.errs[0].Field != "ref" {
		t.Errorf("repeated ref: %+v", it)
	}
	// A ref of an item that failed to decode is still registered, so that
	// dependents say "has errors" and not "unknown".
	if it := r.refs["y"]; it == nil || !it.failed {
		t.Errorf("failed item's ref: %+v", it)
	}
	if _, msg := r.lookup("y", KindCompanies); msg == "" {
		t.Error("lookup of a failed item succeeded")
	}
	if _, msg := r.lookup("x", KindCompanies); msg == "" {
		t.Error("wrong kind accepted")
	}
}

func TestCategoryOrder(t *testing.T) {
	req := Request{Categories: raws(t,
		`{"ref":"leaf","name":"leaf","parentRef":"mid"}`,
		`{"ref":"mid","name":"mid","parentRef":"root"}`,
		`{"ref":"root","name":"root"}`,
		`{"ref":"a","name":"a","parentRef":"b"}`,
		`{"ref":"b","name":"b","parentRef":"a"}`,
		`{"ref":"below","name":"below","parentRef":"a"}`,
		`{"ref":"self","name":"self","parentRef":"self"}`,
		`{"name":"unknown parent","parentRef":"ghost"}`,
	)}
	r := newRunner(&Service{}, store.Actor{}, req)
	var got []string
	cycle := map[string]bool{}
	for _, it := range r.categoryOrder() {
		got = append(got, it.ref)
		cycle[it.ref] = it.cycle
	}
	// Parents before children; the original order otherwise.
	pos := map[string]int{}
	for i, ref := range got {
		pos[ref] = i
	}
	if len(got) != 8 {
		t.Fatalf("order %v", got)
	}
	if pos["root"] >= pos["mid"] || pos["mid"] >= pos["leaf"] || pos["a"] >= pos["below"] {
		t.Errorf("order %v", got)
	}
	for ref, want := range map[string]bool{"a": true, "b": true, "self": true, "below": false, "leaf": false, "root": false} {
		if cycle[ref] != want {
			t.Errorf("cycle[%s] = %v", ref, cycle[ref])
		}
	}
}

func TestHandleClassifiesErrors(t *testing.T) {
	r := &runner{}
	newIt := func() *item { return newItem(KindCompanies, 4) }

	it := newIt()
	if err := r.handle(it, nil); err != nil || it.failed {
		t.Fatal("nil error")
	}
	// A business error (checked before any write) is the item's problem.
	it = newIt()
	if err := r.handle(it, apierr.InvalidVariant("no")); err != nil || !it.failed || it.errs[0].Code != apierr.CodeInvalidVariant {
		t.Fatalf("business error: %v %+v", err, it.errs)
	}
	it = newIt()
	if err := r.handle(it, apierr.VersionConflict(3)); err != nil || it.errs[0].Details["version"] != 3 {
		t.Fatalf("version conflict: %v %+v", err, it.errs)
	}
	// A duplicate key reported by a service means a write failed and the
	// transaction is dead: the whole import stops with 409 duplicate.
	it = newIt()
	err := r.handle(it, apierr.Duplicate("same name"))
	var ae *apierr.Error
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Code != apierr.CodeDuplicate || ae.Details["index"] != 4 {
		t.Fatalf("duplicate: %v", err)
	}
	if it.failed {
		t.Error("a fatal error must not be recorded as an item error")
	}
	// Anything else (a driver error, which may be transient) is returned
	// unchanged so that the driver can retry the transaction.
	boom := errors.New("boom")
	if err := r.handle(newIt(), boom); err != boom {
		t.Fatalf("unknown error: %v", err)
	}
	if err := r.handle(newIt(), apierr.Internal(boom)); err == nil {
		t.Fatal("500 swallowed")
	}
}

func TestToItemErrors(t *testing.T) {
	e := apierr.InvalidRequest("bad",
		apierr.FieldError{Field: "categoryId", Code: "not_found", Message: "no such category"},
		apierr.FieldError{Field: "name", Code: "required", Message: "must not be empty"})
	got := toItemErrors(e, func(f string) string {
		if f == "categoryId" {
			return "categoryRef"
		}
		return f
	})
	want := []ItemError{
		{Code: "invalid_request", Message: "no such category", Field: "categoryRef", Details: map[string]any{"fieldCode": "not_found"}},
		{Code: "invalid_request", Message: "must not be empty", Field: "name", Details: map[string]any{"fieldCode": "required"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	blockers := []apierr.Blocker{{ObjectType: "part", Count: 2, Sample: []apierr.BlockerSample{}}}
	got = toItemErrors(apierr.BlockedByDependency("used", blockers), nil)
	if len(got) != 1 || got[0].Code != "blocked_by_dependency" || !reflect.DeepEqual(got[0].Details["blockers"], blockers) {
		t.Errorf("got %+v", got)
	}
}

func TestRequestCount(t *testing.T) {
	r := Request{Categories: raws(t, `{}`, `{}`), Parts: raws(t, `{}`), SupplierParts: raws(t, `{}`)}
	if r.Count() != 4 {
		t.Errorf("count %d", r.Count())
	}
}
