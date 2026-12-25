package api_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// A create answers with the Location of the new resource, which reads back
// the same object with the same ETag.
func TestCreateLocation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	co := e.company("co", true, true)
	for _, c := range []struct {
		path, collection string
		body             obj
	}{
		{"/categories", "/categories", obj{"name": "x"}},
		{"/parameter-templates", "/parameter-templates", obj{"name": "t", "type": "text"}},
		{"/parts", "/parts", obj{"name": "x", "categoryId": cat["id"]}},
		{"/companies", "/companies", obj{"name": "x", "isSupplier": true}},
		{partPath(part) + "/manufacturer-parts", "/manufacturer-parts", obj{"companyId": co["id"], "mpn": "m"}},
		{partPath(part) + "/supplier-parts", "/supplier-parts", obj{"companyId": co["id"], "sku": "s"}},
	} {
		code, created, h := e.callFull("POST", c.path, "bob", c.body, nil)
		if code != 201 {
			t.Fatalf("POST %s: %d %v", c.path, code, created)
		}
		loc := h.Get("Location")
		if loc != "/api/v1"+path(c.collection, created) {
			t.Errorf("POST %s: Location %q", c.path, loc)
		}
		code, got, gh := e.callFull("GET", strings.TrimPrefix(loc, "/api/v1"), "alice", nil, nil)
		if code != 200 || gh.Get("ETag") != h.Get("ETag") || got["id"] != created["id"] {
			t.Errorf("GET %s: %d %v %v", loc, code, gh, got)
		}
		// GET of a template adds usage.
		delete(got, "usage")
		if !reflect.DeepEqual(got, created) {
			t.Errorf("GET %s:\n got %v\nwant %v", loc, got, created)
		}
	}
}

// Every write that takes If-Match reads it before the body.
func TestIfMatchCheckedBeforeBody(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.template(obj{"name": "t", "type": "text"})
	part := e.newPart("p", cat, nil)
	co := e.company("co", true, true)
	mp := e.mpart(part, co, "m", nil)
	sp := e.spart(part, co, obj{"sku": "s"})
	for _, q := range []struct{ method, path string }{
		{"PATCH", path("/categories", cat)},
		{"PUT", path("/categories", cat) + "/parameters"},
		{"PATCH", path("/parameter-templates", tmpl)},
		{"PATCH", partPath(part)},
		{"PUT", paramPath(part, tmpl)},
		{"PATCH", path("/companies", co)},
		{"PATCH", path("/manufacturer-parts", mp)},
		{"PATCH", path("/supplier-parts", sp)},
	} {
		for _, body := range []string{`{`, `{"nope":1}`, ``} {
			code, out := e.callH(q.method, q.path, "bob", body, nil)
			errBody(t, code, 428, "if_match_required", out)
		}
	}
}

// A modification whose result equals the stored object answers 200 with the
// same ETag and records nothing, but still needs a current If-Match.
func TestNoChangeModification(t *testing.T) {
	check := func(t *testing.T, e *env, method, p string, body obj, etag string) {
		t.Helper()
		events := e.count(store.AuditEvents)
		code, out, h := e.callFull(method, p, "bob", body, map[string]string{"If-Match": etag})
		if code != 200 || h.Get("ETag") != etag {
			t.Errorf("%s %s: %d %v %v", method, p, code, h.Get("ETag"), out)
		}
		code, out = e.callH(method, p, "bob", body, map[string]string{"If-Match": `"99"`})
		errBody(t, code, 412, "version_conflict", out)
		if n := e.count(store.AuditEvents); n != events {
			t.Errorf("%s %s: %d events written", method, p, n-events)
		}
	}
	same := map[string]string{
		"category": "name", "template": "name", "part": "name", "company": "name",
		"manufacturer part": "mpn", "supplier part": "sku",
	}
	for _, r := range versionedResources() {
		t.Run(r.name, func(t *testing.T) {
			e := newEnv(t)
			o := r.create(e)
			field := same[r.name]
			check(t, e, "PATCH", path(r.prefix, o), obj{field: o[field]}, `"1"`)
			check(t, e, "PATCH", path(r.prefix, o), obj{}, `"1"`)
		})
	}
	t.Run("parameter value and bindings", func(t *testing.T) {
		e := newEnv(t)
		cat := e.category("c", nil)
		tmpl := e.template(obj{"name": "t", "type": "text"})
		part := e.newPart("p", cat, nil)
		e.ok(200, "PUT", paramPath(part, tmpl), obj{"version": 1, "value": "red"})
		check(t, e, "PUT", paramPath(part, tmpl), obj{"value": "red"}, `"2"`)
		bindings := []obj{binding(tmpl, true)}
		e.ok(200, "PUT", path("/categories", cat)+"/parameters", obj{"version": 1, "parameters": bindings})
		check(t, e, "PUT", path("/categories", cat)+"/parameters", obj{"parameters": bindings}, `"2"`)
	})
}

// A value of the wrong JSON type is named like any other invalid field, and
// no Go type name reaches the client.
func TestWrongType(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	for _, tc := range []struct {
		method, path   string
		body           obj
		field, message string
	}{
		{"POST", "/parts", obj{"name": 1, "categoryId": cat["id"]}, "name", "must be a string"},
		{"POST", "/parts", obj{"name": "n", "categoryId": cat["id"], "parameters": []any{obj{"templateId": "x", "value": 5}}},
			"parameters.value", "must be a string"},
		{"PATCH", partPath(part), obj{"isVirtual": "yes"}, "isVirtual", "must be true or false"},
		{"POST", "/companies", obj{"name": "n", "isSupplier": true, "aliases": "a"}, "aliases", "must be a list"},
		{"POST", "/imports", obj{"parts": obj{}}, "parts", "must be a list"},
		{"POST", "/external-sources/repo/preview", obj{"parts": []any{obj{"supplierParts": []any{obj{"packQuantity": 2}}}}},
			"parts.supplierParts.packQuantity", "must be a string"},
	} {
		token, headers := "carol", map[string]string{}
		if strings.HasPrefix(tc.path, "/external-sources/") {
			token = "pat" // may run external sources
		}
		if tc.method == "PATCH" {
			headers["If-Match"] = `"1"`
		}
		code, out := e.callH(tc.method, tc.path, token, tc.body, headers)
		d := errBody(t, code, 400, "invalid_request", out)
		want := []any{obj{"field": tc.field, "code": "invalid", "message": tc.message}}
		if !reflect.DeepEqual(d["fields"], want) {
			t.Errorf("%s %s: %v, want %v", tc.method, tc.path, out, want)
		}
	}
}

func TestUnknownFields(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	d := e.expectErr("POST", "/parts", obj{
		"name": "p", "categoryId": cat["id"], "color": "red",
		"parameters": []any{obj{"templateId": "x", "value": "1"}, obj{"foo": 1}},
	}, 400, "invalid_request")
	want := map[string]string{"color": "unknown_field", "parameters[1].foo": "unknown_field"}
	if got := fieldCodes(d); !reflect.DeepEqual(got, want) {
		t.Errorf("fields %v", got)
	}

	rep := e.impOK("true", obj{"parts": []any{obj{
		"name": "p", "categoryId": cat["id"], "status": "active", "parameters": []any{obj{"bogus": 1}},
	}}})
	errs := rep["items"].([]any)[0].(obj)["errors"].([]any)
	var fields []string
	for _, x := range errs {
		m := x.(obj)
		if m["code"] != "invalid_request" || m["details"].(obj)["fieldCode"] != "unknown_field" {
			t.Errorf("item error %v", m)
		}
		fields = append(fields, m["field"].(string))
	}
	if !reflect.DeepEqual(fields, []string{"parameters[0].bogus", "status"}) && !reflect.DeepEqual(fields, []string{"status", "parameters[0].bogus"}) {
		t.Errorf("item error fields %v", fields)
	}
}

func TestOutOfRange(t *testing.T) {
	e := newEnv(t)
	d := e.expectErr("GET", "/parts?limit=0", nil, 400, "invalid_request")
	if fieldCodes(d)["limit"] != "out_of_range" {
		t.Errorf("limit 0: %v", d)
	}
	d = e.expectErr("GET", "/audit-events?limit=x", nil, 400, "invalid_request")
	if fieldCodes(d)["limit"] != "invalid" {
		t.Errorf("limit x: %v", d)
	}
	rep := e.impOK("true", obj{"companies": []any{
		obj{"id": bson.NewObjectID().Hex(), "version": 0},
		obj{"id": bson.NewObjectID().Hex(), "version": 0, "bogus": 1},
	}})
	for i, it := range rep["items"].([]any) {
		found := false
		for _, x := range it.(obj)["errors"].([]any) {
			m := x.(obj)
			if m["field"] == "version" {
				found = m["code"] == "invalid_request" && m["details"].(obj)["fieldCode"] == "out_of_range"
			}
		}
		if !found {
			t.Errorf("item %d: %v", i, it)
		}
	}
}

// The body cap is 1 MiB except for imports.
func TestBodyLimits(t *testing.T) {
	e := newEnv(t)
	large := `{"name":"` + strings.Repeat("x", 1<<20) + `"}`
	code, out := e.callH("POST", "/categories", "bob", large, nil)
	errBody(t, code, 413, "payload_too_large", out)

	// An import may be larger than the default cap, up to 10 MiB.
	pad := strings.Repeat(" ", 2<<20)
	code, out = e.callH("POST", "/imports", "bob", "{"+pad+"}", nil)
	if code != 200 {
		t.Errorf("2 MiB import: %d %v", code, out)
	}
	code, out = e.callH("POST", "/imports", "bob", "{"+strings.Repeat(pad, 5)+"}", nil)
	errBody(t, code, 413, "payload_too_large", out)

	// A declared length over the cap is refused without reading, also for a
	// caller without a token; a chunked body is cut off while reading.
	body := &countingReader{r: strings.NewReader(large)}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/categories", body)
	req.ContentLength = int64(len(large))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 413 || body.n != 0 {
		t.Errorf("unauthenticated oversized: %d after reading %d bytes", rec.Code, body.n)
	}
	body = &countingReader{r: strings.NewReader(large)}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/categories", body)
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 401 || body.n != 0 {
		t.Errorf("unauthenticated chunked: %d after reading %d bytes", rec.Code, body.n)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/categories", io.NopCloser(strings.NewReader(large)))
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer bob")
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.spec.AssertResponse(t, req, rec)
	if rec.Code != 413 {
		t.Errorf("chunked: %d %s", rec.Code, rec.Body)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// sample returns the labels of the sample of the one blocker of details.
func sample(t *testing.T, details obj, objectType string, count int) []string {
	t.Helper()
	blockers := details["blockers"].([]any)
	if len(blockers) != 1 {
		t.Fatalf("blockers %v", blockers)
	}
	b := blockers[0].(obj)
	if b["objectType"] != objectType || b["count"] != float64(count) {
		t.Fatalf("blocker %v", b)
	}
	var labels []string
	for _, s := range b["sample"].([]any) {
		if s.(obj)["id"] == "" {
			t.Errorf("sample without id: %v", s)
		}
		labels = append(labels, s.(obj)["label"].(string))
	}
	return labels
}

func TestBlockerSamples(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	co := e.company("Shop", true, true)
	var skus []string
	for i := range 7 {
		sku := fmt.Sprintf("S-%d", i)
		e.spart(part, co, obj{"sku": sku, "packUnit": "m"})
		skus = append(skus, sku)
	}
	// The sample is the first five by id, for rows filtered by the database
	// and in Go alike.
	d := e.expectErr("PATCH", path("/companies", co), obj{"version": 1, "isSupplier": false}, 409, "blocked_by_dependency")
	if got := sample(t, d, "supplier_part", 7); !reflect.DeepEqual(got, skus[:5]) {
		t.Errorf("role removal sample %v", got)
	}
	d = e.expectErr("PATCH", partPath(part), obj{"version": 1, "unit": "kg"}, 409, "blocked_by_dependency")
	if got := sample(t, d, "supplier_part", 7); !reflect.DeepEqual(got, skus[:5]) {
		t.Errorf("unit change sample %v", got)
	}

	// A supplier part without sku is labelled by its url.
	mfr := e.company("Mfr", true, false)
	mp := e.mpart(part, mfr, "MPN-1", nil)
	e.spart(part, co, obj{"url": "https://example.com/x", "manufacturerPartId": mp["id"]})
	code, out := e.del(path("/manufacturer-parts", mp), 1)
	d = errBody(t, code, 409, "blocked_by_dependency", out)
	if got := sample(t, d, "supplier_part", 1); !reflect.DeepEqual(got, []string{"https://example.com/x"}) {
		t.Errorf("url label %v", got)
	}
	d = e.expectErr("PATCH", path("/companies", mfr), obj{"version": 1, "isManufacturer": false, "isSupplier": true}, 409, "blocked_by_dependency")
	if got := sample(t, d, "manufacturer_part", 1); !reflect.DeepEqual(got, []string{"MPN-1"}) {
		t.Errorf("mpn label %v", got)
	}
}

// A blocked modification inside an import lists the same blockers.
func TestImportBlockers(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("cable", cat, obj{"unit": "m"})
	co := e.company("Shop", false, true)
	e.spart(part, co, obj{"sku": "S-1", "packUnit": "m"})
	tmpl := e.template(obj{"name": "t", "type": "text"})
	e.ok(200, "PUT", paramPath(part, tmpl), obj{"version": 1, "value": "abc"})

	rep := e.impOK("true", obj{
		"parameterTemplates": []any{obj{"id": tmpl["id"], "version": 1, "type": "boolean"}},
		"companies":          []any{obj{"id": co["id"], "version": 1, "isSupplier": false, "isManufacturer": true}},
		"parts":              []any{obj{"id": part["id"], "version": 2, "unit": "kg"}},
	})
	want := []struct{ objectType, label string }{{"part", "cable"}, {"supplier_part", "S-1"}, {"supplier_part", "S-1"}}
	for i, it := range rep["items"].([]any) {
		errs := it.(obj)["errors"].([]any)
		if len(errs) != 1 || errs[0].(obj)["code"] != "blocked_by_dependency" {
			t.Fatalf("item %d: %v", i, errs)
		}
		if got := sample(t, errs[0].(obj)["details"].(obj), want[i].objectType, 1); !reflect.DeepEqual(got, []string{want[i].label}) {
			t.Errorf("item %d: %v", i, got)
		}
	}
}

// Events written by earlier versions hold changes as {field: {before,
// after}}: they read as the array form, and migrate rewrites them.
func TestLegacyAuditChanges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	coll := e.st.DB.Collection(store.AuditEvents)
	legacy := func(action string, changes bson.D) string {
		id := bson.NewObjectID()
		if _, err := coll.InsertOne(ctx, bson.D{
			{Key: "_id", Value: id}, {Key: "actor", Value: bson.D{{Key: "id", Value: "x"}, {Key: "name", Value: "X"}}},
			{Key: "action", Value: action}, {Key: "objectType", Value: "part"}, {Key: "objectId", Value: id.Hex()},
			{Key: "at", Value: store.Now()}, {Key: "changes", Value: changes}, {Key: "importId", Value: nil},
		}); err != nil {
			t.Fatal(err)
		}
		return id.Hex()
	}
	side := func(before, after any) bson.D {
		return bson.D{{Key: "before", Value: before}, {Key: "after", Value: after}}
	}
	param := func(v string) bson.A {
		return bson.A{bson.D{{Key: "value", Value: v}, {Key: "unit", Value: nil}}}
	}
	change := func(field string, from, to any) any { return obj{"field": field, "from": from, "to": to} }
	want := map[string][]any{
		legacy("create", bson.D{{Key: "parentId", Value: side(nil, nil)}, {Key: "name", Value: side(nil, "a")},
			{Key: "parameters", Value: side(nil, bson.A{})}}): {
			change("name", nil, "a"), change("parameters", nil, []any{}), change("parentId", nil, nil)},
		legacy("update", bson.D{{Key: "parameters", Value: side(param("1"), param("2"))}}): {
			change("parameters[0].value", "1", "2")},
		legacy("delete", bson.D{{Key: "parameters", Value: side(param("1"), nil)}}): {
			change("parameters[0].unit", nil, nil), change("parameters[0].value", "1", nil)},
		legacy("update", bson.D{}): {},
	}
	// A current event sits among them and is left alone.
	cat := e.category("c", nil)

	read := func() {
		t.Helper()
		got := map[string][]any{}
		for _, it := range e.events("?objectType=part")["items"].([]any) {
			got[it.(obj)["objectId"].(string)] = it.(obj)["changes"].([]any)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("changes:\n got %v\nwant %v", got, want)
		}
	}
	raw := func() []bson.Raw {
		t.Helper()
		cur, err := coll.Find(ctx, bson.D{})
		if err != nil {
			t.Fatal(err)
		}
		var docs []bson.Raw
		if err := cur.All(ctx, &docs); err != nil {
			t.Fatal(err)
		}
		return docs
	}
	read()
	current := e.audit(bson.D{{Key: "objectId", Value: cat["id"]}})
	if err := store.Migrate(ctx, e.st.DB); err != nil {
		t.Fatal(err)
	}
	for _, doc := range raw() {
		if typ := doc.Lookup("changes").Type; typ != bson.TypeArray {
			t.Errorf("changes not converted: %v", doc)
		}
	}
	read()
	if got := e.audit(bson.D{{Key: "objectId", Value: cat["id"]}}); !reflect.DeepEqual(got, current) {
		t.Errorf("current event changed: %v", got)
	}
	first := raw()
	if err := store.Migrate(ctx, e.st.DB); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(raw(), first) {
		t.Error("migrating twice changed the events")
	}
}

// Migration goes through more old events than one batch holds.
func TestLegacyAuditChangesInBatches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	coll := e.st.DB.Collection(store.AuditEvents)
	docs := make([]any, 1201)
	for i := range docs {
		docs[i] = bson.D{{Key: "changes", Value: bson.D{{Key: "name", Value: bson.D{{Key: "before", Value: "a"}, {Key: "after", Value: "b"}}}}}}
	}
	if _, err := coll.InsertMany(ctx, docs); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, e.st.DB); err != nil {
		t.Fatal(err)
	}
	n, err := coll.CountDocuments(ctx, bson.D{{Key: "changes.field", Value: "name"}})
	if err != nil || n != 1201 {
		t.Errorf("%d converted, %v", n, err)
	}
}
