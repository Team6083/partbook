package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
)

// found is the names of the parts that q finds, in order.
func (e *env) found(q string) []string {
	e.t.Helper()
	return itemNames(e.list("?" + url.Values{"q": {q}}.Encode()))
}

// wantFound checks, for each query, the names of the parts it finds.
func (e *env) wantFound(want map[string][]string) {
	e.t.Helper()
	for q, names := range want {
		if got := e.found(q); !slices.Equal(got, names) {
			e.t.Errorf("q=%q: %q, want %q", q, got, names)
		}
	}
}

// requireFresh checks that every stored search text is what it would be if it
// were computed now.
func (e *env) requireFresh() {
	e.t.Helper()
	n, _, err := search.Rebuild(context.Background(), e.st)
	if err != nil {
		e.t.Fatal(err)
	}
	if n != 0 {
		e.t.Errorf("%d search texts were stale", n)
	}
}

// searchText reads the stored text, which the API does not show.
func (e *env) searchText(p obj) string {
	e.t.Helper()
	oid, err := bson.ObjectIDFromHex(idOf(p))
	if err != nil {
		e.t.Fatal(err)
	}
	var doc struct {
		SearchText string `bson:"searchText"`
	}
	if err := e.st.DB.Collection(store.Parts).FindOne(context.Background(), bson.D{{Key: "_id", Value: oid}}).Decode(&doc); err != nil {
		e.t.Fatal(err)
	}
	return doc.SearchText
}

// noSearchText checks that the response does not show the internal field.
func noSearchText(t *testing.T, response obj) {
	t.Helper()
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "searchText") {
		t.Errorf("searchText is in %s", raw)
	}
}

func TestSearchMatching(t *testing.T) {
	e := newEnv(t)
	cat := e.category("fasteners", nil)
	thread := e.template(obj{"name": "Thread", "type": "text"})
	e.newPart("M3 內六角螺絲 10 mm", cat, obj{"parameters": []obj{{"templateId": thread["id"], "value": "coarse"}}})
	e.newPart("am-4121", cat, nil)
	e.newPart("pin 1.5 mm", cat, nil)
	e.newPart("pin 15 mm", cat, nil)
	e.newPart("x (1+2) [a]^$", cat, nil)
	e.newPart("alpha", cat, obj{"description": "beta"})
	e.newPart("cap 10 \u00B5F", cat, nil) // MICRO SIGN

	screw := []string{"M3 內六角螺絲 10 mm"}
	e.wantFound(map[string][]string{
		"M3 10":    screw,
		"10 M3":    screw,
		"10mm":     screw,
		"螺絲 m3":    screw,
		"Ｍ３　螺絲":    screw,
		"coarse":   screw,
		"am4121":   {"am-4121"},
		"ＡＭ４１２１":   {"am-4121"},
		"AM 41/21": {"am-4121"},
		// The Greek letter for the micro sign, and an en dash for the hyphen.
		"10\u03BCF":    {"cap 10 \u00B5F"},
		"AM\u20134121": {"am-4121"},
		"1.5":          {"pin 1.5 mm"},
		"15":           {"pin 15 mm"},
		// Words may be in any field, but none spans two.
		"alpha beta": {"alpha"},
		"alphabeta":  {},
		"habe":       {},
		// Category and parameter template names are not searched.
		"fasteners": {},
		"thread":    {},
		// Regular expression characters are literal.
		"(1+2)": {"x (1+2) [a]^$"},
		"[a]^$": {"x (1+2) [a]^$"},
		"$":     {"x (1+2) [a]^$"},
		".*":    {},
		"1|2":   {},
		"a.":    {},
	})

	// A q without anything left to search is no q.
	all := itemNames(e.list(""))
	for _, q := range []string{"-", " _ / "} {
		if got := e.found(q); !reflect.DeepEqual(got, all) {
			t.Errorf("q=%q: %q, want %q", q, got, all)
		}
	}
}

func TestSearchRelevance(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	param := "param." + idOf(length)
	add := func(name string, extra obj) {
		if extra == nil {
			extra = obj{}
		}
		extra["parameters"] = []obj{{"templateId": length["id"], "value": "1", "unit": "mm"}}
		e.newPart(name, cat, extra)
	}
	// Level by level, each in name order; made in another order.
	add("Washer", obj{"description": "for an M3 nut"})
	add("Wing nut M3", nil)
	add("M3 Nut lock", nil)
	add("M3Nut", nil)
	add("Bolt", obj{"description": "M3 nut"})
	add("Nut M3", nil)
	add("M3 Nut flange", nil)
	add("M3 Nut", nil)
	add("M3 Nut", nil) // a tie of level and name
	add("unrelated", nil)
	want := []string{"M3 Nut", "M3 Nut", "M3Nut", "M3 Nut flange", "M3 Nut lock", "Nut M3", "Wing nut M3", "Bolt", "Washer"}

	base := "q=" + url.QueryEscape("m3 nut")
	wantIDs, _ := e.walk("/parts?"+base, 200, "id")
	for _, extra := range []string{
		"", "&sort=relevance", "&status=all", "&missingParameters=false", "&" + param + "=1mm",
		"&groupVariants=true", "&groupVariants=true&" + param + "=1mm", "&include=manufacturerParts", "&categoryId=" + idOf(cat),
	} {
		query := "/parts?" + base + extra
		if got := itemNames(e.ok(200, "GET", query, nil)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
		for _, limit := range []int{1, 2, len(want)} {
			if got, _ := e.walk(query, limit, "id"); !reflect.DeepEqual(got, wantIDs) {
				t.Errorf("%s limit %d: %v, want %v", query, limit, got, wantIDs)
			}
		}
	}

	byName := []string{"Bolt", "M3 Nut", "M3 Nut", "M3 Nut flange", "M3 Nut lock", "M3Nut", "Nut M3", "Washer", "Wing nut M3"}
	if got := itemNames(e.list("?" + base + "&sort=name")); !reflect.DeepEqual(got, byName) {
		t.Errorf("sort=name: %q, want %q", got, byName)
	}
	// Without q relevance is the name order, and name stays the default.
	all, _ := e.walk("/parts?sort=name", 200, "id")
	for _, query := range []string{"/parts", "/parts?sort=relevance", "/parts?sort=relevance&q=-"} {
		if got, _ := e.walk(query, 1, "id"); !reflect.DeepEqual(got, all) {
			t.Errorf("%s: %v, want %v", query, got, all)
		}
	}

	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	id := bson.NewObjectID().Hex()
	e.ok(200, "GET", "/parts?"+base+"&cursor="+enc(fmt.Sprintf(`{"s":"relevance","l":0,"k":"","id":%q}`, id)), nil)
	for query, cursor := range map[string]string{
		base:                               fmt.Sprintf(`{"s":"relevance","k":"a","id":%q}`, id),
		base + "&a":                        fmt.Sprintf(`{"s":"relevance","l":4,"k":"a","id":%q}`, id),
		base + "&b":                        fmt.Sprintf(`{"s":"relevance","l":-1,"k":"a","id":%q}`, id),
		base + "&c":                        fmt.Sprintf(`{"s":"relevance","l":"1","k":"a","id":%q}`, id),
		base + "&d":                        fmt.Sprintf(`{"s":"name","k":"a","id":%q}`, id),
		base + "&sort=name":                fmt.Sprintf(`{"s":"name","l":1,"k":"a","id":%q}`, id),
		"sort=relevance":                   fmt.Sprintf(`{"s":"relevance","l":1,"k":"a","id":%q}`, id),
		base + "&sort=-updatedAt":          fmt.Sprintf(`{"s":"-updatedAt","l":1,"k":"1","id":%q}`, id),
		base + "&sort=relevance&nothing=1": `{"s":"relevance","l":1,"k":"a","id":"nope"}`,
	} {
		details := e.expectErr("GET", "/parts?"+query+"&cursor="+enc(cursor), nil, 400, "invalid_request")
		if got := fieldCodes(details); got["cursor"] != "invalid" {
			t.Errorf("%s %s: %v", query, cursor, got)
		}
	}
}

// A template part listed for a matching variant ranks by its own name.
func TestSearchRelevanceOfGroupedVariants(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	family := e.tmplPart("Family", cat)
	e.newPart("M3 Nut", cat, obj{"variantOfId": family["id"]})
	e.newPart("Nut M3", cat, nil)
	e.newPart("M3 Nut x", cat, nil)
	query := "/parts?q=" + url.QueryEscape("m3 nut")
	for q, want := range map[string][]any{
		query:                         {"M3 Nut", "M3 Nut x", "Nut M3"},
		query + "&groupVariants=true": {"M3 Nut x", "Nut M3", "Family"},
	} {
		if got, _ := e.walk(q, 1, "name"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
}

func TestSearchTextFollowsParts(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	value := func(v string) []obj { return []obj{{"templateId": length["id"], "value": v, "unit": "mm"}} }

	p := e.newPart("first", cat, obj{"description": "cellar", "parameters": value("11")})
	noSearchText(t, p)
	e.wantFound(map[string][]string{"first": {"first"}, "cellar": {"first"}, "11mm": {"first"}})

	p = patchOK(t, e, p, obj{"name": "second", "description": "attic"})
	noSearchText(t, p)
	e.wantFound(map[string][]string{"first": {}, "cellar": {}, "second": {"second"}, "attic": {"second"}})

	p = e.ok(200, "PUT", paramPath(p, length), obj{"version": p["version"], "value": "22", "unit": "mm"})
	e.wantFound(map[string][]string{"11mm": {}, "22mm": {"second"}})
	p = e.ok(200, "DELETE", paramPath(p, length)+fmt.Sprintf("?version=%v", p["version"]), nil)
	noSearchText(t, p)
	e.wantFound(map[string][]string{"22mm": {}})
	e.requireFresh()
}

// Variants show the values of their template part that they have none for.
func TestSearchTextFollowsTemplateValues(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	material := e.template(obj{"name": "Material", "type": "text"})
	value := func(v string) []obj { return []obj{{"templateId": material["id"], "value": v}} }
	tmpl := e.newPart("base", cat, obj{"isTemplate": true, "parameters": value("brass")})
	variant := e.newPart("child", cat, obj{"variantOfId": tmpl["id"]})
	retired := e.newPart("retired child", cat, obj{"variantOfId": tmpl["id"]})
	e.setStatus(retired, "inactive")
	before := e.part(variant)
	events := len(e.audit(bson.D{{Key: "objectId", Value: variant["id"]}}))
	e.wantFound(map[string][]string{"brass": {"base", "child"}})

	tmpl = e.ok(200, "PUT", paramPath(tmpl, material), obj{"version": tmpl["version"], "value": "steel"})
	e.wantFound(map[string][]string{"brass": {}, "steel": {"base", "child"}})
	if got := e.searchText(retired); !strings.Contains(got, "steel") {
		t.Errorf("inactive variant: %q", got)
	}
	// Indirect updates change nothing of the variant.
	after := e.part(variant)
	for _, field := range []string{"version", "updatedAt", "updatedBy"} {
		if !reflect.DeepEqual(before[field], after[field]) {
			t.Errorf("%s: %v, was %v", field, after[field], before[field])
		}
	}
	if got := len(e.audit(bson.D{{Key: "objectId", Value: variant["id"]}})); got != events {
		t.Errorf("%d audit events of the variant, want %d", got, events)
	}

	tmpl = e.ok(200, "DELETE", paramPath(tmpl, material)+fmt.Sprintf("?version=%v", tmpl["version"]), nil)
	e.wantFound(map[string][]string{"steel": {}})
	e.ok(200, "PUT", paramPath(tmpl, material), obj{"version": tmpl["version"], "value": "nylon"})
	patchOK(t, e, variant, obj{"variantOfId": nil})
	e.wantFound(map[string][]string{"nylon": {"base"}})
	e.requireFresh()
	if got := e.audit(bson.D{{Key: "changes.field", Value: "searchText"}}); len(got) != 0 {
		t.Errorf("audited: %v", got)
	}
}

func TestSearchTextFollowsPartNumbersAndCompanies(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("thing", cat, nil)
	// A part whose numbers are of another company.
	other := e.newPart("other", cat, nil)
	maker := e.ok(201, "POST", "/companies", obj{"name": "Acme", "isManufacturer": true, "isSupplier": true,
		"aliases": []any{"Roadrunner"}})
	shop := e.company("Bazaar", false, true)
	all, none := []string{"thing"}, []string{}

	mp := e.mpart(p, maker, "MPN-1", nil)
	e.wantFound(map[string][]string{"mpn1": all, "acme": all, "roadrunner": all})
	mp = e.ok(200, "PATCH", path("/manufacturer-parts", mp), obj{"version": mp["version"], "mpn": "MPN-2"})
	e.wantFound(map[string][]string{"mpn1": none, "mpn2": all})

	sp := e.spart(p, shop, obj{"sku": "SKU-1"})
	e.wantFound(map[string][]string{"sku1": all, "bazaar": all})
	sp = e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": sp["version"], "sku": "SKU-2"})
	e.wantFound(map[string][]string{"sku1": none, "sku2": all})
	sp = e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": sp["version"], "companyId": maker["id"]})
	e.wantFound(map[string][]string{"bazaar": none, "sku2": all})

	// Deactivated numbers are searched, also after a change of them or of
	// their company.
	mp = e.ok(200, "POST", "/manufacturer-parts/"+idOf(mp)+"/deactivate", obj{"version": mp["version"]})
	sp = e.ok(200, "POST", "/supplier-parts/"+idOf(sp)+"/deactivate", obj{"version": sp["version"]})
	e.wantFound(map[string][]string{"mpn2": all, "sku2": all})

	e.mpart(other, e.company("Elsewhere", true, false), "Z", nil)
	before := e.part(p)
	maker = e.ok(200, "PATCH", path("/companies", maker), obj{"version": maker["version"], "name": "Zenith"})
	e.wantFound(map[string][]string{"acme": none, "zenith": all, "roadrunner": all})
	maker = e.ok(200, "PATCH", path("/companies", maker), obj{"version": maker["version"], "aliases": []any{"Coyote"}})
	e.wantFound(map[string][]string{"roadrunner": none, "coyote": all})
	if got := e.part(p); !reflect.DeepEqual(got, before) {
		t.Errorf("the part changed:\n%v\n%v", got, before)
	}
	e.requireFresh()

	e.delOK("/supplier-parts", sp)
	e.wantFound(map[string][]string{"sku2": none, "mpn2": all, "zenith": all})
	e.delOK("/manufacturer-parts", mp)
	e.wantFound(map[string][]string{"mpn2": none, "zenith": none, "coyote": none})

	// Created together.
	e.ok(201, "POST", partPath(p)+"/manufacturer-parts",
		obj{"companyId": maker["id"], "mpn": "PAIR-M", "supplierPart": obj{"sku": "PAIR-S"}})
	e.wantFound(map[string][]string{"pairm pairs zenith": all})
	e.requireFresh()
}

func TestSearchTextAndImports(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	rep := e.impOK("false", obj{
		"companies": []any{obj{"ref": "co", "name": "Acme", "isManufacturer": true, "isSupplier": true}},
		"parts": []any{
			obj{"ref": "p", "name": "imported", "categoryId": cat["id"]},
		},
		"manufacturerParts": []any{obj{"partRef": "p", "companyRef": "co", "mpn": "IM-1"}},
		"supplierParts":     []any{obj{"partRef": "p", "companyRef": "co", "sku": "IS-1"}},
	})
	noSearchText(t, rep)
	created := rep["createdIds"].(obj)
	part := obj{"id": created["p"]}
	e.wantFound(map[string][]string{"imported im1 is1 acme": {"imported"}})
	e.requireFresh()

	update := obj{
		"companies": []any{obj{"id": created["co"], "version": 1, "name": "Zenith"}},
		"parts":     []any{obj{"id": created["p"], "version": 1, "description": "changed"}},
	}
	text := e.searchText(part)
	noSearchText(t, e.impOK("true", update))
	if got := e.searchText(part); got != text {
		t.Errorf("a preview changed the text from %q to %q", text, got)
	}

	noSearchText(t, e.impOK("false", update))
	e.wantFound(map[string][]string{"acme": {}, "zenith changed im1": {"imported"}})
	e.requireFresh()
}

func TestSearchTextAndExternalSources(t *testing.T) {
	e := newEnv(t)
	noSearchText(t, e.preview("", fullState()))
	_, etag := e.applyOK(`"1"`, fullState())
	e.wantFound(map[string][]string{"part m1 s1 co red": {"Part"}})
	e.requireFresh()

	// A part and a variant that partbook manages, with a number of a company
	// of the source.
	company := e.ok(200, "GET", "/companies?q=Co", nil)["items"].([]any)[0].(obj)
	manual := e.newPart("manual", e.category("own", nil), nil)
	e.mpart(manual, company, "OWN-1", nil)

	state := fullState()
	state["companies"].([]any)[0].(obj)["name"] = "Renamed"
	part := state["parts"].([]any)[0].(obj)
	part["manufacturerParts"].([]any)[0].(obj)["mpn"] = "m-2"
	text := e.searchText(manual)
	noSearchText(t, e.preview("", state))
	if got := e.searchText(manual); got != text {
		t.Errorf("a preview changed the text from %q to %q", text, got)
	}
	rep, etag := e.applyOK(etag, state)
	noSearchText(t, rep)
	e.wantFound(map[string][]string{"renamed own1": {"manual"}, "renamed m2 s1": {"Part"}, "m1": {}})
	e.requireFresh()

	// A record that goes is only deactivated, and stays searchable.
	part["supplierParts"] = []any{}
	e.applyOK(etag, state)
	e.wantFound(map[string][]string{"s1": {"Part"}})
	e.requireFresh()
}
