package api_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// ----- helpers -----

// imp posts an import as maintainer. dry is "true", "false" or "" (absent).
func (e *env) imp(dry string, body any) (int, obj) {
	e.t.Helper()
	q := ""
	if dry != "" {
		q = "?dryRun=" + dry
	}
	return e.call("POST", "/imports"+q, "bob", body)
}

// impOK runs an import expecting 200 and returns the report.
func (e *env) impOK(dry string, body any) obj {
	e.t.Helper()
	code, rep := e.imp(dry, body)
	if code != 200 {
		e.t.Fatalf("import status %d: %v", code, rep)
	}
	return rep
}

// impFail runs a real import expecting the 400 error; it returns the report
// held in error.details (items, summary) with dryRun false added, so tests
// can read it like a report.
func (e *env) impFail(body any) obj { return e.impFailWith(400, "invalid_request", body) }

// impFailWith is impFail for another failure status and code (412
// version_conflict, 428 if_match_required).
func (e *env) impFailWith(status int, code string, body any) obj {
	e.t.Helper()
	got, out := e.imp("false", body)
	if got != status {
		e.t.Fatalf("import status %d, want %d: %v", got, status, out)
	}
	if _, top := out["items"]; top || out["error"].(obj)["code"] != code {
		e.t.Fatalf("failed import body: %v", out)
	}
	d := out["error"].(obj)["details"].(obj)
	if _, ok := d["items"].([]any); !ok {
		e.t.Fatalf("no details.items: %v", out)
	}
	if _, ok := d["summary"].(obj); !ok {
		e.t.Fatalf("no details.summary: %v", out)
	}
	if _, has := out["importId"]; has {
		e.t.Fatalf("a failed import has an importId: %v", out)
	}
	rep := obj{"dryRun": false}
	for k, v := range d {
		rep[k] = v
	}
	return rep
}

func (e *env) counts() map[string]int64 {
	e.t.Helper()
	out := map[string]int64{}
	for _, c := range store.Collections {
		out[c] = e.count(c)
	}
	return out
}

func (e *env) requireUnchanged(before map[string]int64) {
	e.t.Helper()
	if after := e.counts(); !reflect.DeepEqual(before, after) {
		e.t.Fatalf("collections changed: before %v after %v", before, after)
	}
}

// reportItem returns the report item of kind and index.
func reportItem(t *testing.T, rep obj, kind string, index int) obj {
	t.Helper()
	for _, it := range rep["items"].([]any) {
		m := it.(obj)
		if m["kind"] == kind && int(m["index"].(float64)) == index {
			return m
		}
	}
	t.Fatalf("no report item %s[%d] in %v", kind, index, rep["items"])
	return nil
}

// errsOf lists "code:field" of the errors of a report item.
func errsOf(it obj) []string {
	out := []string{}
	for _, x := range it["errors"].([]any) {
		m := x.(obj)
		f, _ := m["field"].(string)
		out = append(out, m["code"].(string)+":"+f)
	}
	return out
}

func wantErrs(t *testing.T, rep obj, kind string, index int, want ...string) obj {
	t.Helper()
	it := reportItem(t, rep, kind, index)
	got := errsOf(it)
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s[%d] errors %v, want %v (item %v)", kind, index, got, want, it)
	}
	return it
}

func wantAction(t *testing.T, rep obj, kind string, index int, action string) {
	t.Helper()
	if it := reportItem(t, rep, kind, index); it["action"] != action || len(it["errors"].([]any)) != 0 {
		t.Fatalf("%s[%d] = %v, want action %s without errors", kind, index, it, action)
	}
}

func summaryOf(rep obj, kind string) obj { return rep["summary"].(obj)[kind].(obj) }

func wantSummary(t *testing.T, rep obj, kind string, create, update, unchanged int) {
	t.Helper()
	want := obj{"create": float64(create), "update": float64(update), "unchanged": float64(unchanged)}
	if got := summaryOf(rep, kind); !reflect.DeepEqual(got, want) {
		t.Fatalf("summary %s = %v, want %v", kind, got, want)
	}
}

func getObj(e *env, path string) obj { return e.ok(200, "GET", path, nil) }

// ----- the example batch -----

func specExampleBatch(parent string) obj {
	return obj{
		"categories": []any{obj{"ref": "c-screw", "name": "Screws", "parentId": parent,
			"parameters": []any{obj{"templateRef": "t-len", "required": true}}}},
		"parameterTemplates": []any{obj{"ref": "t-len", "name": "Length", "type": "number", "unit": "mm"}},
		"companies":          []any{obj{"ref": "co-1", "name": "Some Hardware Store", "isSupplier": true}},
		"parts": []any{
			obj{"ref": "p-m3", "name": "M3 socket screw", "categoryRef": "c-screw", "isTemplate": true,
				"variantParameters": []any{obj{"templateRef": "t-len"}}},
			obj{"ref": "p-m3-10", "name": "M3 socket screw 10 mm", "categoryRef": "c-screw", "variantOfRef": "p-m3",
				"parameters": []any{obj{"templateRef": "t-len", "value": "10", "unit": "mm"}}},
		},
		"manufacturerParts": []any{},
		"supplierParts": []any{obj{"ref": "sp-1", "partRef": "p-m3-10", "companyRef": "co-1",
			"url": "https://example.com/m3-10", "packQuantity": "100"}},
	}
}

func TestImportSpecExampleDryRunThenReal(t *testing.T) {
	e := newEnv(t)
	hardware := e.category("Hardware", nil)
	body := specExampleBatch(hardware["id"].(string))
	before := e.counts()

	// Dry run (the default and explicit): full report, nothing written.
	for _, dry := range []string{"", "true"} {
		rep := e.impOK(dry, body)
		if rep["dryRun"] != true || len(rep["items"].([]any)) != 6 {
			t.Fatalf("report: %v", rep)
		}
		if _, has := rep["importId"]; has {
			t.Fatalf("dry run has importId: %v", rep)
		}
		if _, has := rep["createdIds"]; has {
			t.Fatalf("dry run has createdIds: %v", rep)
		}
		for kind, n := range map[string]int{"categories": 1, "parameterTemplates": 1, "companies": 1, "parts": 2, "supplierParts": 1, "manufacturerParts": 0} {
			wantSummary(t, rep, kind, n, 0, 0)
		}
		if rep["summary"].(obj)["errors"] != float64(0) || rep["summary"].(obj)["warnings"] != float64(0) {
			t.Fatalf("summary: %v", rep["summary"])
		}
		it := reportItem(t, rep, "parts", 1)
		if it["ref"] != "p-m3-10" || it["action"] != "create" || len(it["errors"].([]any)) != 0 || len(it["warnings"].([]any)) != 0 {
			t.Fatalf("item: %v", it)
		}
		e.requireUnchanged(before)
	}

	// Real run commits.
	rep := e.impOK("false", body)
	if rep["dryRun"] != false {
		t.Fatalf("report: %v", rep)
	}
	importID, _ := rep["importId"].(string)
	created, _ := rep["createdIds"].(obj)
	if importID == "" || len(created) != 6 {
		t.Fatalf("importId %q createdIds %v", importID, created)
	}
	for _, ref := range []string{"c-screw", "t-len", "co-1", "p-m3", "p-m3-10", "sp-1"} {
		if _, ok := created[ref].(string); !ok {
			t.Fatalf("createdIds lacks %s: %v", ref, created)
		}
	}
	cat := getObj(e, "/categories/"+created["c-screw"].(string))
	if cat["parentId"] != hardware["id"] || cat["name"] != "Screws" {
		t.Fatalf("category: %v", cat)
	}
	tmpl := getObj(e, "/parameter-templates/"+created["t-len"].(string))
	co := getObj(e, "/companies/"+created["co-1"].(string))
	if co["isSupplier"] != true || co["isManufacturer"] != false {
		t.Fatalf("company: %v", co)
	}
	tpl := getObj(e, "/parts/"+created["p-m3"].(string))
	if tpl["isTemplate"] != true || tpl["categoryId"] != cat["id"] {
		t.Fatalf("template part: %v", tpl)
	}
	variant := getObj(e, "/parts/"+created["p-m3-10"].(string))
	if variant["variantOfId"] != tpl["id"] || variant["categoryId"] != cat["id"] {
		t.Fatalf("variant: %v", variant)
	}
	wantEff := []any{obj{"templateId": tmpl["id"], "value": "10", "unit": "mm", "source": "own", "required": true}}
	if !reflect.DeepEqual(variant["effectiveParameters"], wantEff) || !reflect.DeepEqual(variant["missingParameters"], []any{}) {
		t.Fatalf("variant effective parameters: %v / %v", variant["effectiveParameters"], variant["missingParameters"])
	}
	sp := getObj(e, "/supplier-parts/"+created["sp-1"].(string))
	if sp["partId"] != variant["id"] || sp["companyId"] != co["id"] || sp["packQuantity"] != "100" || sp["url"] != "https://example.com/m3-10" {
		t.Fatalf("supplier part: %v", sp)
	}
	bind := getObj(e, "/categories/"+cat["id"].(string)+"/parameters")
	if items := bind["items"].([]any); len(items) != 1 || items[0].(obj)["templateId"] != tmpl["id"] || items[0].(obj)["required"] != true {
		t.Fatalf("bindings: %v", bind)
	}

	// Audit: every event of the import has action import, the importId, and
	// from null for the fields of created objects.
	evs := e.audit(bson.D{{Key: "importId", Value: importID}})
	if len(evs) != 7 { // template, category, bindings, company, 2 parts, supplier part
		t.Fatalf("%d import events, want 7", len(evs))
	}
	creates, filled := 0, 0
	for _, ev := range evs {
		if ev.Action != "import" || ev.ImportID == nil || *ev.ImportID != importID || ev.Actor.ID != "sub-bob" {
			t.Fatalf("event %+v", ev)
		}
		allNil := len(ev.Changes) > 0
		onlyBindings := true
		for _, c := range ev.Changes {
			allNil = allNil && c.From == nil
			onlyBindings = onlyBindings && strings.HasPrefix(c.Field, "parameters[")
		}
		switch {
		case allNil && onlyBindings:
			filled++ // the first bindings of a category: elements added to a list
		case allNil:
			creates++ // created object: from null for every field
		}
	}
	if creates != 6 || filled != 1 {
		t.Fatalf("%d create events and %d first bindings, want 6 and 1", creates, filled)
	}
	if all := e.audit(bson.D{{Key: "action", Value: "import"}}); len(all) != 7 {
		t.Fatalf("%d import events in total", len(all))
	}
	// The category's second event only changes the bindings.
	var catEvents int
	for _, ev := range evs {
		if ev.ObjectType == "category" {
			catEvents++
		}
	}
	if catEvents != 2 {
		t.Fatalf("%d category events, want 2 (create, bindings)", catEvents)
	}
}

func TestImportEmptyAndKindsOptional(t *testing.T) {
	e := newEnv(t)
	rep := e.impOK("", obj{})
	if len(rep["items"].([]any)) != 0 {
		t.Fatalf("report: %v", rep)
	}
	rep = e.impOK("false", obj{"companies": []any{obj{"name": "Acme", "isSupplier": true}}})
	if m := rep["createdIds"].(obj); len(m) != 0 {
		t.Fatalf("createdIds %v (no refs)", m)
	}
	if e.count(store.Companies) != 1 {
		t.Fatal("company not written")
	}
}

// ----- updates -----

func TestImportUpdateItems(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	other := e.category("Tools", nil)
	co := e.company("Acme", true, true)
	tmplA := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	tmplB := e.template(obj{"name": "Color", "type": "text"})
	part := e.newPart("Widget", cat, obj{"description": "old"})
	part = e.ok(200, "PUT", paramPath(part, tmplA), obj{"version": ver(part), "value": "5", "unit": "mm"})
	part = e.ok(200, "PUT", paramPath(part, tmplB), obj{"version": ver(part), "value": "red"})
	mp := e.mpart(part, co, "MPN-1", nil)
	sp := e.spart(part, co, obj{"sku": "SKU-1"})

	body := obj{
		"parameterTemplates": []any{obj{"id": tmplA["id"], "version": 1, "description": "changed"}},
		"categories":         []any{obj{"id": other["id"], "version": 1}}, // no change
		"companies":          []any{obj{"id": co["id"], "version": 1, "website": "https://acme.example.com"}},
		"parts": []any{obj{"id": part["id"], "version": ver(part), "description": "only this field",
			"parameters": []any{obj{"templateId": tmplA["id"], "value": "7", "unit": "mm"}}}},
		"manufacturerParts": []any{obj{"id": mp["id"], "version": 1, "description": "mp desc"}},
		"supplierParts":     []any{obj{"id": sp["id"], "version": 1, "url": "https://example.com/x"}},
	}
	before := e.counts()
	rep := e.impOK("true", body)
	wantAction(t, rep, "parameterTemplates", 0, "update")
	wantAction(t, rep, "categories", 0, "unchanged")
	wantAction(t, rep, "companies", 0, "update")
	wantAction(t, rep, "parts", 0, "update")
	wantAction(t, rep, "manufacturerParts", 0, "update")
	wantAction(t, rep, "supplierParts", 0, "update")
	if it := reportItem(t, rep, "parts", 0); it["id"] != part["id"] || it["ref"] != nil {
		t.Fatalf("update item reports id: %v", it)
	}
	wantSummary(t, rep, "categories", 0, 0, 1)
	wantSummary(t, rep, "parts", 0, 1, 0)
	e.requireUnchanged(before)

	e.impOK("false", body)
	p := getObj(e, partPath(part))
	if p["description"] != "only this field" || p["name"] != "Widget" {
		t.Fatalf("part: %v", p)
	}
	// Only the listed template changed; the other value stays.
	gotParams := map[string]any{}
	for _, v := range p["parameters"].([]any) {
		gotParams[v.(obj)["templateId"].(string)] = v.(obj)["value"]
	}
	if gotParams[tmplA["id"].(string)] != "7" || gotParams[tmplB["id"].(string)] != "red" || len(gotParams) != 2 {
		t.Fatalf("parameters: %v", p["parameters"])
	}
	if getObj(e, "/categories/"+other["id"].(string))["version"] != float64(1) {
		t.Fatal("unchanged category was written")
	}
	if getObj(e, "/parameter-templates/"+tmplA["id"].(string))["description"] != "changed" {
		t.Fatal("template not updated")
	}
	if getObj(e, "/companies/"+co["id"].(string))["website"] != "https://acme.example.com" {
		t.Fatal("company not updated")
	}
	// A part update with a field and a parameter value is two writes.
	evs := e.audit(bson.D{{Key: "objectType", Value: "part"}, {Key: "objectId", Value: part["id"]}, {Key: "action", Value: "import"}})
	if len(evs) != 2 || byField(evs[0].Changes)["description"].From != "old" {
		t.Fatalf("part import events: %+v", evs)
	}
	// Repeating the same batch now fails on every stale version.
	rep = e.impFailWith(412, "version_conflict", body)
	wantErrs(t, rep, "parts", 0, "version_conflict:")
	wantErrs(t, rep, "companies", 0, "version_conflict:")
}

func TestImportUpdateVersionProblems(t *testing.T) {
	e := newEnv(t)
	co := e.company("Acme", true, true)
	body := obj{"companies": []any{
		obj{"id": co["id"], "description": "no version"},
		obj{"id": co["id"], "version": 0},
		obj{"id": co["id"], "version": 1, "ref": "x", "description": "ref on update"},
		obj{"id": "000000000000000000000000", "version": 1},
		obj{"id": "nothex", "version": 1},
		obj{"id": "", "version": 1},
	}}
	rep := e.impOK("", body)
	wantErrs(t, rep, "companies", 0, "if_match_required:version")
	wantErrs(t, rep, "companies", 1, "invalid_request:version")
	wantErrs(t, rep, "companies", 2, "invalid_request:ref")
	wantErrs(t, rep, "companies", 3, "not_found:")
	wantErrs(t, rep, "companies", 4, "not_found:")
	wantErrs(t, rep, "companies", 5, "invalid_request:id")
	if rep["summary"].(obj)["errors"] != float64(6) {
		t.Fatalf("summary: %v", rep["summary"])
	}
}

// Preview, then someone changes the object, then the real run: the whole
// batch fails and nothing is written.
func TestImportStaleVersionAfterPreview(t *testing.T) {
	e := newEnv(t)
	co := e.company("Acme", true, true)
	body := obj{
		"parameterTemplates": []any{obj{"name": "New template", "type": "text"}},
		"companies":          []any{obj{"id": co["id"], "version": 1, "description": "from import"}},
	}
	rep := e.impOK("true", body)
	wantAction(t, rep, "companies", 0, "update")

	e.ok(200, "PATCH", "/companies/"+co["id"].(string), obj{"version": 1, "website": "https://elsewhere.example.com"})
	before := e.counts()
	rep = e.impFailWith(412, "version_conflict", body)
	it := wantErrs(t, rep, "companies", 0, "version_conflict:")
	if d := it["errors"].([]any)[0].(obj)["details"].(obj); d["version"] != float64(2) {
		t.Fatalf("details: %v", d)
	}
	wantAction(t, rep, "parameterTemplates", 0, "create") // fine on its own, still not written
	e.requireUnchanged(before)
	if getObj(e, "/companies/"+co["id"].(string))["description"] != "" {
		t.Fatal("company changed")
	}
}

// ----- all or nothing -----

func TestImportAllOrNothingLastItemFails(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	co := e.company("Existing Co", false, true)
	part := e.newPart("Existing part", cat, nil)
	e.spart(part, co, obj{"sku": "DUP-1"})
	before := e.counts()

	body := obj{
		"categories":         []any{obj{"ref": "c", "name": "Sub", "parentId": cat["id"]}},
		"parameterTemplates": []any{obj{"ref": "t", "name": "T", "type": "text"}},
		"companies":          []any{obj{"ref": "co", "name": "New Co", "isSupplier": true}},
		"parts":              []any{obj{"ref": "p", "name": "New part", "categoryRef": "c"}},
		"supplierParts": []any{
			obj{"partRef": "p", "companyRef": "co", "sku": "OK-1"},
			obj{"partId": part["id"], "companyId": co["id"], "sku": "dup-1"}, // case-insensitive duplicate
		},
	}
	rep := e.impFail(body)
	wantErrs(t, rep, "supplierParts", 1, "duplicate:sku")
	wantErrs(t, rep, "supplierParts", 0)
	wantErrs(t, rep, "categories", 0)
	if rep["summary"].(obj)["errors"] != float64(1) {
		t.Fatalf("summary: %v", rep["summary"])
	}
	wantSummary(t, rep, "supplierParts", 1, 0, 0)
	e.requireUnchanged(before)
	if len(e.audit(bson.D{{Key: "action", Value: "import"}})) != 0 {
		t.Fatal("audit events of a failed import persisted")
	}

	// The same batch as a dry run is 200 with the same error.
	rep = e.impOK("true", body)
	wantErrs(t, rep, "supplierParts", 1, "duplicate:sku")
	e.requireUnchanged(before)

	// Without the bad item it commits.
	body["supplierParts"] = body["supplierParts"].([]any)[:1]
	e.impOK("false", body)
	if e.count(store.SupplierParts) != 2 {
		t.Fatal("supplier part not written")
	}
}

// ----- refs -----

func TestImportRefErrors(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	existingCo := e.company("Existing", true, true)
	body := obj{
		"parameterTemplates": []any{
			obj{"ref": "t1", "name": "T1", "type": "text"},
			obj{"ref": "t1", "name": "T2", "type": "text"}, // duplicate ref
		},
		"categories": []any{
			obj{"name": "A", "parentRef": "nope"},                              // unknown ref
			obj{"name": "B", "parentRef": "t1"},                                // wrong kind
			obj{"name": "C", "parentId": cat["id"], "parentRef": "t1"},         // both
			obj{"id": cat["id"], "version": 1, "ref": "r", "description": "x"}, // ref on update
		},
		"companies": []any{obj{"ref": "bad", "name": "Bad", "isSupplier": true, "unknownField": 1}},
		"parts": []any{
			obj{"ref": "dep", "name": "Dependent", "categoryRef": "bad"}, // wrong kind (company)
			obj{"name": "NoCategory"},
			obj{"name": "FailedParent", "categoryRef": "c-failed"},
		},
		"manufacturerParts": []any{obj{"partRef": "dep", "companyId": existingCo["id"], "mpn": "X"}},
		"supplierParts": []any{
			obj{"companyId": existingCo["id"], "sku": "S"}, // no part
			obj{"partRef": "bad", "companyId": existingCo["id"], "sku": "S2"},
		},
	}
	body["categories"] = append(body["categories"].([]any), obj{"ref": "c-failed", "name": " bad name"})
	rep := e.impOK("", body)
	wantErrs(t, rep, "parameterTemplates", 0)
	it := wantErrs(t, rep, "parameterTemplates", 1, "invalid_request:ref")
	if !strings.Contains(it["errors"].([]any)[0].(obj)["message"].(string), "unique") {
		t.Fatalf("message: %v", it)
	}
	wantErrs(t, rep, "categories", 0, "invalid_request:parentRef")
	it = wantErrs(t, rep, "categories", 1, "invalid_request:parentRef")
	if m := it["errors"].([]any)[0].(obj)["message"].(string); !strings.Contains(m, "parameter template") {
		t.Fatalf("wrong-kind message: %s", m)
	}
	wantErrs(t, rep, "categories", 2, "invalid_request:parentRef")
	wantErrs(t, rep, "categories", 3, "invalid_request:ref")
	wantErrs(t, rep, "categories", 4, "invalid_request:name") // surrounding whitespace
	wantErrs(t, rep, "companies", 0, "invalid_request:unknownField")
	wantErrs(t, rep, "parts", 0, "invalid_request:categoryRef")
	wantErrs(t, rep, "parts", 1, "invalid_request:categoryId")
	it = wantErrs(t, rep, "parts", 2, "invalid_request:categoryRef") // refers to a failed item
	if m := it["errors"].([]any)[0].(obj)["message"].(string); !strings.Contains(m, "has errors") {
		t.Fatalf("failed-ref message: %s", m)
	}
	wantErrs(t, rep, "manufacturerParts", 0, "invalid_request:partRef")
	wantErrs(t, rep, "supplierParts", 0, "invalid_request:partId")
	wantErrs(t, rep, "supplierParts", 1, "invalid_request:partRef")
}

func TestImportRefToUnknownPartInMissingExistingObjects(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	body := obj{
		"parts": []any{
			obj{"name": "P", "categoryId": "000000000000000000000000"},
			obj{"name": "Q", "categoryId": cat["id"], "variantOfId": "000000000000000000000000"},
		},
		"supplierParts": []any{obj{"partId": "000000000000000000000000", "companyId": "000000000000000000000000", "sku": "x"}},
	}
	rep := e.impOK("", body)
	wantErrs(t, rep, "parts", 0, "invalid_request:categoryId")
	wantErrs(t, rep, "parts", 1, "invalid_request:variantOfId")
	wantErrs(t, rep, "supplierParts", 0, "not_found:partId")
}

// ----- categories -----

func TestImportCategoryOrderAndCycle(t *testing.T) {
	e := newEnv(t)
	body := obj{"categories": []any{
		obj{"ref": "leaf", "name": "Leaf", "parentRef": "mid"},
		obj{"ref": "mid", "name": "Mid", "parentRef": "root"},
		obj{"ref": "root", "name": "Root"},
	}}
	rep := e.impOK("false", body)
	ids := rep["createdIds"].(obj)
	leaf := getObj(e, "/categories/"+ids["leaf"].(string))
	if leaf["parentId"] != ids["mid"] || len(leaf["ancestorIds"].([]any)) != 2 {
		t.Fatalf("leaf: %v", leaf)
	}
	if it := reportItem(t, rep, "categories", 0); it["ref"] != "leaf" || it["action"] != "create" {
		t.Fatalf("items keep their index: %v", it)
	}

	// Cycle: a <-> b, c below a, d independent.
	before := e.counts()
	body = obj{"categories": []any{
		obj{"ref": "c", "name": "C", "parentRef": "a"},
		obj{"ref": "a", "name": "A", "parentRef": "b"},
		obj{"ref": "b", "name": "B", "parentRef": "a"},
		obj{"ref": "self", "name": "Self", "parentRef": "self"},
		obj{"ref": "d", "name": "D"},
	}}
	rep = e.impOK("true", body)
	wantErrs(t, rep, "categories", 1, "invalid_parent:parentRef")
	wantErrs(t, rep, "categories", 2, "invalid_parent:parentRef")
	wantErrs(t, rep, "categories", 3, "invalid_parent:parentRef")
	wantErrs(t, rep, "categories", 0, "invalid_request:parentRef") // dependent of a failed item
	wantErrs(t, rep, "categories", 4)
	e.requireUnchanged(before)
	rep = e.impFail(body)
	wantErrs(t, rep, "categories", 1, "invalid_parent:parentRef")
	e.requireUnchanged(before)
}

func TestImportCategoryParametersReplaceOrKeepBindings(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	keep := e.category("Keep", nil)
	a := e.template(obj{"name": "A", "type": "text"})
	b := e.template(obj{"name": "B", "type": "text"})
	for _, c := range []obj{cat, keep} {
		e.ok(200, "PUT", "/categories/"+c["id"].(string)+"/parameters", obj{"version": 1,
			"parameters": []any{obj{"templateId": a["id"], "required": true}}})
	}
	// version is 2 now for both.
	body := obj{
		"parameterTemplates": []any{obj{"ref": "tc", "name": "C", "type": "text"}},
		"categories": []any{
			obj{"id": cat["id"], "version": 2, "parameters": []any{
				obj{"templateId": b["id"], "required": false}, obj{"templateRef": "tc", "required": true}}},
			obj{"id": keep["id"], "version": 2, "description": "untouched bindings"},
		},
	}
	rep := e.impOK("false", body)
	wantAction(t, rep, "categories", 0, "update")
	wantAction(t, rep, "categories", 1, "update")
	own := func(c obj) map[string]bool {
		out := map[string]bool{}
		for _, it := range getObj(e, "/categories/"+c["id"].(string)+"/parameters")["items"].([]any) {
			m := it.(obj)
			out[m["templateId"].(string)] = m["required"].(bool)
		}
		return out
	}
	tc := rep["createdIds"].(obj)["tc"].(string)
	if got := own(cat); !reflect.DeepEqual(got, map[string]bool{b["id"].(string): false, tc: true}) {
		t.Fatalf("replaced bindings: %v", got)
	}
	if got := own(keep); !reflect.DeepEqual(got, map[string]bool{a["id"].(string): true}) {
		t.Fatalf("kept bindings: %v", got)
	}

	// Errors in the list are reported before anything is written.
	before := e.counts()
	rep = e.impOK("true", obj{"categories": []any{obj{"id": cat["id"], "version": 3, "parameters": []any{
		obj{"templateId": a["id"]},
		obj{"templateId": "000000000000000000000000", "required": true},
		obj{"templateId": a["id"], "templateRef": "x", "required": true},
		obj{"templateId": b["id"], "required": true},
		obj{"templateId": b["id"], "required": true},
	}}}})
	wantErrs(t, rep, "categories", 0,
		"invalid_request:parameters[0].required", "invalid_request:parameters[1].templateId",
		"invalid_request:parameters[2].templateRef", "invalid_request:parameters[4].templateId")
	e.requireUnchanged(before)
}

// ----- duplicates -----

func TestImportDuplicatesDoNotAbortProcessing(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	e.company("Existing", true, true)
	e.template(obj{"name": "Existing T", "type": "text"})
	e.category("Sibling", cat["id"])
	before := e.counts()
	body := obj{
		"parameterTemplates": []any{
			obj{"ref": "t1", "name": "existing t", "type": "text"}, // vs existing
			obj{"ref": "t2", "name": "Fresh", "type": "text"},
			obj{"ref": "t3", "name": "FRESH", "type": "text"}, // vs t2 in the batch
			obj{"ref": "t4", "name": "Last", "type": "text"},
		},
		"categories": []any{
			obj{"name": "sibling", "parentId": cat["id"]},   // vs existing sibling
			obj{"name": "Dup", "parentId": cat["id"]},       // ok
			obj{"name": "DUP", "parentId": cat["id"]},       // vs the one above
			obj{"name": "sibling"},                          // other parent (root): fine
			obj{"id": cat["id"], "version": 1, "name": "x"}, // update ok
		},
		"companies": []any{
			obj{"name": "EXISTING", "isSupplier": true},
			obj{"name": "Acme", "isSupplier": true},
			obj{"name": "acme", "isManufacturer": true},
			obj{"name": "Zed", "isSupplier": true},
		},
		"parts": []any{obj{"name": "P", "categoryRef": "nothing"}, obj{"name": "Q", "categoryId": cat["id"]}},
	}
	rep := e.impOK("true", body)
	wantErrs(t, rep, "parameterTemplates", 0, "duplicate:name")
	wantErrs(t, rep, "parameterTemplates", 1)
	wantErrs(t, rep, "parameterTemplates", 2, "duplicate:name")
	wantErrs(t, rep, "parameterTemplates", 3)
	wantErrs(t, rep, "categories", 0, "duplicate:name")
	wantErrs(t, rep, "categories", 1)
	wantErrs(t, rep, "categories", 2, "duplicate:name")
	wantErrs(t, rep, "categories", 3)
	wantErrs(t, rep, "categories", 4)
	wantErrs(t, rep, "companies", 0, "duplicate:name")
	wantErrs(t, rep, "companies", 1)
	wantErrs(t, rep, "companies", 2, "duplicate:name")
	wantErrs(t, rep, "companies", 3)
	wantErrs(t, rep, "parts", 0, "invalid_request:categoryRef")
	wantErrs(t, rep, "parts", 1)
	wantSummary(t, rep, "companies", 2, 0, 0)
	e.requireUnchanged(before)
	e.impFail(body)
	e.requireUnchanged(before)
}

func TestImportUpdateRenamesChecked(t *testing.T) {
	e := newEnv(t)
	a := e.company("Alpha", true, true)
	e.company("Beta", true, true)
	tA := e.template(obj{"name": "TA", "type": "text"})
	e.template(obj{"name": "TB", "type": "text"})
	root := e.category("Root", nil)
	c1 := e.category("One", root["id"])
	e.category("Two", root["id"])
	rep := e.impOK("", obj{
		"companies":          []any{obj{"id": a["id"], "version": 1, "name": "beta"}},
		"parameterTemplates": []any{obj{"id": tA["id"], "version": 1, "name": "tb"}},
		"categories":         []any{obj{"id": c1["id"], "version": 1, "name": "TWO"}},
	})
	wantErrs(t, rep, "companies", 0, "duplicate:name")
	wantErrs(t, rep, "parameterTemplates", 0, "duplicate:name")
	wantErrs(t, rep, "categories", 0, "duplicate:name")
	// Renaming to a case variant of its own name is fine.
	rep = e.impOK("", obj{"companies": []any{obj{"id": a["id"], "version": 1, "name": "ALPHA"}}})
	wantAction(t, rep, "companies", 0, "update")
}

func TestImportSourcingDuplicates(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	co := e.company("Co", true, true)
	part := e.newPart("Part", cat, nil)
	mp := e.mpart(part, co, "MPN-1", nil)
	sp := e.spart(part, co, obj{"sku": "SKU-1"})
	inactive := e.spart(part, co, obj{"sku": "OLD"})
	e.ok(200, "POST", "/supplier-parts/"+inactive["id"].(string)+"/deactivate", obj{"version": 1})
	mp2 := e.mpart(part, co, "MPN-2", nil)
	sp2 := e.spart(part, co, obj{"sku": "SKU-2"})
	before := e.counts()
	pid, cid := part["id"], co["id"]
	body := obj{
		"manufacturerParts": []any{
			obj{"partId": pid, "companyId": cid, "mpn": "mpn-1"},                       // dup existing
			obj{"partId": pid, "companyId": cid, "mpn": "NEW"},                         // ok
			obj{"partId": pid, "companyId": cid, "mpn": "New"},                         // dup in batch
			obj{"id": mp2["id"], "version": 1, "mpn": "Mpn-1"},                         // update into dup
			obj{"id": mp["id"], "version": 1, "mpn": "MPN-1"},                          // unchanged
			obj{"id": mp["id"], "version": 1, "description": "d"},                      // ok
			obj{"partId": pid, "companyId": cid, "mpn": "Another", "description": "x"}, // ok
		},
		"supplierParts": []any{
			obj{"partId": pid, "companyId": cid, "sku": "sku-1"},                   // dup existing
			obj{"partId": pid, "companyId": cid, "sku": "old"},                     // only an inactive one has it: ok
			obj{"partId": pid, "companyId": cid, "url": "https://x.example.com/1"}, // no sku: never collides
			obj{"partId": pid, "companyId": cid, "url": "https://x.example.com/2"},
			obj{"id": sp2["id"], "version": 1, "sku": "Sku-1"},                              // update into dup
			obj{"id": sp["id"], "version": 1, "sku": nil, "url": "https://x.example.com/3"}, // clears sku: fine
		},
	}
	rep := e.impOK("", body)
	wantErrs(t, rep, "manufacturerParts", 0, "duplicate:mpn")
	wantErrs(t, rep, "manufacturerParts", 1)
	wantErrs(t, rep, "manufacturerParts", 2, "duplicate:mpn")
	wantErrs(t, rep, "manufacturerParts", 3, "duplicate:mpn")
	wantErrs(t, rep, "manufacturerParts", 4)
	wantErrs(t, rep, "manufacturerParts", 5)
	wantErrs(t, rep, "manufacturerParts", 6)
	wantErrs(t, rep, "supplierParts", 0, "duplicate:sku")
	wantErrs(t, rep, "supplierParts", 1)
	wantErrs(t, rep, "supplierParts", 2)
	wantErrs(t, rep, "supplierParts", 3)
	wantErrs(t, rep, "supplierParts", 4, "duplicate:sku")
	wantErrs(t, rep, "supplierParts", 5)
	e.requireUnchanged(before)
}

// ----- possible duplicates -----

func TestImportPossibleDuplicateWarnings(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	other := e.category("Other", nil)
	existing := e.newPart("M3 Screw", cat, nil)
	inactive := e.newPart("old thing", cat, nil)
	e.ok(200, "POST", "/parts/"+inactive["id"].(string)+"/deactivate", obj{"version": 1})
	e.newPart("Different category", other, nil)

	body := obj{"parts": []any{
		obj{"ref": "a", "name": "m3 SCREW", "categoryId": cat["id"]},           // vs existing
		obj{"ref": "b", "name": "Brand New", "categoryId": cat["id"]},          // vs c
		obj{"ref": "c", "name": "brand new", "categoryId": cat["id"]},          // vs b
		obj{"ref": "d", "name": "Old Thing", "categoryId": cat["id"]},          // vs inactive existing
		obj{"ref": "e", "name": "Different Category", "categoryId": cat["id"]}, // other category: no warning
		obj{"ref": "f", "name": "Unique", "categoryId": cat["id"]},
	}}
	rep := e.impOK("true", body)
	if rep["summary"].(obj)["warnings"] != float64(4) || rep["summary"].(obj)["errors"] != float64(0) {
		t.Fatalf("summary: %v", rep["summary"])
	}
	warn := func(i int) obj {
		ws := reportItem(t, rep, "parts", i)["warnings"].([]any)
		if len(ws) != 1 {
			t.Fatalf("parts[%d] warnings: %v", i, ws)
		}
		w := ws[0].(obj)
		if w["code"] != "possible_duplicate" || w["message"] == "" {
			t.Fatalf("warning: %v", w)
		}
		return w
	}
	if m := warn(0)["matches"]; !reflect.DeepEqual(m, []any{obj{"id": existing["id"]}}) {
		t.Fatalf("matches a: %v", m)
	}
	if m := warn(1)["matches"]; !reflect.DeepEqual(m, []any{obj{"kind": "parts", "index": float64(2), "ref": "c"}}) {
		t.Fatalf("matches b: %v", m)
	}
	if m := warn(2)["matches"]; !reflect.DeepEqual(m, []any{obj{"kind": "parts", "index": float64(1), "ref": "b"}}) {
		t.Fatalf("matches c: %v", m)
	}
	if m := warn(3)["matches"]; !reflect.DeepEqual(m, []any{obj{"id": inactive["id"]}}) {
		t.Fatalf("matches d: %v", m)
	}
	for _, i := range []int{4, 5} {
		if ws := reportItem(t, rep, "parts", i)["warnings"].([]any); len(ws) != 0 {
			t.Fatalf("parts[%d] warnings: %v", i, ws)
		}
	}

	// Warnings do not block the real run.
	rep = e.impOK("false", body)
	if e.count(store.Parts) != 3+6 {
		t.Fatalf("%d parts", e.count(store.Parts))
	}
	if rep["summary"].(obj)["warnings"] != float64(4) {
		t.Fatalf("summary: %v", rep["summary"])
	}
}

// ----- item shape -----

func TestImportUnknownFieldIsAnItemError(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	part := e.newPart("P", cat, nil)
	before := e.counts()
	body := obj{
		"parts": []any{
			obj{"name": "With status", "categoryId": cat["id"], "status": "inactive"},
			obj{"id": part["id"], "version": 1, "status": "inactive"},
			obj{"name": "Fine", "categoryId": cat["id"]},
			obj{"name": "Wrong type", "categoryId": cat["id"], "isTemplate": "yes"},
			"not an object",
			nil,
		},
		"supplierParts": []any{obj{"partId": part["id"], "companyId": "x", "partRef": "p"}},
	}
	rep := e.impOK("", body)
	wantErrs(t, rep, "parts", 0, "invalid_request:status")
	wantErrs(t, rep, "parts", 1, "invalid_request:status")
	wantErrs(t, rep, "parts", 2)
	wantErrs(t, rep, "parts", 3, "invalid_request:isTemplate")
	wantErrs(t, rep, "parts", 4, "invalid_request:")
	wantErrs(t, rep, "parts", 5, "invalid_request:")
	wantErrs(t, rep, "supplierParts", 0, "invalid_request:partRef")
	e.requireUnchanged(before)
}

func TestImportPartUpdateItemChecksParametersFirst(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	part := e.newPart("P", cat, nil)
	before := e.counts()
	rep := e.impOK("", obj{"parts": []any{obj{"id": part["id"], "version": 1, "name": "Renamed",
		"parameters": []any{
			obj{"templateId": length["id"], "value": "abc", "unit": "mm"},
			obj{"templateId": length["id"], "value": "1", "unit": "mm"},
			obj{"templateId": "000000000000000000000000", "value": "1"},
			obj{"templateRef": "ghost", "value": "1"},
			obj{"templateId": length["id"]},
		}}}})
	it := reportItem(t, rep, "parts", 0)
	got := errsOf(it)
	want := []string{"invalid_value:parameters[0].value", "invalid_request:parameters[1].templateId",
		"invalid_request:parameters[2].templateId", "invalid_request:parameters[3].templateRef", "invalid_request:parameters[4].value", "invalid_request:parameters[4].templateId"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("errors %v, want %v", got, want)
	}
	e.requireUnchanged(before)
}

// ----- limits and access -----

func TestImportMaxItems(t *testing.T) {
	e := newEnvLimit(t, 3)
	three := obj{"companies": []any{obj{"name": "A", "isSupplier": true}, obj{"name": "B", "isSupplier": true}},
		"parameterTemplates": []any{obj{"name": "T", "type": "text"}}}
	e.impOK("true", three)
	four := obj{"companies": []any{obj{"name": "A", "isSupplier": true}, obj{"name": "B", "isSupplier": true}},
		"parameterTemplates": []any{obj{"name": "T", "type": "text"}, obj{"name": "U", "type": "text"}}}
	before := e.counts()
	for _, dry := range []string{"true", "false"} {
		code, body := e.imp(dry, four)
		d := errBody(t, code, 413, "payload_too_large", body)
		if d["maxItems"] != float64(3) || d["items"] != float64(4) {
			t.Fatalf("details: %v", d)
		}
	}
	e.requireUnchanged(before)
}

func TestImportRequestErrorsAndAccess(t *testing.T) {
	e := newEnv(t)
	for _, dry := range []string{"maybe", "1", "TRUE", ""} {
		if dry == "" {
			continue
		}
		code, body := e.imp(dry, obj{})
		details := errBody(t, code, 400, "invalid_request", body)
		if fieldCodes(details)["dryRun"] != "invalid" {
			t.Fatalf("details: %v", details)
		}
	}
	code, body := e.call("POST", "/imports?dryRun=", "bob", obj{})
	errBody(t, code, 400, "invalid_request", body)
	for _, bad := range []any{`{"unknown": []}`, `{"parts": "x"}`, `[]`, `{"parts": [}`, ""} {
		code, body := e.call("POST", "/imports", "bob", bad)
		errBody(t, code, 400, "invalid_request", body)
	}
	code, body = e.call("POST", "/imports", "alice", obj{})
	errBody(t, code, 403, "forbidden", body)
	code, body = e.call("POST", "/imports?dryRun=false", "alice", obj{})
	errBody(t, code, 403, "forbidden", body)
	code, body = e.call("POST", "/imports", "", obj{})
	errBody(t, code, 401, "unauthenticated", body)
	// An admin may import.
	if code, _ = e.call("POST", "/imports", "carol", obj{}); code != 200 {
		t.Fatalf("admin: %d", code)
	}
}

// A variant of a template in the same batch, a template part updated into a
// template, and parts processed in template-first order.
func TestImportTemplatePartsFirstAndVariantRules(t *testing.T) {
	e := newEnv(t)
	cat := e.category("Hardware", nil)
	plain := e.newPart("Will become template", cat, nil)
	body := obj{"parts": []any{
		obj{"ref": "v1", "name": "Variant of new", "categoryId": cat["id"], "variantOfRef": "t-new"},
		obj{"ref": "v2", "name": "Variant of converted", "categoryId": cat["id"], "variantOfId": plain["id"]},
		obj{"id": plain["id"], "version": 1, "isTemplate": true},
		obj{"ref": "t-new", "name": "New template", "categoryId": cat["id"], "isTemplate": true},
	}}
	rep := e.impOK("false", body)
	ids := rep["createdIds"].(obj)
	if getObj(e, "/parts/"+ids["v1"].(string))["variantOfId"] != ids["t-new"] ||
		getObj(e, "/parts/"+ids["v2"].(string))["variantOfId"] != plain["id"] {
		t.Fatal("variants not linked")
	}
	// A variant of a non-template is invalid_variant, and later items still run.
	before := e.counts()
	rep = e.impOK("true", obj{"parts": []any{
		obj{"name": "Bad", "categoryId": cat["id"], "variantOfId": ids["v1"]},
		obj{"name": "Good", "categoryId": cat["id"]},
	}})
	wantErrs(t, rep, "parts", 0, "invalid_variant:")
	wantErrs(t, rep, "parts", 1)
	e.requireUnchanged(before)
}

// The import counts as one audit trail: nothing from a dry run, everything
// from a committed run, nothing from a failed one.
func TestImportAuditOnlyForCommittedRuns(t *testing.T) {
	e := newEnv(t)
	good := obj{"companies": []any{obj{"ref": "c", "name": "Acme", "isSupplier": true}}}
	bad := obj{"companies": []any{obj{"name": "Acme2", "isSupplier": true}, obj{"name": "x", "bogus": true}}}
	e.impOK("true", good)
	e.impFail(bad)
	n, err := e.st.DB.Collection(store.AuditEvents).CountDocuments(context.Background(), bson.D{})
	if err != nil || n != 0 {
		t.Fatalf("%d audit events (%v) after dry run and failed run", n, err)
	}
	e.impOK("false", good)
	evs := e.audit(bson.D{})
	if len(evs) != 1 || evs[0].Action != "import" || evs[0].ObjectType != "company" || byField(evs[0].Changes)["name"].From != nil || byField(evs[0].Changes)["name"].To != "Acme" {
		t.Fatalf("events: %+v", evs)
	}
}

// Two real imports that create the same company at the same time: exactly one
// commits. The loser either sees the winner's company in its pre-check after
// the driver retried it (400 report with a duplicate error) or loses the unique
// key (409 duplicate, nothing written); never a 500, never two companies.
func TestImportConcurrentSameNameOneWins(t *testing.T) {
	e := newEnv(t)
	for round := 0; round < 6; round++ {
		name := "Racer " + string(rune('A'+round))
		body := obj{"companies": []any{obj{"name": name, "isSupplier": true}},
			"parameterTemplates": []any{obj{"name": "T " + name, "type": "text"}}}
		codes := make(chan int, 2)
		for i := 0; i < 2; i++ {
			go func() {
				code, _ := e.callQuiet("POST", "/imports?dryRun=false", body)
				codes <- code
			}()
		}
		c1, c2 := <-codes, <-codes
		t.Logf("round %d: statuses %d, %d", round, c1, c2)
		ok := 0
		for _, c := range []int{c1, c2} {
			switch c {
			case 200:
				ok++
			case 400, 409:
			default:
				t.Fatalf("round %d: status %d", round, c)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: statuses %d and %d, want exactly one 200", round, c1, c2)
		}
		n, err := e.st.DB.Collection(store.Companies).CountDocuments(context.Background(), bson.D{{Key: "name", Value: name}})
		if err != nil || n != 1 {
			t.Fatalf("round %d: %d companies named %s (%v)", round, n, name, err)
		}
		n, _ = e.st.DB.Collection(store.ParameterTemplates).CountDocuments(context.Background(), bson.D{{Key: "name", Value: "T " + name}})
		if n != 1 {
			t.Fatalf("round %d: %d templates", round, n)
		}
	}
}

// An import that creates a supplier part for a company while another request
// removes the company's supplier role: never both.
func TestImportConcurrentWithRoleRemoval(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	for round := 0; round < 6; round++ {
		co := e.company("co"+string(rune('a'+round)), true, true)
		imp := make(chan int, 1)
		patch := make(chan int, 1)
		go func() {
			code, _ := e.callQuiet("POST", "/imports?dryRun=false", obj{"supplierParts": []any{
				obj{"partId": part["id"], "companyId": co["id"], "sku": "s" + string(rune('a'+round))}}})
			imp <- code
		}()
		go func() {
			code, _ := e.callQuiet("PATCH", path("/companies", co), obj{"version": 1, "isSupplier": false})
			patch <- code
		}()
		i, p := <-imp, <-patch
		if i == 200 && p == 200 {
			t.Fatalf("round %d: supplier part imported and role removed", round)
		}
		if i != 200 && i != 400 && i != 409 || p != 200 && p != 409 && p != 400 {
			t.Fatalf("round %d: statuses %d, %d", round, i, p)
		}
	}
}

// A real run that fails answers with the standard error body: 412 when any
// item has a version mismatch, else 428 when an update item lacks its
// version, else 400; per-item results in details.items, counts in
// details.summary. Dry runs stay 200 with the report at the top level.
func TestImportFailureStatusesAndPrecedence(t *testing.T) {
	e := newEnv(t)
	a := e.company("Alpha", true, true)
	b := e.company("Beta", true, true)
	cat := e.category("Cat", nil)
	before := e.counts()

	stale := obj{"id": a["id"], "version": 7, "description": "stale"}
	missing := obj{"id": b["id"], "description": "no version"}
	other := obj{"name": "Alpha"} // duplicate name
	body := obj{"companies": []any{stale, missing, other}}

	// Dry run: 200, report on top level, item codes as documented.
	rep := e.impOK("true", body)
	wantErrs(t, rep, "companies", 0, "version_conflict:")
	wantErrs(t, rep, "companies", 1, "if_match_required:version")
	wantErrs(t, rep, "companies", 2, "duplicate:name")

	// Mismatch beats missing beats other errors.
	rep = e.impFailWith(412, "version_conflict", body)
	wantErrs(t, rep, "companies", 0, "version_conflict:")
	wantErrs(t, rep, "companies", 1, "if_match_required:version")
	wantErrs(t, rep, "companies", 2, "duplicate:name")
	if rep["summary"].(obj)["errors"] != float64(3) {
		t.Errorf("summary: %v", rep["summary"])
	}
	// The failure carries no ETag-less top-level report fields and no version
	// details of a single object.
	code, out := e.imp("false", body)
	if _, has := out["summary"]; has || code != 412 {
		t.Errorf("report fields at the top level: %d %v", code, out)
	}

	rep = e.impFailWith(428, "if_match_required", obj{"companies": []any{missing, other}})
	wantErrs(t, rep, "companies", 0, "if_match_required:version")
	wantErrs(t, rep, "companies", 1, "duplicate:name")

	rep = e.impFailWith(400, "invalid_request", obj{"companies": []any{other, obj{"id": a["id"], "version": 0}}})
	wantErrs(t, rep, "companies", 0, "duplicate:name")
	wantErrs(t, rep, "companies", 1, "invalid_request:version")

	// A mismatch in another kind wins as well.
	e.impFailWith(412, "version_conflict", obj{
		"categories": []any{obj{"id": cat["id"], "version": 5, "name": "x"}},
		"companies":  []any{missing, other},
	})
	e.requireUnchanged(before)

	// With the right versions the batch commits (and an If-Match header is not involved).
	rep = e.impOK("false", obj{"companies": []any{
		obj{"id": a["id"], "version": 1, "description": "ok"},
		obj{"id": b["id"], "version": 1, "description": "ok"},
	}})
	if rep["importId"] == nil {
		t.Errorf("not committed: %v", rep)
	}
}

// An update item's version may go stale between the check and the write: the
// import and a concurrent PATCH race, exactly one wins, and the import never
// fails any other way than 412 version_conflict (same shape as above).
func TestImportConflictRacesWithPatch(t *testing.T) {
	e := newEnv(t)
	for round := 0; round < 10; round++ {
		co := e.company(fmt.Sprintf("co%d", round), true, true)
		type result struct {
			code int
			body obj
		}
		start := make(chan struct{})
		imp, pat := make(chan result, 1), make(chan result, 1)
		go func() {
			<-start
			code, body := e.callQuiet("POST", "/imports?dryRun=false", obj{"companies": []any{obj{"id": co["id"], "version": 1, "description": "import"}}})
			imp <- result{code, body}
		}()
		go func() {
			<-start
			code, body := e.callQuiet("PATCH", path("/companies", co), obj{"version": 1, "website": "https://example.com"})
			pat <- result{code, body}
		}()
		close(start)
		i, p := <-imp, <-pat
		switch {
		case i.code == 200 && p.code == 412, i.code == 412 && p.code == 200:
		default:
			t.Fatalf("round %d: import %d %v / patch %d %v", round, i.code, i.body, p.code, p.body)
		}
		if i.code == 412 {
			er := i.body["error"].(obj)
			items := er["details"].(obj)["items"].([]any)
			if er["code"] != "version_conflict" || len(items) != 1 || items[0].(obj)["errors"].([]any)[0].(obj)["code"] != "version_conflict" {
				t.Fatalf("round %d: shape %v", round, i.body)
			}
		}
	}
}
