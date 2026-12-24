package api_test

import (
	"context"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// A UPC-A, the same number as an EAN-13 and GTIN-14, and an EAN-8.
const (
	upcA   = "012345678905"
	ean13  = "0012345678905"
	gtin14 = "00012345678905"
	ean8   = "96385074"
)

// unsetGTIN makes every supplier part look as written before gtin existed.
func (e *env) unsetGTIN() {
	e.t.Helper()
	_, err := e.st.DB.Collection(store.SupplierParts).UpdateMany(context.Background(), bson.D{},
		bson.D{{Key: "$unset", Value: bson.D{{Key: "gtin", Value: ""}}}})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestSupplierPartGTIN(t *testing.T) {
	e := newEnv(t)
	part := e.newPart("p", e.category("c", nil), nil)
	shop := e.company("Shop", false, true)
	create := partPath(part) + "/supplier-parts"

	none := e.spart(part, shop, obj{"sku": "none"})
	if v, ok := none["gtin"]; !ok || v != nil {
		t.Errorf("gtin of a new supplier part: %#v", none)
	}
	sp := e.spart(part, shop, obj{"sku": "a", "gtin": upcA})
	if sp["gtin"] != upcA {
		t.Errorf("gtin not as entered: %v", sp["gtin"])
	}
	// The same barcode again, even of the same company, is no duplicate.
	e.spart(part, shop, obj{"sku": "b", "gtin": upcA})

	for _, v := range []string{"", "012345678906", "12345", " " + upcA, "0-12345-67890-5"} {
		d := e.expectErr("POST", create, obj{"companyId": shop["id"], "sku": "x", "gtin": v}, 400, "invalid_request")
		if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{"gtin": "invalid"}) {
			t.Errorf("create %q: %v", v, got)
		}
		d = e.expectErr("PATCH", path("/supplier-parts", sp), obj{"version": 1, "gtin": v}, 400, "invalid_request")
		if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{"gtin": "invalid"}) {
			t.Errorf("patch %q: %v", v, got)
		}
	}
	e.expectErr("POST", create, obj{"companyId": shop["id"], "sku": "x", "gtin": 96385074}, 400, "invalid_request")
	d := e.expectErr("POST", create, obj{"companyId": shop["id"], "gtin": upcA}, 400, "invalid_request")
	if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{"sku": "required", "url": "required"}) {
		t.Errorf("gtin alone: %v", got)
	}

	p := e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 1, "gtin": ean8})
	if p["gtin"] != ean8 || p["version"] != float64(2) {
		t.Errorf("patched: %v", p)
	}
	if same := e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 2, "gtin": ean8}); same["version"] != float64(2) {
		t.Errorf("no-op patch bumped the version: %v", same)
	}
	if p = e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 2, "description": "d"}); p["gtin"] != ean8 {
		t.Errorf("an unrelated patch changed gtin: %v", p)
	}
	p = e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 3, "gtin": nil})
	if p["gtin"] != nil || p["version"] != float64(4) {
		t.Errorf("cleared: %v", p)
	}
	events := e.audit(bson.D{{Key: "objectId", Value: sp["id"]}, {Key: "action", Value: "update"}})
	if ch := byField(events[0].Changes)["gtin"]; ch.From != upcA || ch.To != ean8 {
		t.Errorf("audit: %v", events[0].Changes)
	}

	// Documents without the field read as null, and it is no change of theirs.
	e.unsetGTIN()
	got := e.ok(200, "GET", path("/supplier-parts", none), nil)
	if v, ok := got["gtin"]; !ok || v != nil {
		t.Errorf("old document: %v", got)
	}
	e.ok(200, "PATCH", path("/supplier-parts", none), obj{"version": 1, "description": "d"})
	events = e.audit(bson.D{{Key: "objectId", Value: none["id"]}, {Key: "action", Value: "update"}})
	if ch := byField(events[0].Changes); len(ch) != 1 {
		t.Errorf("changes of an old document: %v", events[0].Changes)
	}
}

func TestGTINLookup(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	shop := e.company("Shop", false, true)
	other := e.company("Other", false, true)
	one, box, eight := e.newPart("one", cat, nil), e.newPart("box", cat, nil), e.newPart("eight", cat, nil)
	e.spart(one, shop, obj{"sku": "a", "gtin": upcA})
	e.spart(one, other, obj{"sku": "b", "gtin": ean13})
	old := e.spart(box, shop, obj{"sku": "c", "gtin": gtin14})
	e.ok(200, "POST", path("/supplier-parts", old)+"/deactivate", obj{"version": 1})
	e.spart(eight, shop, obj{"sku": "d", "gtin": ean8})
	e.newPart("named 012345678905", cat, nil)

	skus := func(query string) []any {
		return itemKeys(e.ok(200, "GET", "/supplier-parts?"+query, nil), "sku")
	}
	for query, want := range map[string][]any{
		"gtin=" + upcA:                               {"a", "b"},
		"gtin=" + ean13:                              {"a", "b"},
		"gtin=" + gtin14 + "&status=all":             {"a", "b", "c"},
		"gtin=" + upcA + "&status=inactive":          {"c"},
		"gtin=" + upcA + "&companyId=" + idOf(other): {"b"},
		"gtin=" + upcA + "&sku=A":                    {"a"},
		"gtin=000096385074":                          {"d"},
		"gtin=4006381333931":                         {},
		"gtin=":                                      {"a", "b", "d"},
	} {
		if got := skus(query); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
	walked, _ := e.walk("/supplier-parts?include=part&gtin="+upcA, 1, "sku")
	if !reflect.DeepEqual(walked, []any{"a", "b"}) {
		t.Errorf("walked: %v", walked)
	}
	page := e.ok(200, "GET", "/supplier-parts?include=part&gtin="+ean8, nil)
	if got := page["items"].([]any)[0].(obj)["part"].(obj)["name"]; got != "eight" {
		t.Errorf("include=part: %v", page)
	}
	for _, v := range []string{"012345678906", "12345", "abc"} {
		d := e.expectErr("GET", "/supplier-parts?gtin="+v, nil, 400, "invalid_request")
		if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{"gtin": "invalid"}) {
			t.Errorf("%s: %v", v, got)
		}
	}

	for q, want := range map[string][]string{
		upcA:             {"box", "named 012345678905", "one"}, // box by its inactive supplier part
		ean13:            {"box", "one"},
		gtin14:           {"box", "one"},
		ean8:             {"eight"},
		"00000096385074": {"eight"},
		"12345678905":    {"named 012345678905"}, // 11 digits: part of the name only
		"9638507":        {},
		"6385074":        {},
	} {
		if got := itemNames(e.list("?q=" + q)); !reflect.DeepEqual(got, want) {
			t.Errorf("q=%s: %v, want %v", q, got, want)
		}
	}
}

func TestCreatePairGTIN(t *testing.T) {
	d := newPair(t)
	for _, sp := range []obj{{"sku": "s", "gtin": "012345678906"}, {"sku": "s", "gtin": "", "packUnit": "furlong"}} {
		details := d.fails(d.body("m", sp), 400, "invalid_request")
		if got := errorFields(t, details); !reflect.DeepEqual(got, map[string]string{"supplierPart.gtin": "invalid"}) {
			t.Errorf("%v: %v", sp, got)
		}
	}
	created := d.e.ok(201, "POST", d.url, d.body("m", obj{"sku": "s", "gtin": ean13}))
	if got := created["supplierPart"].(obj)["gtin"]; got != ean13 {
		t.Errorf("gtin: %v", created)
	}
}

func TestImportGTIN(t *testing.T) {
	e := newEnv(t)
	part := e.newPart("p", e.category("c", nil), nil)
	shop := e.company("Shop", false, true)
	batch := func(items ...obj) obj { return obj{"supplierParts": items} }
	item := func(gtin any) obj {
		return obj{"ref": "r", "partId": part["id"], "companyId": shop["id"], "sku": "s", "gtin": gtin}
	}

	rep := e.impFail(batch(item("012345678906")))
	wantErrs(t, rep, "supplierParts", 0, "invalid_request:gtin")

	id := e.impOK("false", batch(item(upcA)))["createdIds"].(obj)["r"].(string)
	get := func() obj { return getObj(e, "/supplier-parts/"+id) }
	if get()["gtin"] != upcA {
		t.Errorf("created: %v", get())
	}
	wantSummary(t, e.impOK("false", batch(obj{"id": id, "version": 1, "gtin": upcA})), "supplierParts", 0, 0, 1)
	e.impOK("false", batch(obj{"id": id, "version": 1, "gtin": ean8}))
	if get()["gtin"] != ean8 {
		t.Errorf("updated: %v", get())
	}
	e.impOK("false", batch(obj{"id": id, "version": 2, "gtin": nil}))
	if get()["gtin"] != nil {
		t.Errorf("cleared: %v", get())
	}
}

func TestExternalGTIN(t *testing.T) {
	e := newEnv(t)
	state := func(gtin any) obj {
		s := fullState()
		sp := s["parts"].([]any)[0].(obj)["supplierParts"].([]any)[0].(obj)
		if gtin != nil {
			sp["gtin"] = gtin
		}
		return s
	}
	stored := func() any {
		return e.ok(200, "GET", "/supplier-parts", nil)["items"].([]any)[0].(obj)["gtin"]
	}
	changes := func(rep obj, from, to any) {
		t.Helper()
		items := rep["items"].([]any)
		if len(items) != 1 || !reflect.DeepEqual(items[0].(obj)["changes"], []any{obj{"field": "gtin", "from": from, "to": to}}) {
			t.Errorf("want %v to %v: %v", from, to, items)
		}
	}

	_, etag := e.applyOK(`"1"`, state(nil))
	// A stored document without the field is unchanged.
	e.unsetGTIN()
	if rep := e.preview("", state(nil)); rep["summary"].(obj)["unchanged"] != float64(6) || len(rep["items"].([]any)) != 0 {
		t.Errorf("old document: %v", rep)
	}

	code, rep, _ := e.apply("", etag, state("012345678906"))
	if code != 400 {
		t.Errorf("invalid gtin: %d %v", code, rep)
	}
	rep, etag = e.applyOK(etag, state(upcA))
	changes(rep, nil, upcA)
	if stored() != upcA {
		t.Errorf("stored %v", stored())
	}
	rep, etag = e.applyOK(etag, state(ean13))
	changes(rep, upcA, ean13)
	rep, _ = e.applyOK(etag, state(nil))
	changes(rep, ean13, nil)
	if stored() != nil {
		t.Errorf("not cleared: %v", stored())
	}
}
