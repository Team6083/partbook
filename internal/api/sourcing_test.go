package api_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ----- helpers -----

func path(prefix string, o obj) string { return prefix + "/" + o["id"].(string) }

func (e *env) company(name string, manufacturer, supplier bool) obj {
	e.t.Helper()
	return e.ok(201, "POST", "/companies", obj{"name": name, "isManufacturer": manufacturer, "isSupplier": supplier})
}

func (e *env) mpart(part, company obj, mpn string, extra obj) obj {
	e.t.Helper()
	b := obj{"companyId": company["id"], "mpn": mpn}
	for k, v := range extra {
		b[k] = v
	}
	return e.ok(201, "POST", partPath(part)+"/manufacturer-parts", b)
}

func (e *env) spart(part, company obj, extra obj) obj {
	e.t.Helper()
	b := obj{"companyId": company["id"]}
	for k, v := range extra {
		b[k] = v
	}
	return e.ok(201, "POST", partPath(part)+"/supplier-parts", b)
}

// itemKeys lists field of the items of a response, in order.
func itemKeys(page obj, field string) []any {
	out := []any{}
	for _, it := range page["items"].([]any) {
		out = append(out, it.(obj)[field])
	}
	return out
}

// walk follows nextCursor with the given page size and returns every item
// field in order, and the number of pages.
func (e *env) walk(path string, limit int, field string) ([]any, int) {
	e.t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []any
	cursor, pages := "", 0
	for {
		u := fmt.Sprintf("%s%slimit=%d", path, sep, limit)
		if cursor != "" {
			u += "&cursor=" + cursor
		}
		page := e.ok(200, "GET", u, nil)
		pages++
		all = append(all, itemKeys(page, field)...)
		next, _ := page["nextCursor"].(string)
		if next == "" {
			return all, pages
		}
		cursor = next
		if pages > 100 {
			e.t.Fatal("pagination does not end")
		}
	}
}

func (e *env) auditOf(objType string, o obj) []string {
	e.t.Helper()
	var out []string
	for _, ev := range e.audit(bson.D{{Key: "objectType", Value: objType}, {Key: "objectId", Value: o["id"]}}) {
		out = append(out, ev.Action)
	}
	return out
}

func idOf(o obj) string { return o["id"].(string) }

// ----- companies -----

func TestCompanyCreateGetPatchAndAudit(t *testing.T) {
	e := newEnv(t)
	c := e.ok(201, "POST", "/companies", obj{"name": "Acme", "isSupplier": true})
	want := obj{"name": "Acme", "website": nil, "description": "", "isManufacturer": false, "isSupplier": true, "version": float64(1)}
	for k, v := range want {
		if !reflect.DeepEqual(c[k], v) {
			t.Errorf("%s = %#v, want %#v", k, c[k], v)
		}
	}
	if c["createdBy"].(obj)["id"] != "sub-bob" || !rfc3339ms.MatchString(c["createdAt"].(string)) {
		t.Errorf("meta: %v", c)
	}
	if got := e.ok(200, "GET", path("/companies", c), nil); !reflect.DeepEqual(got, c) {
		t.Errorf("GET differs:\n%v\n%v", got, c)
	}

	p := e.ok(200, "PATCH", path("/companies", c), obj{"version": 1, "name": "Acme Inc", "website": "https://acme.example/shop",
		"description": "d", "isManufacturer": true})
	if p["version"] != float64(2) || p["name"] != "Acme Inc" || p["website"] != "https://acme.example/shop" || p["isManufacturer"] != true || p["isSupplier"] != true {
		t.Errorf("patched: %v", p)
	}
	// null clears website and description; unchanged patch writes nothing.
	p = e.ok(200, "PATCH", path("/companies", c), obj{"version": 2, "website": nil, "description": nil})
	if p["website"] != nil || p["description"] != "" || p["version"] != float64(3) {
		t.Errorf("cleared: %v", p)
	}
	same := e.ok(200, "PATCH", path("/companies", c), obj{"version": 3, "name": "Acme Inc"})
	if same["version"] != float64(3) {
		t.Errorf("no-op patch bumped version: %v", same)
	}
	if got := e.auditOf("company", c); !reflect.DeepEqual(got, []string{"create", "update", "update"}) {
		t.Errorf("audit actions: %v", got)
	}
	evs := e.audit(bson.D{{Key: "objectType", Value: "company"}, {Key: "action", Value: "update"}})
	if ch := byField(evs[0].Changes); ch["name"].To != "Acme Inc" || ch["name"].From != "Acme" || ch["isManufacturer"].To != true {
		t.Errorf("changes: %v", ch)
	}
}

func TestCompanyValidation(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("x", 201)
	cases := []struct {
		name  string
		body  obj
		field string
		code  string
	}{
		{"empty name", obj{"name": "", "isSupplier": true}, "name", "required"},
		{"whitespace", obj{"name": " Acme", "isSupplier": true}, "name", "surrounding_whitespace"},
		{"too long", obj{"name": long, "isSupplier": true}, "name", "too_long"},
		{"ftp website", obj{"name": "A", "isSupplier": true, "website": "ftp://acme.example"}, "website", "invalid"},
		{"relative website", obj{"name": "A", "isSupplier": true, "website": "acme.example"}, "website", "invalid"},
		{"empty website", obj{"name": "A", "isSupplier": true, "website": ""}, "website", "required"},
		{"long description", obj{"name": "A", "isSupplier": true, "description": strings.Repeat("d", 2001)}, "description", "too_long"},
		{"no role", obj{"name": "A"}, "isManufacturer", "invalid"},
		{"both false", obj{"name": "A", "isManufacturer": false, "isSupplier": false}, "isSupplier", "invalid"},
	}
	for _, tc := range cases {
		d := e.expectErr("POST", "/companies", tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("%s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
	e.expectErr("POST", "/companies", obj{"name": "A", "isSupplier": true, "bogus": 1}, 400, "invalid_request")
	if e.count("companies") != 0 {
		t.Error("invalid companies were stored")
	}

	c := e.company("Acme", true, false)
	// Duplicate names, case-insensitively.
	d := e.expectErr("POST", "/companies", obj{"name": "ACME", "isSupplier": true}, 409, "duplicate")
	if len(d["fields"].([]any)) != 1 || d["fields"].([]any)[0].(obj)["field"] != "name" {
		t.Errorf("duplicate details: %v", d)
	}
	other := e.company("Other", true, false)
	e.expectErr("PATCH", path("/companies", other), obj{"version": 1, "name": "acme"}, 409, "duplicate")

	// PATCH validation.
	for _, tc := range []struct {
		body  obj
		field string
		code  string
	}{
		{obj{"version": 1, "name": nil}, "name", "required"},
		{obj{"version": 1, "isSupplier": nil}, "isSupplier", "required"},
		{obj{"version": 1, "website": "ftp://x.example"}, "website", "invalid"},
		{obj{"version": 1, "isManufacturer": false}, "isManufacturer", "invalid"}, // acme would have no role
	} {
		d := e.expectErr("PATCH", path("/companies", c), tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("patch %v: field %s code %q, want %q", tc.body, tc.field, got, tc.code)
		}
	}
	e.expectErr("PATCH", path("/companies", c), obj{"name": "x"}, 428, "if_match_required") // no If-Match
	d = e.expectErr("PATCH", path("/companies", c), obj{"version": 9, "name": "x"}, 412, "version_conflict")
	if d["version"] != float64(1) {
		t.Errorf("version_conflict details: %v", d)
	}
	e.expectErr("GET", "/companies/zzz", nil, 404, "not_found")
	e.expectErr("GET", "/companies/"+bson.NewObjectID().Hex(), nil, 404, "not_found")
	e.expectErr("PATCH", "/companies/"+bson.NewObjectID().Hex(), obj{"version": 1}, 404, "not_found")
}

func TestCompanyListFiltersAndPagination(t *testing.T) {
	e := newEnv(t)
	e.company("delta", true, false)
	e.company("Alpha", false, true)
	e.company("charlie parts", true, true)
	e.company("Bravo", true, false)
	e.company("ALPHA works", false, true)
	names := func(q string) []any { return itemKeys(e.ok(200, "GET", "/companies"+q, nil), "name") }

	all := []any{"Alpha", "ALPHA works", "Bravo", "charlie parts", "delta"}
	if got := names(""); !reflect.DeepEqual(got, all) {
		t.Errorf("sorted by name ci: %v", got)
	}
	if got := names("?q=ALPHA"); !reflect.DeepEqual(got, []any{"Alpha", "ALPHA works"}) {
		t.Errorf("q: %v", got)
	}
	if got := names("?q=" + "ar"); !reflect.DeepEqual(got, []any{"charlie parts"}) {
		t.Errorf("q substring: %v", got)
	}
	if got := names("?q=a.c"); len(got) != 0 {
		t.Errorf("q must not be a regex: %v", got)
	}
	if got := names("?isManufacturer=true"); !reflect.DeepEqual(got, []any{"Bravo", "charlie parts", "delta"}) {
		t.Errorf("isManufacturer: %v", got)
	}
	if got := names("?isSupplier=true&isManufacturer=false"); !reflect.DeepEqual(got, []any{"Alpha", "ALPHA works"}) {
		t.Errorf("both filters: %v", got)
	}
	if got := names("?isSupplier=false"); !reflect.DeepEqual(got, []any{"Bravo", "delta"}) {
		t.Errorf("isSupplier=false: %v", got)
	}
	page := e.ok(200, "GET", "/companies", nil)
	if page["nextCursor"] != nil {
		t.Errorf("nextCursor on the last page: %v", page["nextCursor"])
	}

	for _, limit := range []int{1, 2, 3, 5} {
		got, pages := e.walk("/companies", limit, "name")
		if !reflect.DeepEqual(got, all) {
			t.Errorf("limit %d: walk = %v", limit, got)
		}
		if want := (len(all) + limit - 1) / limit; pages != want {
			t.Errorf("limit %d: %d pages, want %d", limit, pages, want)
		}
	}
	// A company added between pages does not disturb the cursor.
	first := e.ok(200, "GET", "/companies?limit=2", nil)
	e.company("Aardvark", true, false) // sorts before the cursor
	e.company("Zulu", true, false)     // sorts after
	second := e.ok(200, "GET", "/companies?limit=2&cursor="+first["nextCursor"].(string), nil)
	if got := itemKeys(second, "name"); !reflect.DeepEqual(got, []any{"Bravo", "charlie parts"}) {
		t.Errorf("second page after inserts: %v", got)
	}
	// limit handling and bad input.
	if got := len(e.ok(200, "GET", "/companies?limit=100000", nil)["items"].([]any)); got != 7 {
		t.Errorf("clamped limit: %d items", got)
	}
	for _, q := range []string{"?limit=0", "?limit=x", "?isSupplier=maybe", "?cursor=!!"} {
		e.expectErr("GET", "/companies"+q, nil, 400, "invalid_request")
	}
}

func TestCompanyRoleRemovalBlocked(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	c := e.company("Both", true, true)

	// Without parts both roles can go, one at a time.
	free := e.company("Free", true, true)
	free = e.ok(200, "PATCH", path("/companies", free), obj{"version": 1, "isSupplier": false})
	e.ok(200, "PATCH", path("/companies", free), obj{"version": 2, "isSupplier": true, "isManufacturer": false})

	mp := e.mpart(part, c, "MPN-1", nil)
	d := e.expectErr("PATCH", path("/companies", c), obj{"version": 1, "isManufacturer": false}, 409, "blocked_by_dependency")
	if !reflect.DeepEqual(blockerCounts(t, d), map[string]int{"manufacturer_part": 1}) {
		t.Errorf("details: %v", d)
	}
	// Inactive manufacturer parts still count.
	e.ok(200, "POST", path("/manufacturer-parts", mp)+"/deactivate", obj{"version": 1})
	e.expectErr("PATCH", path("/companies", c), obj{"version": 1, "isManufacturer": false}, 409, "blocked_by_dependency")
	// The other role is free.
	c = e.ok(200, "PATCH", path("/companies", c), obj{"version": 1, "isSupplier": false})

	// Supplier side, with only an inactive supplier part.
	s2 := e.company("Shop", true, true)
	sp := e.spart(part, s2, obj{"sku": "S-1"})
	e.ok(200, "POST", path("/supplier-parts", sp)+"/deactivate", obj{"version": 1})
	d = e.expectErr("PATCH", path("/companies", s2), obj{"version": 1, "isSupplier": false}, 409, "blocked_by_dependency")
	if blockerCounts(t, d)["supplier_part"] != 1 {
		t.Errorf("details: %v", d)
	}
	// Keeping the role (or setting it to true) and other edits are fine.
	e.ok(200, "PATCH", path("/companies", s2), obj{"version": 1, "isSupplier": true, "name": "Shop 2"})
	// Nothing was changed by the refused patches.
	if got := e.ok(200, "GET", path("/companies", c), nil); got["isManufacturer"] != true || got["version"] != float64(2) {
		t.Errorf("company after refusals: %v", got)
	}
}

// ----- manufacturer parts -----

func TestManufacturerPartCreateGetPatchAndAudit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("bearing", cat, nil)
	mfr := e.company("SKF", true, false)
	m := e.mpart(part, mfr, "608-2RS", nil)
	want := obj{"partId": part["id"], "companyId": mfr["id"], "mpn": "608-2RS", "url": nil, "description": "", "status": "active", "version": float64(1)}
	for k, v := range want {
		if !reflect.DeepEqual(m[k], v) {
			t.Errorf("%s = %#v, want %#v", k, m[k], v)
		}
	}
	if got := e.ok(200, "GET", path("/manufacturer-parts", m), nil); !reflect.DeepEqual(got, m) {
		t.Errorf("GET differs")
	}
	m2 := e.mpart(part, mfr, "608-ZZ", obj{"url": "http://example.com/608", "description": "shielded"})
	if m2["url"] != "http://example.com/608" || m2["description"] != "shielded" {
		t.Errorf("explicit: %v", m2)
	}

	other := e.company("NSK", true, true)
	p := e.ok(200, "PATCH", path("/manufacturer-parts", m), obj{"version": 1, "mpn": "608-RS", "companyId": other["id"], "url": "https://nsk.example/x"})
	if p["mpn"] != "608-RS" || p["companyId"] != other["id"] || p["url"] != "https://nsk.example/x" || p["version"] != float64(2) {
		t.Errorf("patched: %v", p)
	}
	p = e.ok(200, "PATCH", path("/manufacturer-parts", m), obj{"version": 2, "url": nil, "description": nil})
	if p["url"] != nil || p["version"] != float64(3) {
		t.Errorf("cleared: %v", p)
	}
	if same := e.ok(200, "PATCH", path("/manufacturer-parts", m), obj{"version": 3, "mpn": "608-RS"}); same["version"] != float64(3) {
		t.Errorf("no-op bumped version: %v", same)
	}
	if got := e.auditOf("manufacturer_part", m); !reflect.DeepEqual(got, []string{"create", "update", "update"}) {
		t.Errorf("audit: %v", got)
	}
	// partId is immutable and status is not settable.
	e.expectErr("PATCH", path("/manufacturer-parts", m), obj{"version": 3, "partId": part["id"]}, 400, "invalid_request")
	e.expectErr("PATCH", path("/manufacturer-parts", m), obj{"version": 3, "status": "inactive"}, 400, "invalid_request")
	e.expectErr("POST", partPath(part)+"/manufacturer-parts", obj{"companyId": mfr["id"], "mpn": "X", "status": "inactive"}, 400, "invalid_request")
	e.expectErr("POST", partPath(part)+"/manufacturer-parts", obj{"companyId": mfr["id"], "mpn": "X", "partId": part["id"]}, 400, "invalid_request")
}

func TestManufacturerPartValidation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	mfr := e.company("Mfr", true, false)
	shop := e.company("Shop", false, true)
	post := part
	url := partPath(post) + "/manufacturer-parts"

	for _, tc := range []struct {
		name  string
		body  obj
		field string
		code  string
	}{
		{"missing company", obj{"mpn": "A"}, "companyId", "required"},
		{"bad company id", obj{"companyId": "zz", "mpn": "A"}, "companyId", "invalid"},
		{"unknown company", obj{"companyId": bson.NewObjectID().Hex(), "mpn": "A"}, "companyId", "not_found"},
		{"supplier only", obj{"companyId": shop["id"], "mpn": "A"}, "companyId", "invalid"},
		{"empty mpn", obj{"companyId": mfr["id"], "mpn": ""}, "mpn", "required"},
		{"mpn whitespace", obj{"companyId": mfr["id"], "mpn": "A "}, "mpn", "surrounding_whitespace"},
		{"mpn too long", obj{"companyId": mfr["id"], "mpn": strings.Repeat("m", 101)}, "mpn", "too_long"},
		{"ftp url", obj{"companyId": mfr["id"], "mpn": "A", "url": "ftp://x.example/a"}, "url", "invalid"},
		{"relative url", obj{"companyId": mfr["id"], "mpn": "A", "url": "/a"}, "url", "invalid"},
		{"long description", obj{"companyId": mfr["id"], "mpn": "A", "description": strings.Repeat("d", 2001)}, "description", "too_long"},
	} {
		d := e.expectErr("POST", url, tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("%s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
	e.expectErr("POST", "/parts/"+bson.NewObjectID().Hex()+"/manufacturer-parts", obj{"companyId": mfr["id"], "mpn": "A"}, 404, "not_found")
	e.expectErr("POST", "/parts/zz/manufacturer-parts", obj{"companyId": mfr["id"], "mpn": "A"}, 404, "not_found")
	if e.count("manufacturerParts") != 0 {
		t.Error("invalid manufacturer parts were stored")
	}

	m := e.mpart(part, mfr, "ABC", nil)
	// Duplicates: same company, same mpn, case-insensitive; also on another part.
	d := e.expectErr("POST", url, obj{"companyId": mfr["id"], "mpn": "abc"}, 409, "duplicate")
	if f := d["fields"].([]any); len(f) != 2 || f[0].(obj)["field"] != "companyId" || f[1].(obj)["field"] != "mpn" {
		t.Errorf("duplicate details: %v", d)
	}
	part2 := e.newPart("p2", cat, nil)
	e.expectErr("POST", partPath(part2)+"/manufacturer-parts", obj{"companyId": mfr["id"], "mpn": "ABC"}, 409, "duplicate")
	// Another company may use the same mpn.
	mfr2 := e.company("Mfr2", true, false)
	e.mpart(part, mfr2, "ABC", nil)

	// PATCH rules.
	for _, tc := range []struct {
		body  obj
		field string
		code  string
	}{
		{obj{"version": 1, "companyId": shop["id"]}, "companyId", "invalid"},
		{obj{"version": 1, "companyId": bson.NewObjectID().Hex()}, "companyId", "not_found"},
		{obj{"version": 1, "companyId": nil}, "companyId", "required"},
		{obj{"version": 1, "mpn": nil}, "mpn", "required"},
		{obj{"version": 1, "mpn": " x"}, "mpn", "surrounding_whitespace"},
		{obj{"version": 1, "url": "javascript:alert(1)"}, "url", "invalid"},
	} {
		d := e.expectErr("PATCH", path("/manufacturer-parts", m), tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("patch %v: field %s code %q, want %q", tc.body, tc.field, got, tc.code)
		}
	}
	e.expectErr("PATCH", path("/manufacturer-parts", m), obj{"version": 1, "companyId": mfr2["id"]}, 409, "duplicate")
	e.expectErr("PATCH", path("/manufacturer-parts", m), obj{"mpn": "x"}, 428, "if_match_required")
	e.expectErr("PATCH", path("/manufacturer-parts", m), obj{"version": 5, "mpn": "x"}, 412, "version_conflict")
	e.expectErr("GET", "/manufacturer-parts/"+bson.NewObjectID().Hex(), nil, 404, "not_found")
	e.expectErr("GET", "/manufacturer-parts/zz", nil, 404, "not_found")
}

func TestManufacturerPartListsAndFilters(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p1, p2 := e.newPart("p1", cat, nil), e.newPart("p2", cat, nil)
	a, b := e.company("A", true, false), e.company("B", true, false)
	m1 := e.mpart(p1, a, "bravo", nil)
	e.mpart(p1, b, "Alpha", nil)
	m3 := e.mpart(p2, a, "charlie", nil)
	e.mpart(p2, b, "ALPHA-2", nil)
	e.ok(200, "POST", path("/manufacturer-parts", m3)+"/deactivate", obj{"version": 1})

	mpns := func(url string) []any { return itemKeys(e.ok(200, "GET", url, nil), "mpn") }
	if got := mpns(partPath(p1) + "/manufacturer-parts"); !reflect.DeepEqual(got, []any{"Alpha", "bravo"}) {
		t.Errorf("part list sorted by mpn ci: %v", got)
	}
	if got := mpns(partPath(p2) + "/manufacturer-parts"); !reflect.DeepEqual(got, []any{"ALPHA-2"}) {
		t.Errorf("default active only: %v", got)
	}
	if got := mpns(partPath(p2) + "/manufacturer-parts?status=inactive"); !reflect.DeepEqual(got, []any{"charlie"}) {
		t.Errorf("inactive: %v", got)
	}
	if got := mpns(partPath(p2) + "/manufacturer-parts?status=all"); !reflect.DeepEqual(got, []any{"ALPHA-2", "charlie"}) {
		t.Errorf("all: %v", got)
	}
	if page := e.ok(200, "GET", partPath(p1)+"/manufacturer-parts", nil); page["nextCursor"] != nil || len(page) != 1 {
		t.Errorf("part list must be {items} only: %v", page)
	}
	e.expectErr("GET", partPath(p1)+"/manufacturer-parts?status=x", nil, 400, "invalid_request")
	e.expectErr("GET", "/parts/"+bson.NewObjectID().Hex()+"/manufacturer-parts", nil, 404, "not_found")

	if got := mpns("/manufacturer-parts"); !reflect.DeepEqual(got, []any{"Alpha", "ALPHA-2", "bravo"}) {
		t.Errorf("global default: %v", got)
	}
	if got := mpns("/manufacturer-parts?status=all"); !reflect.DeepEqual(got, []any{"Alpha", "ALPHA-2", "bravo", "charlie"}) {
		t.Errorf("global all: %v", got)
	}
	if got := mpns("/manufacturer-parts?companyId=" + idOf(a) + "&status=all"); !reflect.DeepEqual(got, []any{"bravo", "charlie"}) {
		t.Errorf("companyId: %v", got)
	}
	if got := mpns("/manufacturer-parts?mpn=alpha"); !reflect.DeepEqual(got, []any{"Alpha"}) {
		t.Errorf("mpn ci exact: %v", got)
	}
	if got := mpns("/manufacturer-parts?mpn=alp"); len(got) != 0 {
		t.Errorf("mpn is exact: %v", got)
	}
	if got := mpns("/manufacturer-parts?mpn=BRAVO&companyId=" + idOf(a)); !reflect.DeepEqual(got, []any{"bravo"}) {
		t.Errorf("combined: %v", got)
	}
	_ = m1
	for _, limit := range []int{1, 2} {
		got, _ := e.walk("/manufacturer-parts?status=all", limit, "mpn")
		if !reflect.DeepEqual(got, []any{"Alpha", "ALPHA-2", "bravo", "charlie"}) {
			t.Errorf("walk limit %d: %v", limit, got)
		}
	}
	for _, q := range []string{"?companyId=zz", "?status=x", "?limit=0"} {
		e.expectErr("GET", "/manufacturer-parts"+q, nil, 400, "invalid_request")
	}
}

func TestManufacturerPartDeactivateActivate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	mfr := e.company("Mfr", true, false)
	old := e.mpart(part, mfr, "X-100", nil)
	oldPath := path("/manufacturer-parts", old)

	d := e.ok(200, "POST", oldPath+"/deactivate", obj{"version": 1})
	if d["status"] != "inactive" || d["version"] != float64(2) {
		t.Errorf("deactivated: %v", d)
	}
	// Still readable, hidden from the default lists.
	if got := e.ok(200, "GET", oldPath, nil); got["status"] != "inactive" {
		t.Errorf("inactive is readable: %v", got)
	}
	if got := itemKeys(e.ok(200, "GET", partPath(part)+"/manufacturer-parts", nil), "id"); len(got) != 0 {
		t.Errorf("default list shows inactive: %v", got)
	}

	// Errors: repeated deactivate, missing/stale version.
	e.expectErr("POST", oldPath+"/deactivate", obj{"version": 2}, 409, "invalid_transition")
	e.expectErr("POST", oldPath+"/activate", obj{}, 428, "if_match_required")
	e.expectErr("POST", oldPath+"/activate", nil, 428, "if_match_required")
	e.expectErr("POST", oldPath+"/activate", obj{"version": 0}, 412, "version_conflict")
	if d := e.expectErr("POST", oldPath+"/activate", obj{"version": 1}, 412, "version_conflict"); d["version"] != float64(2) {
		t.Errorf("version_conflict details: %v", d)
	}
	e.expectErr("POST", "/manufacturer-parts/"+bson.NewObjectID().Hex()+"/deactivate", obj{"version": 1}, 404, "not_found")
	e.expectErr("POST", "/manufacturer-parts/zz/activate", obj{"version": 1}, 404, "not_found")

	// A new active manufacturer part with the same mpn is allowed now ...
	repl := e.mpart(part, mfr, "x-100", nil)
	// ... and the old one cannot come back while it is active.
	d2 := e.expectErr("POST", oldPath+"/activate", obj{"version": 2}, 409, "duplicate")
	if f := d2["fields"].([]any); len(f) != 2 {
		t.Errorf("duplicate details: %v", d2)
	}
	if got := e.ok(200, "GET", oldPath, nil); got["status"] != "inactive" || got["version"] != float64(2) {
		t.Errorf("failed activation changed the part: %v", got)
	}
	// After deactivating the replacement, activating works; activating twice does not.
	e.ok(200, "POST", path("/manufacturer-parts", repl)+"/deactivate", obj{"version": 1})
	a := e.ok(200, "POST", oldPath+"/activate", obj{"version": 2})
	if a["status"] != "active" || a["version"] != float64(3) {
		t.Errorf("activated: %v", a)
	}
	e.expectErr("POST", oldPath+"/activate", obj{"version": 3}, 409, "invalid_transition")
	// An inactive manufacturer part can still be patched, and status is untouched.
	p := e.ok(200, "PATCH", path("/manufacturer-parts", repl), obj{"version": 2, "description": "old revision"})
	if p["status"] != "inactive" {
		t.Errorf("patch changed status: %v", p)
	}

	if got := e.auditOf("manufacturer_part", old); !reflect.DeepEqual(got, []string{"create", "deactivate", "activate"}) {
		t.Errorf("audit actions: %v", got)
	}
	evs := e.audit(bson.D{{Key: "objectType", Value: "manufacturer_part"}, {Key: "objectId", Value: old["id"]}, {Key: "action", Value: "deactivate"}})
	ch := byField(evs[0].Changes)
	if len(ch) != 1 || ch["status"].From != "active" || ch["status"].To != "inactive" || evs[0].Actor.ID != "sub-bob" {
		t.Errorf("deactivate event: %+v", evs[0])
	}
}

// ----- supplier parts -----

func TestSupplierPartCreateGetPatchAndAudit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	shop := e.company("Shop", false, true)
	mfr := e.company("Mfr", true, false)
	mp := e.mpart(part, mfr, "CAB-1", nil)

	sp := e.spart(part, shop, obj{"sku": "S-1"})
	want := obj{
		"partId": part["id"], "companyId": shop["id"], "manufacturerPartId": nil, "sku": "S-1", "url": nil,
		"packQuantity": "1", "packUnit": nil, "status": "active", "description": "", "version": float64(1),
	}
	for k, v := range want {
		if !reflect.DeepEqual(sp[k], v) {
			t.Errorf("%s = %#v, want %#v", k, sp[k], v)
		}
	}
	if got := e.ok(200, "GET", path("/supplier-parts", sp), nil); !reflect.DeepEqual(got, sp) {
		t.Errorf("GET differs")
	}
	full := e.spart(part, shop, obj{
		"sku": "S-2", "url": "https://shop.example/s2", "manufacturerPartId": mp["id"], "packQuantity": "1 1/2", "packUnit": "cm",
		"description": "reel",
	})
	if full["manufacturerPartId"] != mp["id"] || full["packQuantity"] != "1 1/2" || full["packUnit"] != "cm" || full["url"] != "https://shop.example/s2" {
		t.Errorf("full: %v", full)
	}
	// Alias input stored canonically.
	if al := e.spart(part, shop, obj{"url": "http://shop.example/x", "packUnit": "inch", "packQuantity": "0.5"}); al["packUnit"] != "in" || al["sku"] != nil || al["packQuantity"] != "0.5" {
		t.Errorf("alias: %v", al)
	}

	p := e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 1, "sku": "S-1b", "url": "https://shop.example/1", "packQuantity": "100",
		"packUnit": "m", "manufacturerPartId": mp["id"], "description": "x"})
	if p["sku"] != "S-1b" || p["packQuantity"] != "100" || p["packUnit"] != "m" || p["manufacturerPartId"] != mp["id"] || p["version"] != float64(2) {
		t.Errorf("patched: %v", p)
	}
	p = e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 2, "sku": nil, "packUnit": nil, "manufacturerPartId": nil, "description": nil})
	if p["sku"] != nil || p["packUnit"] != nil || p["manufacturerPartId"] != nil || p["url"] != "https://shop.example/1" || p["version"] != float64(3) {
		t.Errorf("cleared: %v", p)
	}
	if same := e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 3, "packQuantity": "100"}); same["version"] != float64(3) {
		t.Errorf("no-op bumped version: %v", same)
	}
	if got := e.auditOf("supplier_part", sp); !reflect.DeepEqual(got, []string{"create", "update", "update"}) {
		t.Errorf("audit: %v", got)
	}
	e.expectErr("PATCH", path("/supplier-parts", sp), obj{"version": 3, "status": "inactive"}, 400, "invalid_request")
	e.expectErr("PATCH", path("/supplier-parts", sp), obj{"version": 3, "partId": part["id"]}, 400, "invalid_request")
	e.expectErr("POST", partPath(part)+"/supplier-parts", obj{"companyId": shop["id"], "sku": "Z", "status": "inactive"}, 400, "invalid_request")
}

func TestSupplierPartValidation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	plain := e.newPart("screw", cat, nil)
	otherPart := e.newPart("other", cat, obj{"unit": "m"})
	shop := e.company("Shop", false, true)
	mfr := e.company("Mfr", true, false)
	mpOther := e.mpart(otherPart, mfr, "O-1", nil)
	mpInactive := e.mpart(part, mfr, "I-1", nil)
	e.ok(200, "POST", path("/manufacturer-parts", mpInactive)+"/deactivate", obj{"version": 1})
	url := partPath(part) + "/supplier-parts"
	base := func(extra obj) obj {
		b := obj{"companyId": shop["id"], "sku": "A"}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}

	for _, tc := range []struct {
		name  string
		body  obj
		field string
		code  string
	}{
		{"missing company", obj{"sku": "A"}, "companyId", "required"},
		{"unknown company", base(obj{"companyId": bson.NewObjectID().Hex()}), "companyId", "not_found"},
		{"manufacturer only", base(obj{"companyId": mfr["id"]}), "companyId", "invalid"},
		{"no sku, no url", obj{"companyId": shop["id"]}, "sku", "required"},
		{"null sku and url", obj{"companyId": shop["id"], "sku": nil, "url": nil}, "url", "required"},
		{"empty sku", obj{"companyId": shop["id"], "sku": ""}, "sku", "required"},
		{"sku whitespace", base(obj{"sku": " A"}), "sku", "surrounding_whitespace"},
		{"sku too long", base(obj{"sku": strings.Repeat("s", 101)}), "sku", "too_long"},
		{"bad url", base(obj{"url": "shop.example"}), "url", "invalid"},
		{"pack zero", base(obj{"packQuantity": "0"}), "packQuantity", "out_of_range"},
		{"pack zero fraction", base(obj{"packQuantity": "0/5"}), "packQuantity", "out_of_range"},
		{"pack negative", base(obj{"packQuantity": "-1"}), "packQuantity", "out_of_range"},
		{"pack exponent", base(obj{"packQuantity": "1e3"}), "packQuantity", "invalid"},
		{"pack leading dot", base(obj{"packQuantity": ".5"}), "packQuantity", "invalid"},
		{"pack zero denominator", base(obj{"packQuantity": "1/0"}), "packQuantity", "invalid"},
		{"pack whitespace", base(obj{"packQuantity": " 5"}), "packQuantity", "invalid"},
		{"pack empty", base(obj{"packQuantity": ""}), "packQuantity", "invalid"},
		{"empty packUnit", base(obj{"packUnit": ""}), "packUnit", "invalid"},
		{"mp bad id", base(obj{"manufacturerPartId": "zz"}), "manufacturerPartId", "invalid"},
		{"mp unknown", base(obj{"manufacturerPartId": bson.NewObjectID().Hex()}), "manufacturerPartId", "not_found"},
		{"mp of another part", base(obj{"manufacturerPartId": mpOther["id"]}), "manufacturerPartId", "invalid"},
		{"long description", base(obj{"description": strings.Repeat("d", 2001)}), "description", "too_long"},
	} {
		d := e.expectErr("POST", url, tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("%s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
	// packQuantity grammar that is valid.
	for i, q := range []string{"1", "12.5", "1/2", "-0", "3 1/4", "100"} {
		body := obj{"companyId": shop["id"], "sku": fmt.Sprintf("Q-%d", i), "packQuantity": q}
		if q == "-0" {
			e.expectErr("POST", url, body, 400, "invalid_request")
			continue
		}
		if got := e.ok(201, "POST", url, body); got["packQuantity"] != q {
			t.Errorf("packQuantity %q stored as %v", q, got["packQuantity"])
		}
	}
	// Inactive manufacturer parts of the same part are allowed references.
	if got := e.spart(part, shop, obj{"sku": "WITH-INACTIVE", "manufacturerPartId": mpInactive["id"]}); got["manufacturerPartId"] != mpInactive["id"] {
		t.Errorf("inactive mp reference: %v", got)
	}
	e.expectErr("POST", "/parts/"+bson.NewObjectID().Hex()+"/supplier-parts", base(nil), 404, "not_found")
	e.expectErr("POST", "/parts/zz/supplier-parts", base(nil), 404, "not_found")

	// Pack units: compatible ok; other category, unknown, part without a unit.
	if got := e.spart(part, shop, obj{"sku": "U-cm", "packUnit": "cm"}); got["packUnit"] != "cm" {
		t.Errorf("cm: %v", got)
	}
	e.expectErr("POST", url, base(obj{"sku": "U-kg", "packUnit": "kg"}), 400, "incompatible_unit")
	d := e.expectErr("POST", url, base(obj{"sku": "U-x", "packUnit": "parsec"}), 400, "unknown_unit")
	if d["unit"] != "parsec" {
		t.Errorf("unknown unit details: %v", d)
	}
	for _, u := range []string{"pcs", "m", "kg"} {
		code := "unknown_unit"
		if u != "pcs" {
			code = "incompatible_unit"
		}
		e.expectErr("POST", partPath(plain)+"/supplier-parts", base(obj{"sku": "N-" + u, "packUnit": u}), 400, code)
	}
	if got := e.spart(plain, shop, obj{"sku": "N-null", "packUnit": nil}); got["packUnit"] != nil {
		t.Errorf("null packUnit on a part without unit: %v", got)
	}
	if got := e.count("supplierParts"); got != int64(8) { // 5 valid Q-*, WITH-INACTIVE, U-cm, N-null
		t.Errorf("stored supplier parts: %d", got)
	}
}

func TestSupplierPartPatchRules(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	plain := e.newPart("screw", cat, nil)
	other := e.newPart("other", cat, obj{"unit": "m"})
	shop := e.company("Shop", false, true)
	mfr := e.company("Mfr", true, false)
	mpOther := e.mpart(other, mfr, "O-1", nil)
	sp := e.spart(part, shop, obj{"sku": "S-1"})
	urlOnly := e.spart(part, shop, obj{"url": "https://shop.example/u"})
	pp := path("/supplier-parts", sp)

	for _, tc := range []struct {
		name  string
		path  string
		body  obj
		field string
		code  string
	}{
		{"company not supplier", pp, obj{"version": 1, "companyId": mfr["id"]}, "companyId", "invalid"},
		{"company unknown", pp, obj{"version": 1, "companyId": bson.NewObjectID().Hex()}, "companyId", "not_found"},
		{"company null", pp, obj{"version": 1, "companyId": nil}, "companyId", "required"},
		{"mp of another part", pp, obj{"version": 1, "manufacturerPartId": mpOther["id"]}, "manufacturerPartId", "invalid"},
		{"mp unknown", pp, obj{"version": 1, "manufacturerPartId": bson.NewObjectID().Hex()}, "manufacturerPartId", "not_found"},
		{"sku null leaves nothing", pp, obj{"version": 1, "sku": nil}, "sku", "required"},
		{"url null leaves nothing", path("/supplier-parts", urlOnly), obj{"version": 1, "url": nil}, "url", "required"},
		{"sku whitespace", pp, obj{"version": 1, "sku": "x "}, "sku", "surrounding_whitespace"},
		{"pack null", pp, obj{"version": 1, "packQuantity": nil}, "packQuantity", "required"},
		{"pack zero", pp, obj{"version": 1, "packQuantity": "0"}, "packQuantity", "out_of_range"},
	} {
		d := e.expectErr("PATCH", tc.path, tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("%s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
	e.expectErr("PATCH", pp, obj{"version": 1, "packUnit": "kg"}, 400, "incompatible_unit")
	e.expectErr("PATCH", pp, obj{"version": 1, "packUnit": "furlong"}, 400, "unknown_unit")
	// Removing the sku is fine when a url exists, and the reverse.
	e.ok(200, "PATCH", pp, obj{"version": 1, "url": "https://shop.example/1"})
	e.ok(200, "PATCH", pp, obj{"version": 2, "sku": nil})
	e.ok(200, "PATCH", pp, obj{"version": 3, "sku": "S-1", "url": nil})
	// A part without a unit never gets a packUnit.
	plainSP := e.spart(plain, shop, obj{"sku": "P-1"})
	e.expectErr("PATCH", path("/supplier-parts", plainSP), obj{"version": 1, "packUnit": "m"}, 400, "incompatible_unit")
	e.expectErr("PATCH", pp, obj{"version": 99, "sku": "zz"}, 412, "version_conflict")
	e.expectErr("PATCH", "/supplier-parts/"+bson.NewObjectID().Hex(), obj{"version": 1}, 404, "not_found")
	// Moving to another supplier company is allowed.
	shop2 := e.company("Shop2", true, true)
	if got := e.ok(200, "PATCH", pp, obj{"version": 4, "companyId": shop2["id"]}); got["companyId"] != shop2["id"] {
		t.Errorf("company change: %v", got)
	}
}

func TestSupplierPartUniquenessAndLists(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	part2 := e.newPart("p2", cat, nil)
	a, b := e.company("A", false, true), e.company("B", false, true)

	s1 := e.spart(part, a, obj{"sku": "Bravo"})
	e.expectErr("POST", partPath(part)+"/supplier-parts", obj{"companyId": a["id"], "sku": "BRAVO"}, 409, "duplicate")
	e.expectErr("POST", partPath(part2)+"/supplier-parts", obj{"companyId": a["id"], "sku": "bravo"}, 409, "duplicate")
	e.spart(part, b, obj{"sku": "BRAVO"}) // another company
	// Supplier parts without sku never collide, even with the same url.
	n1 := e.spart(part, a, obj{"url": "https://a.example/same"})
	n2 := e.spart(part, a, obj{"url": "https://a.example/same"})
	e.spart(part2, a, obj{"sku": "alpha"})
	// PATCH into a duplicate.
	e.expectErr("PATCH", path("/supplier-parts", n1), obj{"version": 1, "sku": "bravo"}, 409, "duplicate")

	skus := func(url string) []any { return itemKeys(e.ok(200, "GET", url, nil), "sku") }
	if got := skus("/supplier-parts"); !reflect.DeepEqual(got, []any{"alpha", "Bravo", "BRAVO", nil, nil}) {
		t.Errorf("sku ci then nulls last: %v", got)
	}
	if got := skus(partPath(part) + "/supplier-parts"); !reflect.DeepEqual(got, []any{"Bravo", "BRAVO", nil, nil}) {
		t.Errorf("part list: %v", got)
	}
	if got := skus("/supplier-parts?sku=bRaVo"); !reflect.DeepEqual(got, []any{"Bravo", "BRAVO"}) {
		t.Errorf("sku ci exact: %v", got)
	}
	if got := skus("/supplier-parts?sku=bra"); len(got) != 0 {
		t.Errorf("sku is exact: %v", got)
	}
	if got := skus("/supplier-parts?companyId=" + idOf(a)); !reflect.DeepEqual(got, []any{"alpha", "Bravo", nil, nil}) {
		t.Errorf("companyId: %v", got)
	}
	if got := skus("/supplier-parts?companyId=" + idOf(a) + "&sku=bravo"); !reflect.DeepEqual(got, []any{"Bravo"}) {
		t.Errorf("both: %v", got)
	}
	for _, limit := range []int{1, 2, 3} {
		got, _ := e.walk("/supplier-parts", limit, "sku")
		if !reflect.DeepEqual(got, []any{"alpha", "Bravo", "BRAVO", nil, nil}) {
			t.Errorf("walk limit %d: %v", limit, got)
		}
	}
	ids, _ := e.walk("/supplier-parts?sku=", 1, "id")
	if len(ids) != 5 || (idOf(n1) > idOf(n2)) != (ids[3].(string) > ids[4].(string)) {
		t.Errorf("null skus tie-break by id: %v", ids)
	}
	e.expectErr("GET", partPath(part)+"/supplier-parts?status=x", nil, 400, "invalid_request")
	e.expectErr("GET", "/supplier-parts?companyId=zz", nil, 400, "invalid_request")
	e.expectErr("GET", "/parts/"+bson.NewObjectID().Hex()+"/supplier-parts", nil, 404, "not_found")
	_ = s1
}

func TestSupplierPartDeactivateActivate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	shop := e.company("Shop", false, true)
	old := e.spart(part, shop, obj{"sku": "K-1"})
	oldPath := path("/supplier-parts", old)

	d := e.ok(200, "POST", oldPath+"/deactivate", obj{"version": 1})
	if d["status"] != "inactive" || d["version"] != float64(2) {
		t.Errorf("deactivated: %v", d)
	}
	if got := itemKeys(e.ok(200, "GET", "/supplier-parts", nil), "id"); len(got) != 0 {
		t.Errorf("default lists hide inactive: %v", got)
	}
	if got := itemKeys(e.ok(200, "GET", "/supplier-parts?status=inactive", nil), "id"); !reflect.DeepEqual(got, []any{old["id"]}) {
		t.Errorf("status=inactive: %v", got)
	}
	if got := itemKeys(e.ok(200, "GET", partPath(part)+"/supplier-parts?status=all", nil), "id"); !reflect.DeepEqual(got, []any{old["id"]}) {
		t.Errorf("part list status=all: %v", got)
	}
	e.expectErr("POST", oldPath+"/deactivate", obj{"version": 2}, 409, "invalid_transition")
	e.expectErr("POST", oldPath+"/activate", obj{}, 428, "if_match_required")
	e.expectErr("POST", oldPath+"/activate", obj{"version": 1}, 412, "version_conflict")
	e.expectErr("POST", "/supplier-parts/"+bson.NewObjectID().Hex()+"/activate", obj{"version": 1}, 404, "not_found")

	repl := e.spart(part, shop, obj{"sku": "k-1"})
	e.expectErr("POST", oldPath+"/activate", obj{"version": 2}, 409, "duplicate")
	e.ok(200, "POST", path("/supplier-parts", repl)+"/deactivate", obj{"version": 1})
	if a := e.ok(200, "POST", oldPath+"/activate", obj{"version": 2}); a["status"] != "active" || a["version"] != float64(3) {
		t.Errorf("activated: %v", a)
	}
	e.expectErr("POST", oldPath+"/activate", obj{"version": 3}, 409, "invalid_transition")

	// Supplier parts without sku can always be activated.
	n1 := e.spart(part, shop, obj{"url": "https://s.example/1"})
	n2 := e.spart(part, shop, obj{"url": "https://s.example/1"})
	e.ok(200, "POST", path("/supplier-parts", n1)+"/deactivate", obj{"version": 1})
	e.ok(200, "POST", path("/supplier-parts", n1)+"/activate", obj{"version": 2})
	_ = n2

	if got := e.auditOf("supplier_part", old); !reflect.DeepEqual(got, []string{"create", "deactivate", "activate"}) {
		t.Errorf("audit actions: %v", got)
	}
	evs := e.audit(bson.D{{Key: "objectType", Value: "supplier_part"}, {Key: "objectId", Value: old["id"]}, {Key: "action", Value: "activate"}})
	if ch := byField(evs[0].Changes); len(ch) != 1 || ch["status"].From != "inactive" || ch["status"].To != "active" {
		t.Errorf("activate event: %+v", evs[0])
	}
}

// A real supplier part, created through the API, blocks a part unit change
// that would make its packUnit incompatible.
func TestSupplierPartBlocksIncompatiblePartUnitChange(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	shop := e.company("Shop", false, true)
	sp := e.spart(part, shop, obj{"sku": "C-1", "packUnit": "m"})

	d := e.expectErr("PATCH", partPath(part), obj{"version": 1, "unit": "kg"}, 409, "blocked_by_dependency")
	if blockerCounts(t, d)["supplier_part"] != 1 {
		t.Errorf("details: %v", d)
	}
	e.expectErr("PATCH", partPath(part), obj{"version": 1, "unit": nil}, 409, "blocked_by_dependency")
	// An inactive supplier part still counts.
	e.ok(200, "POST", path("/supplier-parts", sp)+"/deactivate", obj{"version": 1})
	e.expectErr("PATCH", partPath(part), obj{"version": 1, "unit": "kg"}, 409, "blocked_by_dependency")
	// A compatible unit is fine; the pack unit stays valid.
	p := e.ok(200, "PATCH", partPath(part), obj{"version": 1, "unit": "cm"})
	if p["unit"] != "cm" {
		t.Errorf("unit: %v", p)
	}
	// A supplier part without packUnit never blocks.
	free := e.newPart("free", cat, obj{"unit": "m"})
	e.spart(free, shop, obj{"sku": "F-1"})
	e.ok(200, "PATCH", partPath(free), obj{"version": 1, "unit": "kg"})
}

func TestSourcingWritesNeedMaintainer(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	both := e.company("Both", true, true)
	mp := e.mpart(part, both, "M", nil)
	sp := e.spart(part, both, obj{"sku": "S"})
	for _, tc := range []struct {
		method, path string
		body         obj
	}{
		{"POST", "/companies", obj{"name": "X", "isSupplier": true}},
		{"PATCH", path("/companies", both), obj{"version": 1, "name": "Y"}},
		{"POST", partPath(part) + "/manufacturer-parts", obj{"companyId": both["id"], "mpn": "N"}},
		{"PATCH", path("/manufacturer-parts", mp), obj{"version": 1, "mpn": "N"}},
		{"POST", path("/manufacturer-parts", mp) + "/deactivate", obj{"version": 1}},
		{"POST", path("/manufacturer-parts", mp) + "/activate", obj{"version": 1}},
		{"POST", partPath(part) + "/supplier-parts", obj{"companyId": both["id"], "sku": "T"}},
		{"PATCH", path("/supplier-parts", sp), obj{"version": 1, "sku": "T"}},
		{"POST", path("/supplier-parts", sp) + "/deactivate", obj{"version": 1}},
		{"POST", path("/supplier-parts", sp) + "/activate", obj{"version": 1}},
	} {
		code, body := e.call(tc.method, tc.path, "alice", tc.body)
		errBody(t, code, 403, "forbidden", body)
		if code, body := e.call(tc.method, tc.path, "", tc.body); code != 401 {
			t.Errorf("%s %s without token: %d %v", tc.method, tc.path, code, body)
		}
	}
	// Plain users can read everything.
	for _, p := range []string{
		"/companies", path("/companies", both), "/manufacturer-parts", path("/manufacturer-parts", mp),
		"/supplier-parts", path("/supplier-parts", sp), partPath(part) + "/manufacturer-parts", partPath(part) + "/supplier-parts",
	} {
		if code, body := e.call("GET", p, "alice", nil); code != 200 {
			t.Errorf("GET %s as user: %d %v", p, code, body)
		}
	}
	// Nothing changed.
	if got := e.ok(200, "GET", path("/manufacturer-parts", mp), nil); got["version"] != float64(1) || got["status"] != "active" {
		t.Errorf("mp changed: %v", got)
	}
}

func TestSourcingAuditEventsCarryActorAndObject(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	co := e.company("Co", true, true)
	mp := e.mpart(part, co, "M-1", nil)
	sp := e.spart(part, co, obj{"sku": "S-1"})
	check := func(objType string, o obj) {
		evs := e.audit(bson.D{{Key: "objectType", Value: objType}, {Key: "objectId", Value: o["id"]}})
		if len(evs) != 1 || evs[0].Action != "create" || evs[0].Actor.ID != "sub-bob" || evs[0].ImportID != nil {
			t.Errorf("%s events: %+v", objType, evs)
			return
		}
		ch := byField(evs[0].Changes)
		if ch["status"].To != nil && ch["status"].To != "active" {
			t.Errorf("%s status change: %v", objType, ch["status"])
		}
		if _, ok := ch["version"]; ok {
			t.Errorf("%s: bookkeeping in changes", objType)
		}
	}
	check("company", co)
	check("manufacturer_part", mp)
	check("supplier_part", sp)
	evs := e.audit(bson.D{{Key: "objectType", Value: "supplier_part"}})
	if ch := byField(evs[0].Changes); ch["sku"].To != "S-1" || ch["sku"].From != nil || ch["packQuantity"].To != "1" || ch["partId"].To != part["id"] {
		t.Errorf("create changes: %v", ch)
	}
}
