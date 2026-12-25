package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// includeData has a template with three variants, one of them inactive, with
// manufacturer and supplier parts.
type includeData struct {
	e                              *env
	length, maker, other, shop     obj
	root, alpha, bravo, gone       obj
	mpZ, mpA, mpA2, mpOff, mpBravo obj
}

func newIncludeData(t *testing.T) includeData {
	t.Helper()
	e := newEnv(t)
	d := includeData{e: e}
	cat := e.category("c", nil)
	d.length = e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	d.maker = e.company("Maker", true, false)
	d.other = e.company("Other maker", true, false)
	d.shop = e.company("Shop", false, true)
	e.bind(cat, binding(d.length, false))
	d.root = e.tmplPart("root", cat, d.length)
	variant := func(name, value string) obj {
		return e.newPart(name, cat, obj{"variantOfId": d.root["id"],
			"parameters": []obj{{"templateId": d.length["id"], "value": value, "unit": "mm"}}})
	}
	d.alpha, d.bravo, d.gone = variant("alpha", "2"), variant("bravo", "1"), variant("charlie", "3")
	d.mpZ = e.mpart(d.alpha, d.maker, "z-1", nil)
	d.mpA = e.mpart(d.alpha, d.maker, "A-1", nil)
	d.mpA2 = e.mpart(d.alpha, d.other, "a-1", nil) // ties with A-1, so by id
	d.mpOff = e.mpart(d.alpha, d.maker, "off-1", nil)
	e.ok(200, "POST", "/manufacturer-parts/"+idOf(d.mpOff)+"/deactivate", obj{"version": 1})
	d.mpBravo = e.mpart(d.bravo, d.other, "b-1", nil)
	e.spart(d.alpha, d.shop, obj{"sku": "S-1"})
	e.spart(d.bravo, d.shop, obj{"sku": "S-2"})
	e.spart(d.gone, d.shop, obj{"sku": "S-3"})
	e.setStatus(d.gone, "inactive")
	return d
}

func summary(mp, company obj) any {
	return obj{"id": mp["id"], "mpn": mp["mpn"], "company": obj{"id": company["id"], "name": company["name"]}}
}

// itemsBy maps field of the items of a page to the item.
func itemsBy(page obj, field string) map[string]obj {
	out := map[string]obj{}
	for _, it := range page["items"].([]any) {
		out[it.(obj)[field].(string)] = it.(obj)
	}
	return out
}

func TestIncludeManufacturerParts(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	want := map[string]any{
		"alpha": []any{summary(d.mpA, d.maker), summary(d.mpA2, d.other), summary(d.mpZ, d.maker)},
		"bravo": []any{summary(d.mpBravo, d.other)},
		"root":  []any{},
	}
	for _, path := range []string{"/parts?", partPath(d.root) + "/variants?"} {
		for _, inc := range []string{"include=manufacturerParts", "include=manufacturerParts,manufacturerParts"} {
			items := itemsBy(e.ok(200, "GET", path+inc, nil), "name")
			if len(items) < 2 {
				t.Fatalf("%s: %v", path, items)
			}
			for name, it := range items {
				if !reflect.DeepEqual(it["manufacturerParts"], want[name]) {
					t.Errorf("%s%s %s: %v, want %v", path, inc, name, it["manufacturerParts"], want[name])
				}
			}
		}
		for _, inc := range []string{"", "include="} {
			for name, it := range itemsBy(e.ok(200, "GET", path+inc, nil), "name") {
				if _, ok := it["manufacturerParts"]; ok {
					t.Errorf("%s%s %s: has manufacturerParts", path, inc, name)
				}
			}
		}
	}
	// The same order as the part's own list.
	own := itemKeys(e.ok(200, "GET", partPath(d.alpha)+"/manufacturer-parts", nil), "id")
	if want := []any{d.mpA["id"], d.mpA2["id"], d.mpZ["id"]}; !reflect.DeepEqual(own, want) {
		t.Errorf("own list: %v, want %v", own, want)
	}
}

func TestIncludePart(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	parts := map[any]obj{}
	for _, p := range []obj{d.alpha, d.bravo, d.gone} {
		status := "active"
		if idOf(p) == idOf(d.gone) {
			status = "inactive"
		}
		parts[p["id"]] = obj{"id": p["id"], "name": p["name"], "status": status}
	}
	for path, n := range map[string]int{"/manufacturer-parts?status=all&": 5, "/supplier-parts?": 3} {
		page := e.ok(200, "GET", path+"include=part,part", nil)
		if got := len(page["items"].([]any)); got != n {
			t.Fatalf("%s: %d items", path, got)
		}
		for _, it := range itemsBy(page, "id") {
			if !reflect.DeepEqual(it["part"], parts[it["partId"]]) {
				t.Errorf("%s: part %v, want %v", path, it["part"], parts[it["partId"]])
			}
		}
		for _, inc := range []string{"", "include="} {
			for _, it := range itemsBy(e.ok(200, "GET", path+inc, nil), "id") {
				if _, ok := it["part"]; ok {
					t.Errorf("%s%s: has part", path, inc)
				}
			}
		}
	}
}

// pages walks path one item at a time and returns every page.
func (e *env) pages(path string) []obj {
	e.t.Helper()
	var out []obj
	for cursor := ""; ; {
		u := path + "&limit=1"
		if cursor != "" {
			u += "&cursor=" + cursor
		}
		page := e.ok(200, "GET", u, nil)
		out = append(out, page)
		cursor, _ = page["nextCursor"].(string)
		if cursor == "" || len(out) > 20 {
			return out
		}
	}
}

func TestIncludeKeepsItemsAndCursors(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	length := idOf(d.length)
	for include, paths := range map[string][]string{
		"manufacturerParts": {
			"/parts?q=1", "/parts?status=all&sort=param." + length, "/parts?sort=-updatedAt",
			"/parts?param." + length + ".min=2mm&status=all", partPath(d.root) + "/variants?status=all",
		},
		"part": {
			"/manufacturer-parts?status=all", "/manufacturer-parts?companyId=" + idOf(d.maker), "/manufacturer-parts?mpn=a-1",
			"/supplier-parts?companyId=" + idOf(d.shop), "/supplier-parts?sku=s-2",
		},
	} {
		for _, path := range paths {
			plain, with := e.pages(path), e.pages(path+"&include="+include)
			for _, page := range with {
				for _, it := range page["items"].([]any) {
					key := include
					if _, ok := it.(obj)[key]; !ok {
						t.Errorf("%s: no %s", path, key)
					}
					delete(it.(obj), key)
				}
			}
			if !reflect.DeepEqual(plain, with) {
				t.Errorf("%s: include changes the pages: %v, want %v", path, with, plain)
			}
		}
	}
}

func TestIncludeValidation(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	for path, allowed := range map[string]string{
		"/parts": "manufacturerParts", partPath(d.root) + "/variants": "manufacturerParts",
		"/manufacturer-parts": "part", "/supplier-parts": "part",
	} {
		for _, inc := range []string{"nope", ",", allowed + ",", allowed + ",nope"} {
			details := e.expectErr("GET", path+"?include="+inc, nil, 400, "invalid_request")
			if got := fieldCodes(details); !reflect.DeepEqual(got, map[string]string{"include": "invalid"}) {
				t.Errorf("%s include=%s: %v", path, inc, got)
			}
			if msg := details["fields"].([]any)[0].(obj)["message"]; msg != "allowed values: "+allowed {
				t.Errorf("%s: message %q", path, msg)
			}
		}
		details := e.expectErr("GET", path+"?include=nope&status=nope", nil, 400, "invalid_request")
		if got := fieldCodes(details); !reflect.DeepEqual(got, map[string]string{"include": "invalid", "status": "invalid"}) {
			t.Errorf("%s: %v", path, got)
		}
	}
}

func TestIncludeIgnoredOutsideLists(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	for _, path := range []string{
		partPath(d.alpha), "/manufacturer-parts/" + idOf(d.mpA),
		partPath(d.alpha) + "/manufacturer-parts", partPath(d.alpha) + "/supplier-parts",
	} {
		want := e.ok(200, "GET", path, nil)
		for _, inc := range []string{"manufacturerParts", "part", "nope"} {
			if got := e.ok(200, "GET", path+"?include="+inc, nil); !reflect.DeepEqual(got, want) {
				t.Errorf("%s?include=%s: %v, want %v", path, inc, got, want)
			}
		}
	}
}

// The spec allows the included properties on list items only.
func TestIncludeSpecIsListOnly(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	for path, extra := range map[string]string{
		partPath(d.alpha):                      "manufacturerParts",
		"/manufacturer-parts/" + idOf(d.mpA):   "part",
		"/parts?include=manufacturerParts":     "surprise",
		"/manufacturer-parts?include=part":     "surprise",
		"/supplier-parts?include=part&sku=s-1": "surprise",
	} {
		body := e.ok(200, "GET", path, nil)
		target := body
		if items, ok := body["items"].([]any); ok {
			target = items[0].(obj)
		}
		target[extra] = obj{"id": d.alpha["id"], "name": "x", "status": "active"}
		if extra == "manufacturerParts" {
			target[extra] = []any{}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		for _, h := range []string{"X-App-Version", "X-App-Commit", "X-Request-ID", "X-Content-Type-Options", "ETag"} {
			rec.Header().Set(h, `"1"`)
		}
		rec.Header().Set("X-Content-Type-Options", "nosniff")
		rec.WriteHeader(200)
		_, _ = rec.Write(raw)
		ft := &fakeTB{TB: t}
		func() {
			defer func() { _ = recover() }()
			e.spec.AssertResponse(ft, httptest.NewRequest("GET", "/api/v1"+path, nil), rec)
		}()
		if !ft.failed {
			t.Errorf("%s: the spec accepts %q", path, extra)
		}
	}
}

// queries runs a GET and counts the finds it made per collection.
func (e *env) queries(path string) map[string]int {
	e.t.Helper()
	ctx := context.Background()
	db := e.st.DB
	// The profiler is off here, which dropping its collection requires.
	if err := db.Collection("system.profile").Drop(ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: 2}}).Err(); err != nil {
		e.t.Fatal(err)
	}
	e.ok(200, "GET", path, nil)
	if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: 0}}).Err(); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]int{}
	for _, coll := range []string{store.Parts, store.ManufacturerParts, store.Companies} {
		n, err := db.Collection("system.profile").CountDocuments(ctx,
			bson.D{{Key: "op", Value: "query"}, {Key: "ns", Value: db.Name() + "." + coll}})
		if err != nil {
			e.t.Fatal(err)
		}
		if n > 0 {
			out[coll] = int(n)
		}
	}
	return out
}

func TestIncludeQueryCount(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	for path, extra := range map[string]map[string]int{
		"/parts?include=manufacturerParts":                                   {store.ManufacturerParts: 1, store.Companies: 1},
		partPath(d.root) + "/variants?include=manufacturerParts":             {store.ManufacturerParts: 1, store.Companies: 1},
		"/parts?q=root&include=manufacturerParts":                            {store.ManufacturerParts: 1}, // none to name
		"/parts?q=nothing&include=manufacturerParts":                         {},
		"/manufacturer-parts?include=part":                                   {store.Parts: 1},
		"/supplier-parts?include=part":                                       {store.Parts: 1},
		"/supplier-parts?include=part&sku=nothing":                           {},
		"/parts?sort=param." + idOf(d.length) + "&include=manufacturerParts": {store.ManufacturerParts: 1, store.Companies: 1},
	} {
		plain := e.queries(withoutInclude(path))
		for coll, n := range extra {
			plain[coll] += n
		}
		if got := e.queries(path); !reflect.DeepEqual(got, plain) {
			t.Errorf("%s: queries %v, want %v", path, got, plain)
		}
	}
	// Without include nothing but the list itself is read.
	for _, path := range []string{"/manufacturer-parts", "/supplier-parts"} {
		if got := e.queries(path); got[store.Parts] != 0 || got[store.Companies] != 0 {
			t.Errorf("%s: queries %v", path, got)
		}
	}
	if got := e.queries("/parts"); got[store.ManufacturerParts] != 0 || got[store.Companies] != 0 {
		t.Errorf("/parts: queries %v", got)
	}
}

func withoutInclude(path string) string {
	u, _ := url.Parse(path)
	q := u.Query()
	q.Del("include")
	u.RawQuery = q.Encode()
	return u.String()
}

// References deleted between the queries of one request, imitated by removing
// documents behind the API's back.
func TestIncludeVanishedReferences(t *testing.T) {
	d := newIncludeData(t)
	e := d.e
	remove := func(coll string, o obj) {
		oid, _ := bson.ObjectIDFromHex(idOf(o))
		if _, err := e.st.DB.Collection(coll).DeleteOne(context.Background(), bson.D{{Key: "_id", Value: oid}}); err != nil {
			t.Fatal(err)
		}
	}
	remove(store.Companies, d.other)
	items := itemsBy(e.list("?include=manufacturerParts"), "name")
	if got, want := items["alpha"]["manufacturerParts"], []any{summary(d.mpA, d.maker), summary(d.mpZ, d.maker)}; !reflect.DeepEqual(got, want) {
		t.Errorf("alpha: %v, want %v", got, want)
	}
	if got := items["bravo"]["manufacturerParts"]; !reflect.DeepEqual(got, []any{}) {
		t.Errorf("bravo: %v", got)
	}

	remove(store.Parts, d.alpha)
	page := e.ok(200, "GET", "/supplier-parts?include=part&limit=1", nil) // S-1 is alpha's
	if len(page["items"].([]any)) != 0 || page["nextCursor"] == nil {
		t.Fatalf("page of the deleted part: %v", page)
	}
	next := e.ok(200, "GET", "/supplier-parts?include=part&cursor="+page["nextCursor"].(string), nil)
	if got := itemKeys(next, "sku"); !reflect.DeepEqual(got, []any{"S-2", "S-3"}) {
		t.Errorf("next page: %v", got)
	}
	if got := itemKeys(e.ok(200, "GET", "/manufacturer-parts?include=part", nil), "mpn"); !reflect.DeepEqual(got, []any{"b-1"}) {
		t.Errorf("manufacturer parts: %v", got)
	}
}
