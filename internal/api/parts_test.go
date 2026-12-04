package api_test

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// newPart creates a part in category cat with the given extra fields.
func (e *env) newPart(name string, cat obj, extra obj) obj {
	e.t.Helper()
	b := obj{"name": name, "categoryId": cat["id"]}
	for k, v := range extra {
		b[k] = v
	}
	return e.ok(201, "POST", "/parts", b)
}

func partPath(p obj) string { return "/parts/" + p["id"].(string) }

func paramPath(p, tmpl obj) string { return partPath(p) + "/parameters/" + tmpl["id"].(string) }

func ver(p obj) int { return int(p["version"].(float64)) }

// ids lists the names of the items of a page response, in order.
func itemNames(page obj) []string {
	out := []string{}
	for _, it := range page["items"].([]any) {
		out = append(out, it.(obj)["name"].(string))
	}
	return out
}

func (e *env) list(query string) obj { e.t.Helper(); return e.ok(200, "GET", "/parts"+query, nil) }

func (e *env) setStatus(p obj, status string) {
	e.t.Helper()
	oid, _ := bson.ObjectIDFromHex(p["id"].(string))
	_, err := e.st.DB.Collection(store.Parts).UpdateOne(context.Background(), bson.D{{Key: "_id", Value: oid}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "status", Value: status}}}})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestPartCreateDefaultsGetPatchAndAudit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Fasteners", nil)
	p := e.newPart("M3 screw", cat, nil)

	want := obj{
		"name": "M3 screw", "description": "", "categoryId": cat["id"], "unit": nil, "trackingMode": "quantity",
		"isTemplate": false, "variantOfId": nil, "isVirtual": false, "isPurchaseable": true, "isAssembly": false,
		"status": "active", "parameters": []any{}, "effectiveParameters": []any{}, "missingParameters": []any{},
	}
	for k, v := range want {
		if !reflect.DeepEqual(p[k], v) {
			t.Errorf("%s = %#v, want %#v", k, p[k], v)
		}
	}
	if p["version"] != float64(1) || p["createdBy"].(obj)["id"] != "sub-bob" || !rfc3339ms.MatchString(p["createdAt"].(string)) {
		t.Errorf("meta: %v", p)
	}
	if got := e.ok(200, "GET", partPath(p), nil); !reflect.DeepEqual(got, p) {
		t.Errorf("GET differs:\n%v\n%v", got, p)
	}

	// Explicit values, unit alias stored canonically.
	q := e.newPart("Cable", cat, obj{
		"description": "d", "unit": "inch", "trackingMode": "packaged", "isVirtual": true, "isPurchaseable": false, "isAssembly": true,
	})
	if q["unit"] != "in" || q["trackingMode"] != "packaged" || q["isVirtual"] != true || q["isPurchaseable"] != false || q["isAssembly"] != true {
		t.Errorf("explicit: %v", q)
	}

	// PATCH: only present fields change; null clears description and unit.
	patched := e.ok(200, "PATCH", partPath(q), obj{"version": 1, "name": "Cable 2", "description": nil, "unit": nil, "isVirtual": false})
	if patched["version"] != float64(2) || patched["name"] != "Cable 2" || patched["description"] != "" || patched["unit"] != nil ||
		patched["isVirtual"] != false || patched["trackingMode"] != "packaged" {
		t.Errorf("patched: %v", patched)
	}
	// A patch that changes nothing writes nothing.
	same := e.ok(200, "PATCH", partPath(q), obj{"version": 2, "name": "Cable 2"})
	if same["version"] != float64(2) {
		t.Errorf("no-op bumped version: %v", same)
	}
	// Stale version.
	d := e.expectErr("PATCH", partPath(q), obj{"version": 1, "name": "x"}, 409, "version_conflict")
	if d["version"] != float64(2) {
		t.Errorf("details: %v", d)
	}
	e.expectErr("PATCH", partPath(q), obj{"name": "x"}, 400, "invalid_request")
	e.expectErr("PATCH", "/parts/"+bson.NewObjectID().Hex(), obj{"version": 1, "name": "x"}, 404, "not_found")
	e.expectErr("GET", "/parts/nothex", nil, 404, "not_found")

	// Audit: create has every stored field, update only the changed ones.
	evs := e.audit(bson.D{{Key: "objectType", Value: "part"}, {Key: "objectId", Value: q["id"]}})
	if len(evs) != 2 || evs[0].Action != "create" || evs[1].Action != "update" || evs[0].Actor.ID != "sub-bob" {
		t.Fatalf("events: %+v", evs)
	}
	if c := evs[0].Changes["name"]; c.Before != nil || c.After != "Cable" {
		t.Errorf("create name change: %+v", c)
	}
	if _, has := evs[0].Changes["effectiveParameters"]; has {
		t.Error("computed fields must not be audited")
	}
	wantChanges := map[string]store.Change{
		"name": {Before: "Cable", After: "Cable 2"}, "description": {Before: "d", After: ""},
		"unit": {Before: "in", After: nil}, "isVirtual": {Before: true, After: false},
	}
	if !reflect.DeepEqual(evs[1].Changes, wantChanges) {
		t.Errorf("update changes: %+v", evs[1].Changes)
	}
	if n := e.count(store.AuditEvents); n < 3 {
		t.Errorf("audit events: %d", n)
	}
}

func TestPartValidation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tm := e.template(obj{"name": "t", "type": "text"})
	ok := func() obj { return obj{"name": "p", "categoryId": cat["id"]} }
	with := func(k string, v any) obj { b := ok(); b[k] = v; return b }

	for name, tc := range map[string]struct {
		body   obj
		status int
		code   string
		field  string
		fcode  string
	}{
		"empty name":          {with("name", ""), 400, "invalid_request", "name", "required"},
		"leading whitespace":  {with("name", " p"), 400, "invalid_request", "name", "surrounding_whitespace"},
		"trailing whitespace": {with("name", "p\t"), 400, "invalid_request", "name", "surrounding_whitespace"},
		"long name":           {with("name", strings.Repeat("x", 201)), 400, "invalid_request", "name", "too_long"},
		"long description":    {with("description", strings.Repeat("x", 2001)), 400, "invalid_request", "description", "too_long"},
		"no category":         {obj{"name": "p"}, 400, "invalid_request", "categoryId", "required"},
		"bad category id":     {with("categoryId", "zz"), 400, "invalid_request", "categoryId", "invalid"},
		"missing category":    {with("categoryId", bson.NewObjectID().Hex()), 400, "invalid_request", "categoryId", "not_found"},
		"bad tracking mode":   {with("trackingMode", "bulk"), 400, "invalid_request", "trackingMode", "invalid"},
		"empty unit":          {with("unit", ""), 400, "invalid_request", "unit", "invalid"},
		"unknown unit":        {with("unit", "parsec"), 400, "unknown_unit", "", ""},
		"bad variantOf id":    {with("variantOfId", "zz"), 400, "invalid_request", "variantOfId", "invalid"},
		"missing variantOf":   {with("variantOfId", bson.NewObjectID().Hex()), 400, "invalid_request", "variantOfId", "not_found"},
		"status not allowed":  {with("status", "inactive"), 400, "invalid_request", "", ""},
		"unknown field":       {with("foo", 1), 400, "invalid_request", "", ""},
		"missing template": {with("parameters", []obj{{"templateId": bson.NewObjectID().Hex(), "value": "x"}}),
			400, "invalid_request", "parameters[0].templateId", "not_found"},
		"duplicate template": {with("parameters", []obj{{"templateId": tm["id"], "value": "x"}, {"templateId": tm["id"], "value": "y"}}),
			400, "invalid_request", "parameters[1].templateId", "duplicate"},
		"bad value": {with("parameters", []obj{{"templateId": tm["id"], "value": ""}}), 400, "invalid_value", "", ""},
	} {
		d := e.expectErr("POST", "/parts", tc.body, tc.status, tc.code)
		if tc.field != "" {
			if got := fieldCodes(d)[tc.field]; got != tc.fcode {
				t.Errorf("%s: field %s code %q, want %q (%v)", name, tc.field, got, tc.fcode, d)
			}
		}
	}
	if n := e.count(store.Parts); n != 0 {
		t.Errorf("%d parts stored after failures", n)
	}

	// 200 runes of multibyte text is fine (lengths are in runes).
	e.ok(201, "POST", "/parts", with("name", strings.Repeat("螺", 200)))

	p := e.newPart("p", cat, nil)
	for name, body := range map[string]obj{
		"status":          {"version": 1, "status": "inactive"},
		"parameters":      {"version": 1, "parameters": []any{}},
		"null name":       {"version": 1, "name": nil},
		"null category":   {"version": 1, "categoryId": nil},
		"null tracking":   {"version": 1, "trackingMode": nil},
		"null flag":       {"version": 1, "isTemplate": nil},
		"whitespace name": {"version": 1, "name": "p "},
		"bad tracking":    {"version": 1, "trackingMode": "x"},
		"missing cat":     {"version": 1, "categoryId": bson.NewObjectID().Hex()},
		"bad variantOf":   {"version": 1, "variantOfId": "zz"},
		"version zero":    {"version": 0, "name": "q"},
		"empty body":      {},
	} {
		code, out := e.call("PATCH", partPath(p), "bob", body)
		if code != 400 {
			t.Errorf("%s: status %d %v", name, code, out)
		}
	}
	e.expectErr("PATCH", partPath(p), obj{"version": 1, "unit": "parsec"}, 400, "unknown_unit")

	// Writes need a maintainer, reads do not.
	for _, tc := range []struct {
		m, path string
		body    any
	}{
		{"POST", "/parts", ok()},
		{"PATCH", partPath(p), obj{"version": 1, "name": "q"}},
		{"PUT", paramPath(p, tm), obj{"version": 1, "value": "x"}},
		{"DELETE", paramPath(p, tm) + "?version=1", nil},
	} {
		code, out := e.call(tc.m, tc.path, "alice", tc.body)
		errBody(t, code, 403, "forbidden", out)
	}
	for _, path := range []string{"/parts", partPath(p), partPath(p) + "/variants"} {
		if code, out := e.call("GET", path, "alice", nil); code != 200 {
			t.Errorf("GET %s as user: %d %v", path, code, out)
		}
	}
}

func TestPartReferencesAreLocked(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tm := e.template(obj{"name": "t", "type": "text"})
	tmplPart := e.newPart("tp", cat, obj{"isTemplate": true})
	e.newPart("v", cat, obj{"variantOfId": tmplPart["id"], "parameters": []obj{{"templateId": tm["id"], "value": "x"}}})

	refLock := func(coll string, id any) int32 {
		oid, _ := bson.ObjectIDFromHex(id.(string))
		var doc struct {
			RefLock int32 `bson:"refLock"`
		}
		if err := e.st.DB.Collection(coll).FindOne(context.Background(), bson.D{{Key: "_id", Value: oid}}).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		return doc.RefLock
	}
	// tmplPart was locked by the variant's creation (then, being a template part
	// created before, it was not rewritten since).
	if n := refLock(store.Categories, cat["id"]); n != 2 {
		t.Errorf("category lock count %d, want 2 (two creates)", n)
	}
	if n := refLock(store.ParameterTemplates, tm["id"]); n != 1 {
		t.Errorf("template lock count %d, want 1", n)
	}
	if n := refLock(store.Parts, tmplPart["id"]); n != 1 {
		t.Errorf("template part lock count %d, want 1", n)
	}
}

func TestPartParameterValues(t *testing.T) {
	e := newEnv(t)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	mat := e.template(obj{"name": "Material", "type": "text"})
	color := e.template(obj{"name": "Color", "type": "choice", "choices": []string{"red", "blue"}})
	stray := e.template(obj{"name": "Stray", "type": "boolean"})
	cat := e.category("c", nil)
	e.ok(200, "PUT", "/categories/"+cat["id"].(string)+"/parameters", obj{"version": 1, "parameters": []obj{
		{"templateId": length["id"], "required": true}, {"templateId": mat["id"], "required": true}, {"templateId": color["id"], "required": false},
	}})

	// Create with values: canonical unit, effective list in catalog order
	// (Length, Material, Color by name within the level), out-of-category
	// value last with required false, missing for what is required and unset.
	p := e.newPart("bolt", cat, obj{"parameters": []obj{
		{"templateId": stray["id"], "value": "true"},
		{"templateId": length["id"], "value": "1/2", "unit": "inch"},
	}})
	wantEff := []any{
		obj{"templateId": length["id"], "value": "1/2", "unit": "in", "source": "own", "required": true},
		obj{"templateId": stray["id"], "value": "true", "unit": nil, "source": "own", "required": false},
	}
	if !reflect.DeepEqual(p["effectiveParameters"], wantEff) {
		t.Errorf("effective: %v", p["effectiveParameters"])
	}
	if !reflect.DeepEqual(p["missingParameters"], []any{obj{"templateId": mat["id"]}}) {
		t.Errorf("missing: %v", p["missingParameters"])
	}
	own := p["parameters"].([]any)
	if len(own) != 2 {
		t.Fatalf("own parameters: %v", own)
	}
	if a, b := own[0].(obj)["templateId"].(string), own[1].(obj)["templateId"].(string); a >= b {
		t.Errorf("own parameters not sorted by templateId: %v", own)
	}

	// PUT: sets, validates, canonical unit; audit has before/after sorted.
	p = e.ok(200, "PUT", paramPath(p, mat), obj{"version": 1, "value": "steel"})
	if p["version"] != float64(2) || len(p["missingParameters"].([]any)) != 0 {
		t.Errorf("after PUT: %v", p)
	}
	p = e.ok(200, "PUT", paramPath(p, length), obj{"version": 2, "value": "13", "unit": "mm"})
	evs := e.audit(bson.D{{Key: "objectType", Value: "part"}, {Key: "objectId", Value: p["id"]}, {Key: "action", Value: "update"}})
	if len(evs) != 2 {
		t.Fatalf("events: %+v", evs)
	}
	ch, ok := evs[1].Changes["parameters"]
	if !ok || len(evs[1].Changes) != 1 {
		t.Fatalf("changes: %+v", evs[1].Changes)
	}
	before, after := ch.Before.([]any), ch.After.([]any)
	if len(before) != 3 || len(after) != 3 {
		t.Fatalf("before/after: %v / %v", before, after)
	}
	var sawOld, sawNew bool
	for i := range before {
		if before[i].(obj)["value"] == "1/2" && before[i].(obj)["unit"] == "in" {
			sawOld = true
		}
		if after[i].(obj)["value"] == "13" && after[i].(obj)["unit"] == "mm" {
			sawNew = true
		}
		if i > 0 && (before[i-1].(obj)["templateId"].(string) >= before[i].(obj)["templateId"].(string) ||
			after[i-1].(obj)["templateId"].(string) >= after[i].(obj)["templateId"].(string)) {
			t.Errorf("arrays not sorted by templateId")
		}
	}
	if !sawOld || !sawNew {
		t.Errorf("audit values: %v / %v", before, after)
	}
	// Same value again: nothing written.
	same := e.ok(200, "PUT", paramPath(p, length), obj{"version": ver(p), "value": "13", "unit": "mm"})
	if ver(same) != ver(p) {
		t.Errorf("identical PUT bumped the version")
	}

	// Rejections.
	v := ver(p)
	for name, tc := range map[string]struct {
		tmpl obj
		body obj
		code string
	}{
		"number without unit":   {length, obj{"version": v, "value": "5"}, "incompatible_unit"},
		"wrong unit category":   {length, obj{"version": v, "value": "5", "unit": "kg"}, "incompatible_unit"},
		"unknown unit":          {length, obj{"version": v, "value": "5", "unit": "parsec"}, "unknown_unit"},
		"bad number":            {length, obj{"version": v, "value": "1e3", "unit": "mm"}, "invalid_value"},
		"bad choice":            {color, obj{"version": v, "value": "green"}, "invalid_value"},
		"unit on text":          {mat, obj{"version": v, "value": "x", "unit": "mm"}, "invalid_value"},
		"bad boolean":           {stray, obj{"version": v, "value": "yes"}, "invalid_value"},
		"missing value":         {mat, obj{"version": v}, "invalid_request"},
		"missing version":       {mat, obj{"value": "x"}, "invalid_request"},
		"unknown template":      {obj{"id": bson.NewObjectID().Hex()}, obj{"version": v, "value": "x"}, "invalid_request"},
		"malformed template id": {obj{"id": "zz"}, obj{"version": v, "value": "x"}, "invalid_request"},
	} {
		code, out := e.call("PUT", paramPath(p, tc.tmpl), "bob", tc.body)
		errBody(t, code, 400, tc.code, out)
		_ = name
	}
	e.expectErr("PUT", paramPath(p, mat), obj{"version": v + 5, "value": "x"}, 409, "version_conflict")

	// DELETE: version required; unset value 404; version conflict.
	e.expectErr("DELETE", paramPath(p, mat), nil, 400, "invalid_request")
	e.expectErr("DELETE", paramPath(p, color)+"?version="+fmt.Sprint(v), nil, 404, "not_found")
	e.expectErr("DELETE", paramPath(p, obj{"id": "zz"})+"?version="+fmt.Sprint(v), nil, 404, "not_found")
	e.expectErr("DELETE", paramPath(p, mat)+"?version=1", nil, 409, "version_conflict")
	del := e.ok(200, "DELETE", paramPath(p, mat)+"?version="+fmt.Sprint(v), nil)
	if ver(del) != v+1 || !reflect.DeepEqual(del["missingParameters"], []any{obj{"templateId": mat["id"]}}) {
		t.Errorf("after DELETE: %v", del)
	}
	evs = e.audit(bson.D{{Key: "objectType", Value: "part"}, {Key: "objectId", Value: p["id"]}, {Key: "action", Value: "update"}})
	if last := evs[len(evs)-1]; len(last.Changes) != 1 || last.Changes["parameters"].After == nil {
		t.Errorf("delete audit: %+v", last.Changes)
	}
}

func TestTemplateVariantRules(t *testing.T) {
	e := newEnv(t)
	c1, c2 := e.category("c1", nil), e.category("c2", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+c1["id"].(string)+"/parameters", obj{"version": 1, "parameters": []obj{{"templateId": length["id"], "required": true}}})
	tmpl := e.newPart("M3 screw", c1, obj{"isTemplate": true, "parameters": []obj{{"templateId": length["id"], "value": "10", "unit": "mm"}}})
	plain := e.newPart("plain", c1, nil)
	inactive := e.newPart("old template", c1, obj{"isTemplate": true})
	e.setStatus(inactive, "inactive")

	// Creation rules.
	e.expectErr("POST", "/parts", obj{"name": "v", "categoryId": c1["id"], "variantOfId": plain["id"]}, 409, "invalid_variant")
	e.expectErr("POST", "/parts", obj{"name": "v", "categoryId": c2["id"], "variantOfId": tmpl["id"]}, 409, "invalid_variant")
	e.expectErr("POST", "/parts", obj{"name": "v", "categoryId": c1["id"], "variantOfId": tmpl["id"], "isTemplate": true}, 409, "invalid_variant")
	v := e.newPart("v10", c1, obj{"variantOfId": tmpl["id"]})
	// One level only: a variant is not a template, so it cannot be a target.
	e.expectErr("POST", "/parts", obj{"name": "vv", "categoryId": c1["id"], "variantOfId": v["id"]}, 409, "invalid_variant")
	// An inactive template is still a valid target.
	e.newPart("v-old", c1, obj{"variantOfId": inactive["id"]})
	// Inheritance in the read model.
	if !reflect.DeepEqual(v["effectiveParameters"], []any{obj{"templateId": length["id"], "value": "10", "unit": "mm", "source": "template", "required": true}}) ||
		len(v["missingParameters"].([]any)) != 0 {
		t.Errorf("variant effective: %v / %v", v["effectiveParameters"], v["missingParameters"])
	}

	// Patch rules.
	patch := func(p obj, body obj) (int, obj) {
		body["version"] = ver(p)
		return e.call("PATCH", partPath(p), "bob", body)
	}
	for name, tc := range map[string]struct {
		p    obj
		body obj
	}{
		"self":                          {plain, obj{"variantOfId": plain["id"]}},
		"to non template":               {plain, obj{"variantOfId": v["id"]}},
		"template and variant":          {plain, obj{"variantOfId": tmpl["id"], "isTemplate": true}},
		"variant becomes template":      {v, obj{"isTemplate": true}},
		"variant changes category":      {v, obj{"categoryId": c2["id"]}},
		"retarget other category":       {e.newPart("x", c2, nil), obj{"variantOfId": tmpl["id"]}},
		"template with variants un-set": {tmpl, obj{"isTemplate": false}},
		"template with variants moves":  {tmpl, obj{"categoryId": c2["id"]}},
		"template with variants links":  {tmpl, obj{"variantOfId": inactive["id"]}},
	} {
		code, out := patch(tc.p, tc.body)
		if code != 409 || out["error"].(obj)["code"] != "invalid_variant" {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	code, out := patch(plain, obj{"variantOfId": bson.NewObjectID().Hex()})
	errBody(t, code, 400, "invalid_request", out)

	// Legal changes: link, retarget to another template of the same category,
	// move a variant together with its link, unlink, and un-template without variants.
	l := patchOK(t, e, plain, obj{"variantOfId": tmpl["id"]})
	if l["variantOfId"] != tmpl["id"] {
		t.Errorf("link: %v", l)
	}
	l = patchOK(t, e, l, obj{"variantOfId": inactive["id"]})
	l = patchOK(t, e, l, obj{"variantOfId": nil})
	if l["variantOfId"] != nil {
		t.Errorf("unlink: %v", l)
	}
	l = patchOK(t, e, l, obj{"categoryId": c2["id"], "isTemplate": true})
	patchOK(t, e, l, obj{"isTemplate": false})
	// Renaming a template that has variants is fine.
	patchOK(t, e, tmpl, obj{"name": "M3 screw (template)"})
}

func patchOK(t *testing.T, e *env, p obj, body obj) obj {
	t.Helper()
	body["version"] = ver(p)
	return e.ok(200, "PATCH", partPath(p), body)
}

func TestVariantFallsBackToTemplateAfterDelete(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	tmpl := e.newPart("tp", cat, obj{"isTemplate": true, "parameters": []obj{{"templateId": length["id"], "value": "10", "unit": "mm"}}})
	v := e.newPart("v", cat, obj{"variantOfId": tmpl["id"]})
	v = e.ok(200, "PUT", paramPath(v, length), obj{"version": 1, "value": "12", "unit": "mm"})
	if eff := v["effectiveParameters"].([]any)[0].(obj); eff["value"] != "12" || eff["source"] != "own" {
		t.Errorf("own value: %v", eff)
	}
	v = e.ok(200, "DELETE", paramPath(v, length)+"?version=2", nil)
	if eff := v["effectiveParameters"].([]any)[0].(obj); eff["value"] != "10" || eff["source"] != "template" || len(v["parameters"].([]any)) != 0 {
		t.Errorf("after delete: %v", v)
	}
	// The template part loses its value: the variant has none left.
	e.ok(200, "DELETE", paramPath(tmpl, length)+"?version=1", nil)
	got := e.ok(200, "GET", partPath(v), nil)
	if len(got["effectiveParameters"].([]any)) != 0 {
		t.Errorf("variant effective after template delete: %v", got["effectiveParameters"])
	}
}

func TestPartUnitChangeAndSupplierParts(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("cable", cat, obj{"unit": "m"})
	other := e.newPart("other", cat, obj{"unit": "m"})
	insert := func(part obj, packUnit any) {
		oid, _ := bson.ObjectIDFromHex(part["id"].(string))
		if _, err := e.st.DB.Collection(store.SupplierParts).InsertOne(context.Background(),
			bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "partId", Value: oid}, {Key: "packUnit", Value: packUnit}}); err != nil {
			t.Fatal(err)
		}
	}
	insert(p, "m")
	insert(p, "mm")
	insert(p, nil) // follows the part's unit: never a problem
	insert(other, "m")

	// Compatible change (m -> cm) and same-category unit work.
	p = patchOK(t, e, p, obj{"unit": "cm"})
	// Incompatible: kg, null.
	for _, u := range []any{"kg", nil} {
		d := e.expectErr("PATCH", partPath(p), obj{"version": ver(p), "unit": u}, 409, "in_use")
		if d["affectedSupplierParts"] != float64(2) {
			t.Errorf("unit %v: details %v", u, d)
		}
	}
	// Other parts and no-pack-unit parts are unaffected; unit change is free.
	free := e.newPart("free", cat, obj{"unit": "m"})
	free = patchOK(t, e, free, obj{"unit": nil})
	if free["unit"] != nil {
		t.Errorf("free: %v", free)
	}
	// Setting the same unit is not a change.
	patchOK(t, e, p, obj{"unit": "cm"})
}

func TestPartSearchSpecExampleAndRanges(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	t1 := e.template(obj{"name": "t1", "type": "number", "unit": "mm"})
	plainNum := e.template(obj{"name": "turns", "type": "number"})
	mat := e.template(obj{"name": "mat", "type": "text"})
	set := func(name string, params ...obj) obj {
		return e.newPart(name, cat, obj{"parameters": params})
	}
	val := func(t obj, v string, u any) obj { return obj{"templateId": t["id"], "value": v, "unit": u} }
	set("a-12.7mm", val(t1, "12.7", "mm"), val(mat, "steel", nil), val(plainNum, "3", nil))
	set("b-half-in", val(t1, "1/2", "in"), val(mat, "Steel", nil), val(plainNum, "10", nil))
	set("c-13mm", val(t1, "13", "mm"), val(plainNum, "2", nil))
	set("d-none")
	tid := t1["id"].(string)
	q := func(query string) []string { return itemNames(e.list(query)) }
	enc := url.QueryEscape

	// The spec example.
	if got := q("?param." + tid + "=" + enc("1/2 in")); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in"}) {
		t.Errorf("eq: %v", got)
	}
	if got := q("?param." + tid + ".min=" + enc("12.7 mm")); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in", "c-13mm"}) {
		t.Errorf("min inclusive: %v", got)
	}
	if got := q("?param." + tid + ".max=" + enc("0.5 in")); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in"}) {
		t.Errorf("max inclusive: %v", got)
	}
	if got := q("?param." + tid + ".min=" + enc("1 cm") + "&param." + tid + ".max=" + enc("12.8 mm")); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in"}) {
		t.Errorf("range: %v", got)
	}
	// Unitless number, text exact match, filters combine (AND).
	if got := q("?param." + plainNum["id"].(string) + ".min=3"); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in"}) {
		t.Errorf("plain min: %v", got)
	}
	if got := q("?param." + mat["id"].(string) + "=steel"); !reflect.DeepEqual(got, []string{"a-12.7mm"}) {
		t.Errorf("text: %v", got)
	}
	if got := q("?param." + mat["id"].(string) + "=steel&param." + tid + "=" + enc("13 mm")); len(got) != 0 {
		t.Errorf("AND: %v", got)
	}

	// Errors.
	for query, code := range map[string]string{
		"?param." + tid + "=12":                                 "invalid_request",
		"?param." + tid + ".min=12":                             "invalid_request",
		"?param." + plainNum["id"].(string) + "=" + enc("3 mm"): "invalid_request",
		"?param." + tid + "=" + enc("12 parsecs"):               "unknown_unit",
		"?param." + tid + "=" + enc("12 kg"):                    "incompatible_unit",
		"?param." + mat["id"].(string) + ".min=1":               "invalid_request",
		"?param." + bson.NewObjectID().Hex() + "=1":             "invalid_request",
		"?sort=param." + bson.NewObjectID().Hex():               "invalid_request",
		"?isTemplate=yes":                                       "invalid_request",
		"?categoryId=zz":                                        "invalid_request",
		"?status=gone":                                          "invalid_request",
		"?limit=0":                                              "invalid_request",
		"?cursor=garbage":                                       "invalid_request",
	} {
		code2, out := e.call("GET", "/parts"+query, "bob", nil)
		errBody(t, code2, 400, code, out)
	}

	// Sorting by parameter: converted values, missing last.
	if got := q("?sort=param." + tid); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in", "c-13mm", "d-none"}) {
		t.Errorf("sort param: %v", got)
	}
	if got := q("?sort=param." + plainNum["id"].(string)); !reflect.DeepEqual(got, []string{"c-13mm", "a-12.7mm", "b-half-in", "d-none"}) {
		t.Errorf("sort plain: %v", got)
	}
	if got := q("?sort=name"); !reflect.DeepEqual(got, []string{"a-12.7mm", "b-half-in", "c-13mm", "d-none"}) {
		t.Errorf("sort name: %v", got)
	}
}

func TestPartSearchPlainFilters(t *testing.T) {
	e := newEnv(t)
	root := e.category("root", nil)
	sub := e.category("sub", root["id"])
	other := e.category("other", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+root["id"].(string)+"/parameters", obj{"version": 1, "parameters": []obj{{"templateId": length["id"], "required": true}}})

	pRoot := e.newPart("Root Part", root, obj{"parameters": []obj{{"templateId": length["id"], "value": "5", "unit": "mm"}}})
	pSub := e.newPart("sub (a.b) part", sub, obj{"isTemplate": true, "trackingMode": "serialized", "isVirtual": true})
	e.newPart("other part", other, obj{"isPurchaseable": false})
	vSub := e.newPart("sub variant", sub, obj{"variantOfId": pSub["id"]})
	old := e.newPart("retired", other, nil)
	e.setStatus(old, "inactive")
	q := func(query string) []string { return itemNames(e.list(query)) }

	if got := q(""); !reflect.DeepEqual(got, []string{"other part", "Root Part", "sub (a.b) part", "sub variant"}) {
		t.Errorf("default (active, by name): %v", got)
	}
	if got := q("?status=inactive"); !reflect.DeepEqual(got, []string{"retired"}) {
		t.Errorf("inactive: %v", got)
	}
	if got := q("?status=all"); len(got) != 5 {
		t.Errorf("all: %v", got)
	}
	// q: case-insensitive substring; regex metacharacters are literal.
	if got := q("?q=ROOT"); !reflect.DeepEqual(got, []string{"Root Part"}) {
		t.Errorf("q: %v", got)
	}
	if got := q("?q=" + url.QueryEscape("(a.b)")); !reflect.DeepEqual(got, []string{"sub (a.b) part"}) {
		t.Errorf("q literal: %v", got)
	}
	if got := q("?q=" + url.QueryEscape("a.b)|")); len(got) != 0 {
		t.Errorf("q metachar: %v", got)
	}
	if got := q("?q=" + url.QueryEscape(".*")); len(got) != 0 {
		t.Errorf("q .*: %v", got)
	}
	// Category subtree and includeSubcategories.
	rid := root["id"].(string)
	if got := q("?categoryId=" + rid); !reflect.DeepEqual(got, []string{"Root Part", "sub (a.b) part", "sub variant"}) {
		t.Errorf("subtree: %v", got)
	}
	if got := q("?categoryId=" + rid + "&includeSubcategories=false"); !reflect.DeepEqual(got, []string{"Root Part"}) {
		t.Errorf("flat: %v", got)
	}
	if got := q("?categoryId=" + bson.NewObjectID().Hex()); len(got) != 0 {
		t.Errorf("unknown category: %v", got)
	}
	// Flags, tracking mode, variantOf.
	if got := q("?isTemplate=true"); !reflect.DeepEqual(got, []string{"sub (a.b) part"}) {
		t.Errorf("isTemplate: %v", got)
	}
	if got := q("?isPurchaseable=false"); !reflect.DeepEqual(got, []string{"other part"}) {
		t.Errorf("isPurchaseable: %v", got)
	}
	if got := q("?isVirtual=true&trackingMode=serialized"); !reflect.DeepEqual(got, []string{"sub (a.b) part"}) {
		t.Errorf("isVirtual: %v", got)
	}
	if got := q("?trackingMode=packaged"); len(got) != 0 {
		t.Errorf("tracking: %v", got)
	}
	if got := q("?variantOf=" + pSub["id"].(string)); !reflect.DeepEqual(got, []string{"sub variant"}) {
		t.Errorf("variantOf: %v", got)
	}
	// missingParameters: root requires Length; subcategories inherit it.
	if got := q("?missingParameters=true"); !reflect.DeepEqual(got, []string{"sub (a.b) part", "sub variant"}) {
		t.Errorf("missing true: %v", got)
	}
	if got := q("?missingParameters=false"); !reflect.DeepEqual(got, []string{"other part", "Root Part"}) {
		t.Errorf("missing false: %v", got)
	}
	// Full representation on list items.
	page := e.list("?q=root")
	it := page["items"].([]any)[0].(obj)
	if !reflect.DeepEqual(it, pRoot) || page["nextCursor"] != nil {
		t.Errorf("list item differs from GET:\n%v\n%v", it, pRoot)
	}
	// Variants endpoint: names, status filter, full representation.
	vpage := e.ok(200, "GET", partPath(pSub)+"/variants", nil)
	if got := itemNames(vpage); !reflect.DeepEqual(got, []string{"sub variant"}) || !reflect.DeepEqual(vpage["items"].([]any)[0], vSub) {
		t.Errorf("variants: %v", vpage)
	}
	e.setStatus(vSub, "inactive")
	if got := itemNames(e.ok(200, "GET", partPath(pSub)+"/variants", nil)); len(got) != 0 {
		t.Errorf("inactive variants hidden by default: %v", got)
	}
	if got := itemNames(e.ok(200, "GET", partPath(pSub)+"/variants?status=all", nil)); len(got) != 1 {
		t.Errorf("status=all variants: %v", got)
	}
	e.expectErr("GET", partPath(pRoot)+"/variants?status=x", nil, 400, "invalid_request")
	e.expectErr("GET", "/parts/"+bson.NewObjectID().Hex()+"/variants", nil, 404, "not_found")
}

func TestPartPaginationWalk(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	tmpl := e.newPart("template", cat, obj{"isTemplate": true})
	units := []string{"mm", "in", "cm"}
	vals := []string{"5", "1/4", "", "1", "0.7", "", "2"}
	want := map[string]bool{}
	for i, v := range vals {
		extra := obj{"variantOfId": tmpl["id"]}
		if v != "" {
			extra["parameters"] = []obj{{"templateId": length["id"], "value": v, "unit": units[i%3]}}
		}
		p := e.newPart(fmt.Sprintf("part-%d", i), cat, extra)
		want[p["id"].(string)] = true
	}
	want[tmpl["id"].(string)] = true

	walk := func(path, sep string, limit int) []string {
		var got []string
		cursor := ""
		for pages := 0; pages < 20; pages++ {
			u := fmt.Sprintf("%s%slimit=%d", path, sep, limit)
			if cursor != "" {
				u += "&cursor=" + url.QueryEscape(cursor)
			}
			page := e.ok(200, "GET", u, nil)
			for _, it := range page["items"].([]any) {
				got = append(got, it.(obj)["id"].(string))
			}
			if page["nextCursor"] == nil {
				return got
			}
			cursor = page["nextCursor"].(string)
		}
		t.Fatal("too many pages")
		return nil
	}
	for _, sort := range []string{"name", "-updatedAt", "param." + length["id"].(string)} {
		ids := walk("/parts?sort="+url.QueryEscape(sort), "&", 2)
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				t.Errorf("sort %s: %s twice", sort, id)
			}
			seen[id] = true
		}
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("sort %s: walked %d items, want %d", sort, len(seen), len(want))
		}
		// Same order as one big page.
		all := e.list("?limit=200&sort=" + url.QueryEscape(sort))
		var order []string
		for _, it := range all["items"].([]any) {
			order = append(order, it.(obj)["id"].(string))
		}
		if !reflect.DeepEqual(ids, order) {
			t.Errorf("sort %s: paged order differs from single page", sort)
		}
	}
	// Parameter order by converted value (mm): 1, 2, 5, 1/4 in = 6.35, 0.7 in = 17.78;
	// parts without a value last, by id (template was created first).
	byParam := e.list("?limit=200&sort=param." + length["id"].(string))
	wantSeq := []string{"part-3", "part-6", "part-0", "part-1", "part-4", "template", "part-2", "part-5"}
	if got := itemNames(byParam); !reflect.DeepEqual(got, wantSeq) {
		t.Errorf("param order: %v, want %v", got, wantSeq)
	}
	// Variants endpoint walks with a cursor too.
	if ids := walk(partPath(tmpl)+"/variants", "?", 3); len(ids) != len(vals) {
		t.Errorf("variants walked %d, want %d", len(ids), len(vals))
	}
	// limit above the max is clamped, not rejected.
	e.list("?limit=100000")
}
