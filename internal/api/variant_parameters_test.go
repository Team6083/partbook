package api_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/store"
)

// vpFixture is a category "child" below "root". root binds a (required), child
// binds b (optional); c is bound nowhere.
type vpFixture struct{ root, child, a, b, c obj }

func (e *env) vpFixture() vpFixture {
	e.t.Helper()
	var f vpFixture
	f.root = e.category("root", nil)
	f.child = e.category("child", f.root["id"])
	f.a = e.template(obj{"name": "a", "type": "text"})
	f.b = e.template(obj{"name": "b", "type": "text"})
	f.c = e.template(obj{"name": "c", "type": "text"})
	e.bind(f.root, binding(f.a, true))
	e.bind(f.child, binding(f.b, false))
	return f
}

// bind replaces the bindings of a category.
func (e *env) bind(cat obj, rows ...obj) {
	e.t.Helper()
	cur := e.ok(200, "GET", path("/categories", cat), nil)
	e.ok(200, "PUT", path("/categories", cat)+"/parameters", obj{"version": cur["version"], "parameters": append([]obj{}, rows...)})
}

func (e *env) tmplPart(name string, cat obj, list ...obj) obj {
	e.t.Helper()
	ids := []any{}
	for _, t := range list {
		ids = append(ids, t["id"])
	}
	return e.newPart(name, cat, obj{"isTemplate": true, "variantParameters": ids})
}

func (e *env) variantOf(name string, tmpl obj, values ...obj) obj {
	e.t.Helper()
	params := []any{}
	for _, t := range values {
		params = append(params, obj{"templateId": t["id"], "value": "v"})
	}
	return e.newPart(name, obj{"id": tmpl["categoryId"]}, obj{"variantOfId": tmpl["id"], "parameters": params})
}

func (e *env) part(p obj) obj { e.t.Helper(); return e.ok(200, "GET", partPath(p), nil) }

// fieldErr expects 400 invalid_request with exactly the given field.
func (e *env) fieldErr(method, p string, body any, field string) {
	e.t.Helper()
	got := fieldCodes(e.expectErr(method, p, body, 400, "invalid_request"))
	if _, ok := got[field]; !ok || len(got) != 1 {
		e.t.Fatalf("%s %s: fields %v, want %s", method, p, got, field)
	}
}

// blockedBy expects 409 blocked_by_dependency with exactly these parts.
func (e *env) blockedBy(method, p string, body any, parts ...obj) {
	e.t.Helper()
	d := e.expectErr(method, p, body, 409, "blocked_by_dependency")
	var got, want []any
	for _, b := range d["blockers"].([]any) {
		for _, s := range b.(obj)["sample"].([]any) {
			got = append(got, s.(obj)["id"])
		}
	}
	for _, q := range parts {
		want = append(want, q["id"])
	}
	if !reflect.DeepEqual(got, want) {
		e.t.Fatalf("blockers %v, want %v", got, want)
	}
}

func ids(list ...obj) []any {
	out := []any{}
	for _, o := range list {
		out = append(out, o["id"])
	}
	return out
}

func TestVariantParametersField(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	plain := e.newPart("plain", f.child, nil)
	if !reflect.DeepEqual(plain["variantParameters"], []any{}) {
		t.Errorf("default: %v", plain["variantParameters"])
	}
	// The order is kept, inherited bindings count.
	tmpl := e.tmplPart("t", f.child, f.b, f.a)
	if !reflect.DeepEqual(tmpl["variantParameters"], ids(f.b, f.a)) {
		t.Errorf("created: %v", tmpl["variantParameters"])
	}
	tmpl = patchOK(t, e, tmpl, obj{"variantParameters": ids(f.a, f.b)})
	evs := e.audit(bson.D{{Key: "objectId", Value: idOf(tmpl)}, {Key: "action", Value: "update"}})
	if len(evs) != 1 || len(evs[0].Changes) != 2 || evs[0].Changes[0].Field != "variantParameters[0]" {
		t.Errorf("audit %+v", evs)
	}
	e.fieldErr("PATCH", partPath(tmpl), obj{"version": ver(tmpl), "variantParameters": nil}, "variantParameters")

	// Documents from before the field have none, and can still be written.
	oid, _ := bson.ObjectIDFromHex(idOf(plain))
	if _, err := e.st.DB.Collection(store.Parts).UpdateByID(context.Background(), oid,
		bson.D{{Key: "$unset", Value: bson.D{{Key: "variantParameters", Value: ""}}}}); err != nil {
		t.Fatal(err)
	}
	if got := e.part(plain); !reflect.DeepEqual(got["variantParameters"], []any{}) {
		t.Errorf("old document: %v", got["variantParameters"])
	}
	before := len(e.audit(bson.D{}))
	patchOK(t, e, plain, obj{"variantParameters": []any{}})
	if after := len(e.audit(bson.D{})); after != before {
		t.Errorf("an empty list on an old document is no change")
	}
}

func TestVariantParametersOnTemplatePartsOnly(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": f.child["id"], "variantParameters": ids(f.a)}, "variantParameters")
	plain := e.newPart("plain", f.child, nil)
	e.fieldErr("PATCH", partPath(plain), obj{"version": 1, "variantParameters": ids(f.a)}, "variantParameters")
	tmpl := e.tmplPart("t", f.child, f.a)
	e.fieldErr("PATCH", partPath(tmpl), obj{"version": 1, "isTemplate": false}, "variantParameters")
	patchOK(t, e, tmpl, obj{"isTemplate": false, "variantParameters": []any{}})
}

func TestVariantParametersEntries(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	create := func(list []any, field string) {
		t.Helper()
		e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": f.child["id"], "isTemplate": true, "variantParameters": list}, field)
	}
	create([]any{"nope"}, "variantParameters[0]")
	create([]any{f.a["id"], f.a["id"]}, "variantParameters[1]")
	create([]any{f.a["id"], bson.NewObjectID().Hex()}, "variantParameters[1]")
	create([]any{f.c["id"]}, "variantParameters[0]")
	long := make([]any, parts.MaxVariantParameters+1)
	for i := range long {
		long[i] = bson.NewObjectID().Hex()
	}
	create(long, "variantParameters")
	tmpl := e.tmplPart("t", f.child, f.b)
	e.fieldErr("PATCH", partPath(tmpl), obj{"version": 1, "variantParameters": ids(f.b, f.c)}, "variantParameters[1]")
	// root does not have b.
	e.fieldErr("PATCH", partPath(tmpl), obj{"version": 1, "categoryId": f.root["id"]}, "variantParameters[0]")
}

func TestTemplatePartHasNoListedValue(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": f.child["id"], "isTemplate": true, "variantParameters": ids(f.a),
		"parameters": []any{obj{"templateId": f.a["id"], "value": "v"}}}, "parameters[0].templateId")
	tmpl := e.tmplPart("t", f.child, f.a)
	e.fieldErr("PUT", paramPath(tmpl, f.a), obj{"version": 1, "value": "v"}, "templateId")
	tmpl = e.ok(200, "PUT", paramPath(tmpl, f.b), obj{"version": 1, "value": "v"})
	e.fieldErr("PATCH", partPath(tmpl), obj{"version": ver(tmpl), "variantParameters": ids(f.a, f.b)}, "variantParameters[1]")
	if got := e.part(tmpl); ver(got) != ver(tmpl) || len(got["parameters"].([]any)) != 1 {
		t.Errorf("a refused PATCH wrote: %v", got)
	}
	tmpl = e.ok(200, "DELETE", paramPath(tmpl, f.b)+"?version="+fmt.Sprint(ver(tmpl)), nil)
	patchOK(t, e, tmpl, obj{"variantParameters": ids(f.a, f.b)})
}

func TestVariantValuesOnlyWhenListed(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	tmpl := e.tmplPart("t", f.child, f.a)
	other := e.tmplPart("u", f.child, f.b)
	e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": f.child["id"], "variantOfId": tmpl["id"],
		"parameters": []any{obj{"templateId": f.b["id"], "value": "v"}}}, "parameters[0].templateId")
	v := e.variantOf("v", tmpl)
	e.fieldErr("PUT", paramPath(v, f.b), obj{"version": 1, "value": "v"}, "templateId")
	v = e.ok(200, "PUT", paramPath(v, f.a), obj{"version": 1, "value": "v"})
	// Another template part that does not list it.
	e.fieldErr("PATCH", partPath(v), obj{"version": ver(v), "variantOfId": other["id"]}, "variantOfId")
	plain := e.newPart("plain", f.child, obj{"parameters": []any{obj{"templateId": f.b["id"], "value": "v"}}})
	e.fieldErr("PATCH", partPath(plain), obj{"version": 1, "variantOfId": tmpl["id"]}, "variantOfId")
	patchOK(t, e, plain, obj{"variantOfId": other["id"]})

	// Data from before the list: still read, renamed and cleared as before.
	old := e.variantOf("old", tmpl)
	e.oldValue(old, f.b, "o", nil)
	old = patchOK(t, e, old, obj{"name": "renamed"})
	if eff := old["effectiveParameters"].([]any); len(eff) != 1 || eff[0].(obj)["source"] != "own" || eff[0].(obj)["value"] != "o" {
		t.Errorf("old value: %v", eff)
	}
	if same := e.ok(200, "PUT", paramPath(old, f.b), obj{"version": ver(old), "value": "o"}); ver(same) != ver(old) {
		t.Errorf("the same value wrote")
	}
	e.fieldErr("PUT", paramPath(old, f.b), obj{"version": ver(old), "value": "new"}, "templateId")
	e.ok(200, "DELETE", paramPath(old, f.b)+"?version="+fmt.Sprint(ver(old)), nil)
}

func TestRemoveListedParameterWithVariantValues(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	tmpl := e.tmplPart("t", f.child, f.a, f.b)
	v := e.variantOf("v", tmpl, f.a)
	e.setStatus(v, "inactive")
	e.blockedBy("PATCH", partPath(tmpl), obj{"version": 1, "variantParameters": ids(f.b)}, v)
	// An entry without values goes.
	tmpl = patchOK(t, e, tmpl, obj{"variantParameters": ids(f.a)})
	v = e.part(v)
	e.ok(200, "DELETE", paramPath(v, f.a)+"?version="+fmt.Sprint(ver(v)), nil)
	patchOK(t, e, tmpl, obj{"variantParameters": []any{}})
}

func TestListedParameterStaysBound(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	tmpl := e.tmplPart("t", f.child, f.a)
	unbind := func(cat obj, rows ...obj) (string, obj) {
		cur := e.ok(200, "GET", path("/categories", cat), nil)
		return path("/categories", cat) + "/parameters", obj{"version": cur["version"], "parameters": append([]obj{}, rows...)}
	}
	p, body := unbind(f.root) // an ancestor's binding
	e.blockedBy("PUT", p, body, tmpl)
	// Still bound one level down: the ancestor may drop it, then that level may not.
	e.bind(f.child, binding(f.b, false), binding(f.a, false))
	e.bind(f.root)
	p, body = unbind(f.child, binding(f.b, false))
	e.blockedBy("PUT", p, body, tmpl)
	e.bind(f.root, binding(f.a, true))
	e.bind(f.child, binding(f.b, false))

	move := func(cat obj, parent any) (string, obj) {
		cur := e.ok(200, "GET", path("/categories", cat), nil)
		return path("/categories", cat), obj{"version": cur["version"], "parentId": parent}
	}
	p, body = move(f.child, nil) // the listing part is in the moved category
	e.blockedBy("PATCH", p, body, tmpl)
	// The moved category is above it.
	leaf := e.category("leaf", f.child["id"])
	deep := e.tmplPart("deep", leaf, f.a)
	p, body = move(f.child, nil)
	e.blockedBy("PATCH", p, body, tmpl, deep)
	// A new parent that binds it is fine.
	other := e.category("other", nil)
	e.bind(other, binding(f.a, false))
	p, body = move(f.child, other["id"])
	e.ok(200, "PATCH", p, body)
}

func TestVariantParametersMissing(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	req := e.template(obj{"name": "req", "type": "text"})
	e.bind(f.root, binding(f.a, true), binding(req, true))
	tmpl := e.tmplPart("t", f.child, f.b, f.a)
	missing := func(p obj) []any {
		out := []any{}
		for _, m := range e.part(p)["missingParameters"].([]any) {
			out = append(out, m.(obj)["templateId"])
		}
		return out
	}
	if got := missing(tmpl); !reflect.DeepEqual(got, ids(req)) {
		t.Errorf("template part: %v", got)
	}
	tmpl = e.ok(200, "PUT", paramPath(tmpl, req), obj{"version": 1, "value": "v"})
	v := e.variantOf("v", tmpl, f.a) // b is optional but listed
	if got := missing(v); !reflect.DeepEqual(got, ids(f.b)) {
		t.Errorf("variant: %v", got)
	}
	full := e.variantOf("w", tmpl, f.a, f.b)
	if got := missing(full); len(got) != 0 || len(missing(tmpl)) != 0 {
		t.Errorf("full: %v", got)
	}
	for query, want := range map[string][]string{
		"?missingParameters=true":                         {"v"},
		"?missingParameters=false":                        {"t", "w"},
		"?missingParameters=true&sort=param." + idOf(f.a): {"v"},
		"?missingParameters=true&groupVariants=true":      {"t"},
	} {
		if got := itemNames(e.list(query)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
	grouped := e.list("?missingParameters=true&groupVariants=true")["items"].([]any)
	if n := grouped[0].(obj)["variantCounts"].(obj)["matching"]; n != float64(1) {
		t.Errorf("matching %v", n)
	}
}

func TestImportVariantParameters(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	batch := func(list any) obj {
		return obj{
			"parameterTemplates": []any{obj{"ref": "n", "name": "new", "type": "text"}},
			"categories": []any{obj{"ref": "k", "name": "k", "parameters": []any{
				obj{"templateRef": "n", "required": true}, obj{"templateId": f.a["id"], "required": false}}}},
			"parts": []any{
				obj{"ref": "v", "name": "v", "categoryRef": "k", "variantOfRef": "t",
					"parameters": []any{obj{"templateRef": "n", "value": "x"}}},
				obj{"ref": "t", "name": "t", "categoryRef": "k", "isTemplate": true, "variantParameters": list},
			},
		}
	}
	rep := e.impFail(batch([]any{obj{"templateRef": "n"}, obj{"templateId": f.c["id"]}}))
	wantErrs(t, rep, "parts", 1, "invalid_request:variantParameters[1].templateId")
	rep = e.impFail(batch([]any{obj{"templateRef": "n", "value": "x"}}))
	wantErrs(t, rep, "parts", 1, "invalid_request:variantParameters[0].value")
	e.impOK("false", batch([]any{obj{"templateRef": "n"}}))
	tmpl := e.list("?q=t&isTemplate=true")["items"].([]any)[0].(obj)
	if len(tmpl["variantParameters"].([]any)) != 1 {
		t.Fatalf("imported %v", tmpl["variantParameters"])
	}

	update := func(extra obj) obj {
		cur := e.part(tmpl)
		item := obj{"id": cur["id"], "version": cur["version"]}
		for k, v := range extra {
			item[k] = v
		}
		return obj{"parts": []any{item}}
	}
	e.impOK("false", update(obj{"description": "left out"}))
	if got := e.part(tmpl); len(got["variantParameters"].([]any)) != 1 {
		t.Errorf("left out changed the list: %v", got)
	}
	wantErrs(t, e.impFail(update(obj{"variantParameters": nil})), "parts", 0, "invalid_request:variantParameters")
	wantErrs(t, e.impFail(update(obj{"variantParameters": []any{obj{"nope": 1}}})), "parts", 0, "invalid_request:variantParameters[0].nope")
	wantErrs(t, e.impFail(update(obj{"variantParameters": []any{}})), "parts", 0, "blocked_by_dependency:")
	variant := e.list("?variantOf=" + idOf(tmpl))["items"].([]any)[0].(obj)
	e.ok(200, "DELETE", paramPath(variant, obj{"id": tmpl["variantParameters"].([]any)[0]})+"?version="+fmt.Sprint(variant["version"]), nil)
	e.impOK("false", update(obj{"variantParameters": []any{obj{"templateId": f.a["id"]}}}))
	if got := e.part(tmpl); !reflect.DeepEqual(got["variantParameters"], ids(f.a)) {
		t.Errorf("replaced: %v", got["variantParameters"])
	}
}

// The state field is part of the API contract.
func TestExternalVariantParameters(t *testing.T) {
	e := newEnv(t)
	state := fullState()
	part := state["parts"].([]any)[0].(obj)
	part["isTemplate"], part["variantParameters"], part["parameters"] = true, []any{"tmpl"}, []any{}
	delete(part, "manufacturerParts")
	delete(part, "supplierParts")
	e.applyOK(`"1"`, state)
	items := e.list("?isTemplate=true")["items"].([]any)
	if len(items) != 1 || len(items[0].(obj)["variantParameters"].([]any)) != 1 {
		t.Errorf("applied: %v", items)
	}
}

// oldValue writes a value the way data from before variantParameters has it: a
// variant overriding what its template part does not list.
func (e *env) oldValue(p, tmpl obj, value string, unit any) {
	e.t.Helper()
	oid, _ := bson.ObjectIDFromHex(idOf(p))
	tid, _ := bson.ObjectIDFromHex(idOf(tmpl))
	if _, err := e.st.DB.Collection(store.Parts).UpdateByID(context.Background(), oid, bson.D{{Key: "$push", Value: bson.D{
		{Key: "parameters", Value: bson.D{{Key: "templateId", Value: tid}, {Key: "value", Value: value}, {Key: "unit", Value: unit}}},
	}}}); err != nil {
		e.t.Fatal(err)
	}
}
