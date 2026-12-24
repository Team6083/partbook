package api_test

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// Tests of POST /parts/{id}/manufacturer-parts with supplierPart.

type pairData struct {
	e        *env
	part, co obj
	url      string // of the create
}

// newPair has a part with the unit "m" and a company with both roles.
func newPair(t *testing.T) pairData {
	t.Helper()
	e := newEnv(t)
	part := e.newPart("p", e.category("c", nil), obj{"unit": "m"})
	return pairData{e: e, part: part, co: e.company("co", true, true), url: partPath(part) + "/manufacturer-parts"}
}

func (d pairData) body(mpn string, sp any) obj {
	return obj{"companyId": d.co["id"], "mpn": mpn, "supplierPart": sp}
}

// fails posts body, expects the error and requires that no document of the
// database changed (no record, audit event or version).
func (d pairData) fails(body obj, status int, code string) obj {
	d.e.t.Helper()
	before := d.e.dump()
	details := d.e.expectErr("POST", d.url, body, status, code)
	d.e.requireSame(before)
	return details
}

// errorFields is details.fields as field to code; a field listed twice fails.
func errorFields(t *testing.T, details obj) map[string]string {
	t.Helper()
	out := fieldCodes(details)
	if list, _ := details["fields"].([]any); len(list) != len(out) {
		t.Errorf("fields listed twice: %v", list)
	}
	return out
}

func TestCreatePair(t *testing.T) {
	d := newPair(t)
	e := d.e
	code, created, h := e.callFull("POST", d.url, "bob", d.body("am-1234", obj{"sku": "am-1234", "url": "https://shop.example/1"}), nil)
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	sp, _ := created["supplierPart"].(obj)
	if sp == nil {
		t.Fatalf("no supplierPart: %v", created)
	}
	delete(created, "supplierPart")
	if h.Get("Location") != "/api/v1"+path("/manufacturer-parts", created) {
		t.Errorf("Location %q", h.Get("Location"))
	}
	code, got, gh := e.callFull("GET", path("/manufacturer-parts", created), "alice", nil, nil)
	if code != 200 || gh.Get("ETag") != h.Get("ETag") || !reflect.DeepEqual(got, created) {
		t.Errorf("manufacturer part: %d %v %v\nGET %v\ncreated %v", code, gh.Get("ETag"), h.Get("ETag"), got, created)
	}
	if got := e.ok(200, "GET", path("/supplier-parts", sp), nil); !reflect.DeepEqual(got, sp) {
		t.Errorf("supplier part:\nGET %v\ncreated %v", got, sp)
	}
	want := obj{
		"partId": d.part["id"], "companyId": d.co["id"], "manufacturerPartId": created["id"], "sku": "am-1234",
		"url": "https://shop.example/1", "packQuantity": "1", "packUnit": nil, "description": "", "status": "active", "version": float64(1),
	}
	for k, v := range want {
		if !reflect.DeepEqual(sp[k], v) {
			t.Errorf("supplierPart.%s = %#v, want %#v", k, sp[k], v)
		}
	}
	if created["url"] != nil || created["description"] != "" {
		t.Errorf("manufacturer part took values of the supplier part: %v", created)
	}
	for objType, o := range map[string]obj{"manufacturer_part": created, "supplier_part": sp} {
		if got := e.auditOf(objType, o); !reflect.DeepEqual(got, []string{"create"}) {
			t.Errorf("%s audit: %v", objType, got)
		}
	}
	ev := e.audit(bson.D{{Key: "objectId", Value: sp["id"]}})[0]
	if byField(ev.Changes)["manufacturerPartId"].To != created["id"] {
		t.Errorf("audit changes: %v", ev.Changes)
	}

	// Given values; sku is not taken from the mpn.
	full := e.ok(201, "POST", d.url, obj{"companyId": d.co["id"], "mpn": "m2", "url": "https://maker.example/2", "description": "maker",
		"supplierPart": obj{"url": "https://shop.example/2", "packQuantity": "2 1/2", "packUnit": "mm", "description": "shop"}})
	sp2 := full["supplierPart"].(obj)
	if full["url"] != "https://maker.example/2" || full["description"] != "maker" || sp2["sku"] != nil ||
		sp2["packQuantity"] != "2 1/2" || sp2["packUnit"] != "mm" || sp2["description"] != "shop" || sp2["manufacturerPartId"] != full["id"] {
		t.Errorf("given values: %v", full)
	}
}

func TestCreatePairNotRequested(t *testing.T) {
	d := newPair(t)
	e := d.e
	only := e.company("maker only", true, false)
	for _, body := range []obj{
		{"companyId": only["id"], "mpn": "absent"},
		{"companyId": only["id"], "mpn": "null", "supplierPart": nil},
	} {
		events := e.count(store.AuditEvents)
		created := e.ok(201, "POST", d.url, body)
		if _, ok := created["supplierPart"]; ok {
			t.Errorf("supplierPart in %v", created)
		}
		if got := e.ok(200, "GET", path("/manufacturer-parts", created), nil); !reflect.DeepEqual(got, created) {
			t.Errorf("GET %v, created %v", got, created)
		}
		if e.count(store.SupplierParts) != 0 || e.count(store.AuditEvents) != events+1 {
			t.Error("more than the manufacturer part was written")
		}
	}
}

func TestCreatePairWritesAllOrNothing(t *testing.T) {
	d := newPair(t)
	e := d.e
	taken := e.spart(d.part, d.co, obj{"sku": "taken"})
	mp := e.mpart(d.part, d.co, "taken-mpn", nil)

	dup := d.fails(d.body("new", obj{"sku": "TAKEN"}), 409, "duplicate")
	if got := errorFields(t, dup); !reflect.DeepEqual(got, map[string]string{"companyId": "duplicate", "supplierPart.sku": "duplicate"}) {
		t.Errorf("duplicate sku: %v", dup)
	}
	for _, sku := range []string{"free", "taken"} { // only the mpn is reported when both collide
		dup = d.fails(d.body("TAKEN-MPN", obj{"sku": sku}), 409, "duplicate")
		if got := errorFields(t, dup); !reflect.DeepEqual(got, map[string]string{"companyId": "duplicate", "mpn": "duplicate"}) {
			t.Errorf("duplicate mpn, sku %s: %v", sku, dup)
		}
	}
	for unit, code := range map[string]string{"kg": "incompatible_unit", "furlong": "unknown_unit"} {
		details := d.fails(d.body("new", obj{"sku": "free", "packUnit": unit}), 400, code)
		if got := errorFields(t, details); !reflect.DeepEqual(got, map[string]string{"supplierPart.packUnit": "invalid"}) {
			t.Errorf("%s: %v", unit, details)
		}
		if code == "unknown_unit" && details["unit"] != "furlong" {
			t.Errorf("unit detail: %v", details)
		}
	}
	for _, tc := range []struct {
		company any
		code    string
		message string
	}{
		{e.company("maker only", true, false)["id"], "invalid", "the company is not a supplier"},
		{e.company("shop only", false, true)["id"], "invalid", "the company is not a manufacturer"},
		{bson.NewObjectID().Hex(), "not_found", "no such company"},
	} {
		body := d.body("new", obj{"sku": "free"})
		body["companyId"] = tc.company
		details := d.fails(body, 400, "invalid_request")
		want := []any{obj{"field": "companyId", "code": tc.code, "message": tc.message}}
		if !reflect.DeepEqual(details["fields"], want) {
			t.Errorf("company: %v, want %v", details["fields"], want)
		}
	}

	// The same request succeeds once the cause is gone.
	body := d.body("taken-mpn", obj{"sku": "taken", "packUnit": "kg"})
	d.fails(body, 400, "incompatible_unit")
	body["supplierPart"].(obj)["packUnit"] = "cm"
	d.fails(body, 409, "duplicate")
	e.ok(200, "POST", path("/manufacturer-parts", mp)+"/deactivate", obj{"version": 1})
	d.fails(body, 409, "duplicate")
	e.ok(200, "POST", path("/supplier-parts", taken)+"/deactivate", obj{"version": 1})
	e.ok(201, "POST", d.url, body) // an inactive duplicate does not count

	co := e.company("later", true, false)
	body = obj{"companyId": co["id"], "mpn": "later", "supplierPart": obj{"sku": "later"}}
	d.fails(body, 400, "invalid_request")
	e.ok(200, "PATCH", path("/companies", co), obj{"version": 1, "isSupplier": true})
	e.ok(201, "POST", d.url, body)
}

func TestCreatePairValidation(t *testing.T) {
	d := newPair(t)
	e := d.e
	cases := []struct {
		name   string
		body   obj
		fields map[string]string
	}{
		{"both records", obj{"companyId": "nope", "mpn": "", "url": "ftp://x.example",
			"supplierPart": obj{"sku": " s", "url": "x", "packQuantity": "0", "packUnit": "", "description": string(make([]byte, 2001))}},
			map[string]string{"companyId": "invalid", "mpn": "required", "url": "invalid", "supplierPart.sku": "surrounding_whitespace",
				"supplierPart.url": "invalid", "supplierPart.packQuantity": "out_of_range", "supplierPart.packUnit": "invalid",
				"supplierPart.description": "too_long"}},
		{"no company", obj{"mpn": "m", "supplierPart": obj{"sku": "s"}}, map[string]string{"companyId": "required"}},
		{"neither sku nor url", d.body("m", obj{}), map[string]string{"supplierPart.sku": "required", "supplierPart.url": "required"}},
		{"only the manufacturer part, with an unknown unit", d.body("", obj{"sku": "s", "packUnit": "furlong"}), map[string]string{"mpn": "required"}},
		{"field errors over unknown unit", d.body("m", obj{"packUnit": "furlong"}), map[string]string{"supplierPart.sku": "required", "supplierPart.url": "required"}},
		{"nested companyId", d.body("m", obj{"sku": "s", "companyId": d.co["id"]}), map[string]string{"supplierPart.companyId": "unknown_field"}},
		{"nested manufacturerPartId", d.body("m", obj{"sku": "s", "manufacturerPartId": nil}), map[string]string{"supplierPart.manufacturerPartId": "unknown_field"}},
		{"nested unknown", d.body("m", obj{"sku": "s", "bogus": 1}), map[string]string{"supplierPart.bogus": "unknown_field"}},
	}
	for _, tc := range cases {
		details := d.fails(tc.body, 400, "invalid_request")
		if got := errorFields(t, details); !reflect.DeepEqual(got, tc.fields) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.fields)
		}
	}
	for _, sp := range []any{"s", []any{}, 1, obj{"sku": 1}, obj{"sku": "s", "packQuantity": 2}} {
		d.fails(d.body("m", sp), 400, "invalid_request")
	}

	// Without a unit on the part, packUnit must be null.
	bare := e.newPart("bare", e.category("c2", nil), nil)
	details := e.expectErr("POST", partPath(bare)+"/manufacturer-parts", d.body("m", obj{"sku": "s", "packUnit": "m"}), 400, "incompatible_unit")
	if got := errorFields(t, details); !reflect.DeepEqual(got, map[string]string{"supplierPart.packUnit": "invalid"}) {
		t.Errorf("part without unit: %v", details)
	}

	// The errors of the single creates are unchanged.
	details = e.expectErr("POST", partPath(d.part)+"/supplier-parts", obj{"companyId": d.co["id"], "sku": "s", "packUnit": "kg"}, 400, "incompatible_unit")
	if len(details) != 0 {
		t.Errorf("supplier part create: %v", details)
	}

	body := d.body("m", obj{"sku": "s"})
	for _, id := range []string{bson.NewObjectID().Hex(), "zzz"} {
		e.expectErr("POST", "/parts/"+id+"/manufacturer-parts", body, 404, "not_found")
	}
	before := e.dump()
	code, out := e.call("POST", d.url, "alice", body)
	errBody(t, code, 403, "forbidden", out)
	e.requireSame(before)
}

func TestConcurrentCreatePair(t *testing.T) {
	d := newPair(t)
	e := d.e
	for round := range 3 {
		mpn := string(rune('a' + round))
		body := d.body(mpn, obj{"sku": mpn})
		const n = 6
		done := make(chan int, n)
		for range n {
			go func() {
				code, _ := e.callQuiet("POST", d.url, body)
				done <- code
			}()
		}
		got := map[int]int{}
		for range n {
			got[<-done]++
		}
		if !reflect.DeepEqual(got, map[int]int{201: 1, 409: n - 1}) {
			t.Fatalf("round %d: statuses %v", round, got)
		}
		if m, s := e.count(store.ManufacturerParts), e.count(store.SupplierParts); m != int64(round+1) || s != m {
			t.Fatalf("round %d: %d manufacturer and %d supplier parts", round, m, s)
		}
	}
}

func TestImportRejectsSupplierPart(t *testing.T) {
	d := newPair(t)
	before := d.e.dump()
	details := d.e.impFail(obj{"manufacturerParts": []any{
		obj{"partId": d.part["id"], "companyId": d.co["id"], "mpn": "m", "supplierPart": obj{"sku": "s"}},
	}})
	item := details["items"].([]any)[0].(obj)
	errs, _ := item["errors"].([]any)
	if len(errs) != 1 || errs[0].(obj)["field"] != "supplierPart" || errs[0].(obj)["details"].(obj)["fieldCode"] != "unknown_field" {
		t.Errorf("import item: %v", item)
	}
	d.e.requireSame(before)
}
