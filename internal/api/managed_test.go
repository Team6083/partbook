package api_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// source is the managedBy the fixtures give an object.
func source(o obj) obj {
	id := o["id"].(string)
	return obj{"source": "repo", "key": "k-" + id, "path": "data/" + id + ".yaml"}
}

// set changes a stored document directly: no API writes as an external source.
func (e *env) set(coll string, o obj, field string, value any) {
	e.t.Helper()
	id, err := bson.ObjectIDFromHex(o["id"].(string))
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := e.st.DB.Collection(coll).UpdateOne(context.Background(), bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$set", Value: bson.D{{Key: field, Value: value}}}})
	if err != nil || res.MatchedCount != 1 {
		e.t.Fatalf("set %s: %v %v", field, res, err)
	}
}

func (e *env) manage(coll string, o obj) {
	e.t.Helper()
	by := source(o)
	e.set(coll, o, "managedBy", store.ManagedBy{
		Source: by["source"].(string), Key: by["key"].(string), Path: by["path"].(string),
	})
}

// dump returns every document of every collection, audit events included.
func (e *env) dump() map[string][]string {
	e.t.Helper()
	out := map[string][]string{}
	for _, c := range store.Collections {
		cur, err := e.st.DB.Collection(c).Find(context.Background(), bson.D{})
		if err != nil {
			e.t.Fatal(err)
		}
		var docs []bson.Raw
		if err := cur.All(context.Background(), &docs); err != nil {
			e.t.Fatal(err)
		}
		for _, d := range docs {
			out[c] = append(out[c], d.String())
		}
	}
	return out
}

func (e *env) requireSame(before map[string][]string) {
	e.t.Helper()
	if after := e.dump(); !reflect.DeepEqual(after, before) {
		e.t.Errorf("stored data changed:\n before %v\n after %v", before, after)
	}
}

// managedSet is one managed object of each type, referencing each other.
type managedSet struct{ cat, tmpl, part, co, mp, sp obj }

func (s managedSet) all() []managedObject {
	return []managedObject{
		{"/categories", store.Categories, s.cat},
		{"/parameter-templates", store.ParameterTemplates, s.tmpl},
		{"/parts", store.Parts, s.part},
		{"/companies", store.Companies, s.co},
		{"/manufacturer-parts", store.ManufacturerParts, s.mp},
		{"/supplier-parts", store.SupplierParts, s.sp},
	}
}

type managedObject struct {
	prefix, collection string
	o                  obj
}

// newManagedSet creates the objects through the API, then marks them all as
// managed; the returned views are read back afterwards.
func newManagedSet(e *env) managedSet {
	e.t.Helper()
	var s managedSet
	s.cat = e.category("managed", nil)
	s.tmpl = e.template(obj{"name": "color", "type": "text"})
	e.ok(200, "PUT", path("/categories", s.cat)+"/parameters",
		obj{"version": 1, "parameters": []obj{binding(s.tmpl, true)}})
	s.part = e.newPart("template part", s.cat, obj{"isTemplate": true,
		"parameters": []obj{{"templateId": s.tmpl["id"], "value": "red"}}})
	s.co = e.company("co", true, true)
	s.mp = e.mpart(s.part, s.co, "mpn-1", nil)
	s.sp = e.spart(s.part, s.co, obj{"sku": "sku-1"})
	for _, m := range s.all() {
		e.manage(m.collection, m.o)
		for k, v := range e.get(m.prefix, m.o) {
			m.o[k] = v
		}
	}
	return s
}

// Every modification of a managed object is refused and leaves no trace.
func TestManagedWritesRefused(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)

	type route struct {
		name, method, path string
		body               obj
		o                  obj
	}
	var routes, activations []route
	same := map[string]string{"/manufacturer-parts": "mpn", "/supplier-parts": "sku"}
	for _, m := range s.all() {
		p, field := path(m.prefix, m.o), same[m.prefix]
		if field == "" {
			field = "name"
		}
		routes = append(routes,
			route{"change", "PATCH", p, obj{"description": "x"}, m.o},
			route{"no change", "PATCH", p, obj{field: m.o[field]}, m.o},
			route{"delete", "DELETE", p, nil, m.o})
	}
	bindings := path("/categories", s.cat) + "/parameters"
	routes = append(routes,
		route{"bindings", "PUT", bindings, obj{"parameters": []obj{}}, s.cat},
		route{"same bindings", "PUT", bindings, obj{"parameters": []obj{binding(s.tmpl, true)}}, s.cat},
		route{"value", "PUT", paramPath(s.part, s.tmpl), obj{"value": "blue"}, s.part},
		route{"clear value", "DELETE", paramPath(s.part, s.tmpl), nil, s.part})
	for _, m := range []managedObject{s.all()[2], s.all()[4], s.all()[5]} {
		p := path(m.prefix, m.o)
		// The guard precedes the transition check: activating an active
		// object is managed_externally, not invalid_transition.
		for _, action := range []string{"/deactivate", "/activate"} {
			routes = append(routes, route{action, "POST", p + action, nil, m.o})
			activations = append(activations, route{"inactive " + action, "POST", p + action, nil, m.o})
		}
	}

	check := func(routes []route) {
		for _, r := range routes {
			t.Run(r.name+" "+r.method+" "+r.path, func(t *testing.T) {
				e := *e
				e.t = t
				before := e.dump()
				do := func(version int) (int, obj) {
					var body any // a nil obj would be sent as "null"
					if r.body != nil {
						body = r.body
					}
					return e.callH(r.method, r.path, "carol", body,
						map[string]string{"If-Match": fmt.Sprintf(`"%d"`, version)})
				}
				code, out := do(ver(r.o))
				d := errBody(t, code, 409, "managed_externally", out)
				if !reflect.DeepEqual(d["managedBy"], source(r.o)) {
					t.Errorf("details %v", d)
				}
				code, out = do(99)
				errBody(t, code, 412, "version_conflict", out)
				e.requireSame(before)
			})
		}
	}
	check(routes)
	for _, m := range []managedObject{s.all()[2], s.all()[4], s.all()[5]} {
		e.set(m.collection, m.o, "status", store.StatusInactive)
	}
	check(activations)
}

// An admin may delete what its source has already dropped: inactive objects.
func TestManagedDeleteInactive(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)
	inactive := func(m managedObject) { e.set(m.collection, m.o, "status", store.StatusInactive) }
	part, mp, sp := s.all()[2], s.all()[4], s.all()[5]
	mp2 := managedObject{mp.prefix, mp.collection, e.mpart(s.part, s.co, "mpn-2", nil)}
	sp2 := managedObject{sp.prefix, sp.collection, e.spart(s.part, s.co, obj{"sku": "sku-2"})}
	for _, m := range []managedObject{mp2, sp2} {
		e.manage(m.collection, m.o)
		inactive(m)
		for k, v := range e.get(m.prefix, m.o) {
			m.o[k] = v
		}
	}
	e.delOK(sp2.prefix, sp2.o)
	e.deleteEvent(store.TypeSupplierPart, sp2.o)
	e.delOK(mp2.prefix, mp2.o)
	e.deleteEvent(store.TypeManufacturerPart, mp2.o)

	// An active managed child stops the cascade, after the supplier parts
	// were already deleted inside the transaction.
	inactive(part)
	inactive(sp)
	for name, managedPart := range map[string]bool{"managed part": true, "partbook part": false} {
		if !managedPart {
			e.set(part.collection, part.o, "managedBy", nil)
		}
		before := e.dump()
		code, out := e.del(path(part.prefix, part.o), part.o["version"])
		d := errBody(t, code, 409, "managed_externally", out)
		if !reflect.DeepEqual(d["managedBy"], source(mp.o)) {
			t.Errorf("%s: details %v", name, d)
		}
		e.requireSame(before)
		if !managedPart {
			e.manage(part.collection, part.o)
		}
	}

	inactive(mp)
	views := map[string]obj{}
	for _, m := range []managedObject{part, mp, sp} {
		views[m.prefix] = e.get(m.prefix, m.o)
	}
	e.delOK(part.prefix, views[part.prefix])
	e.deleteEvent(store.TypePart, views[part.prefix], "effectiveParameters", "missingParameters")
	e.deleteEvent(store.TypeManufacturerPart, views[mp.prefix])
	ev := e.deleteEvent(store.TypeSupplierPart, views[sp.prefix])
	got := byField(ev.Changes)
	for k, v := range source(sp.o) {
		if c := got["managedBy."+k]; c.From != v || c.To != nil {
			t.Errorf("managedBy.%s: %+v", k, c)
		}
	}
}

// Data managed by partbook may reference managed data.
func TestReferenceManaged(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)

	sub := e.category("sub", s.cat["id"])
	own := e.category("own", nil)
	e.ok(200, "PATCH", path("/categories", own), obj{"version": 1, "parentId": s.cat["id"]})
	e.ok(200, "PUT", path("/categories", sub)+"/parameters",
		obj{"version": 1, "parameters": []obj{binding(s.tmpl, false)}})

	p := e.newPart("p", s.cat, obj{"parameters": []obj{{"templateId": s.tmpl["id"], "value": "v"}}})
	e.newPart("variant", s.cat, obj{"variantOfId": s.part["id"]})
	other := e.category("other", nil)
	q := e.newPart("q", other, nil)
	q = e.ok(200, "PUT", paramPath(q, s.tmpl), obj{"version": 1, "value": "v"})
	e.ok(200, "PATCH", partPath(q), obj{"version": q["version"], "categoryId": s.cat["id"],
		"variantOfId": s.part["id"]})

	mfr := e.company("own co", true, true)
	e.mpart(s.part, mfr, "own-1", nil)
	e.spart(s.part, mfr, obj{"sku": "own-1"})
	mp := e.mpart(p, s.co, "own-2", nil)
	e.spart(p, s.co, obj{"sku": "own-2", "manufacturerPartId": mp["id"]})
	e.spart(s.part, s.co, obj{"sku": "own-3", "manufacturerPartId": s.mp["id"]})
	sp := e.spart(p, mfr, obj{"sku": "own-4"})
	e.ok(200, "PATCH", path("/supplier-parts", sp), obj{"version": 1, "companyId": s.co["id"]})
}

// managedBy is in every response, null or an object, and is read-only.
func TestManagedByField(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)
	cat := e.category("own", nil)
	tmpl := e.template(obj{"name": "own", "type": "text"})
	part := e.newPart("own", cat, nil)
	co := e.company("own", true, true)
	own := []obj{cat, tmpl, part, co, e.mpart(part, co, "own", nil), e.spart(part, co, obj{"sku": "own"})}

	for i, m := range s.all() {
		for _, c := range []struct {
			o    obj
			want any
		}{{m.o, source(m.o)}, {own[i], nil}} {
			got := e.get(m.prefix, c.o)
			if v, ok := got["managedBy"]; !ok || !reflect.DeepEqual(v, c.want) {
				t.Errorf("GET %s: managedBy %v, want %v", m.prefix, v, c.want)
			}
			found := false
			for _, it := range e.ok(200, "GET", m.prefix, nil)["items"].([]any) {
				if item := it.(obj); item["id"] == c.o["id"] {
					found = true
					if v, ok := item["managedBy"]; !ok || !reflect.DeepEqual(v, c.want) {
						t.Errorf("list %s: managedBy %v, want %v", m.prefix, v, c.want)
					}
				}
			}
			if !found {
				t.Errorf("list %s: %v missing", m.prefix, c.o["id"])
			}
		}
	}

	before := e.dump()
	by := obj{"source": "repo", "key": "k", "path": "p"}
	creates := []string{"/categories", "/parameter-templates", "/parts", "/companies",
		partPath(part) + "/manufacturer-parts", partPath(part) + "/supplier-parts"}
	for i, m := range s.all() {
		for _, c := range []struct{ method, path string }{
			{"POST", creates[i]}, {"PATCH", path(m.prefix, own[i])},
		} {
			d := e.expectErr(c.method, c.path, obj{"version": 1, "managedBy": by}, 400, "invalid_request")
			if got := fieldCodes(d); got["managedBy"] != "unknown_field" {
				t.Errorf("%s %s: %v", c.method, c.path, got)
			}
		}
	}
	rep := e.impOK("true", obj{
		"categories": []obj{{"name": "n", "managedBy": by}},
		"parts":      []obj{{"id": part["id"], "version": 1, "managedBy": by}},
	})
	for _, it := range rep["items"].([]any) {
		errs := it.(obj)["errors"].([]any)
		if len(errs) != 1 || errs[0].(obj)["field"] != "managedBy" ||
			errs[0].(obj)["details"].(obj)["fieldCode"] != "unknown_field" {
			t.Errorf("item errors %v", errs)
		}
	}
	e.requireSame(before)
}

// An import update of a managed object is an item error, dry run and real.
func TestImportManaged(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)
	item := func(o obj, extra obj) []obj {
		b := obj{"id": o["id"], "version": o["version"]}
		for k, v := range extra {
			b[k] = v
		}
		return []obj{b}
	}
	body := obj{
		"categories":         item(s.cat, obj{"parameters": []obj{}}),
		"parameterTemplates": item(s.tmpl, obj{"description": "x"}),
		"parts":              item(s.part, obj{"parameters": []obj{{"templateId": s.tmpl["id"], "value": "blue"}}}),
		"companies":          item(s.co, obj{"description": "x"}),
		"manufacturerParts":  item(s.mp, obj{"description": "x"}),
		"supplierParts":      item(s.sp, obj{"description": "x"}),
	}
	// The report lists kinds in this order.
	objects := []obj{s.cat, s.tmpl, s.co, s.part, s.mp, s.sp}
	before := e.dump()
	for name, rep := range map[string]obj{"dry run": e.impOK("true", body), "real run": e.impFail(body)} {
		items := rep["items"].([]any)
		if len(items) != len(objects) {
			t.Fatalf("%s: %v", name, items)
		}
		for i, it := range items {
			errs := it.(obj)["errors"].([]any)
			if len(errs) != 1 || errs[0].(obj)["code"] != "managed_externally" ||
				!reflect.DeepEqual(errs[0].(obj)["details"].(obj)["managedBy"], source(objects[i])) {
				t.Errorf("%s item %d: %v", name, i, errs)
			}
		}
	}
	e.requireSame(before)
}

// An import reports managed_externally whatever else is wrong with the content
// of the item, ranked like the single-object writes: a stale version first.
func TestImportManagedBeatsContentErrors(t *testing.T) {
	e := newEnv(t)
	s := newManagedSet(e)
	own := e.category("own", nil)
	e.template(obj{"name": "taken", "type": "text"})
	e.company("taken co", true, true)
	ownPart := e.newPart("own part", own, nil)
	ownCo := e.company("own co", true, true)
	e.mpart(ownPart, s.co, "taken-mpn", nil)
	e.spart(ownPart, s.co, obj{"sku": "taken-sku"})

	item := func(o obj, extra obj) []obj {
		b := obj{"id": o["id"], "version": o["version"]}
		for k, v := range extra {
			b[k] = v
		}
		return []obj{b}
	}
	objects := []obj{s.cat, s.tmpl, s.co, s.part, s.mp, s.sp}
	before := e.dump()
	for name, body := range map[string]obj{
		"duplicate": {
			"categories":         item(s.cat, obj{"name": "own"}),
			"parameterTemplates": item(s.tmpl, obj{"name": "taken"}),
			"companies":          item(s.co, obj{"name": "taken co"}),
			"parts":              item(s.part, obj{"categoryRef": "nothing"}),
			"manufacturerParts":  item(s.mp, obj{"mpn": "taken-mpn"}),
			"supplierParts":      item(s.sp, obj{"sku": "taken-sku"}),
		},
		"invalid": {
			"categories":         item(s.cat, obj{"parentId": "x"}),
			"parameterTemplates": item(s.tmpl, obj{"name": ""}),
			"companies":          item(s.co, obj{"name": ""}),
			"parts": item(s.part, obj{"unit": "no such unit",
				"parameters": []obj{{"templateId": "x", "value": "v"}}}),
			"manufacturerParts": item(s.mp, obj{"companyId": ownCo["id"], "mpn": ""}),
			"supplierParts":     item(s.sp, obj{"packQuantity": "many"}),
		},
	} {
		for i, it := range e.impOK("true", body)["items"].([]any) {
			errs := it.(obj)["errors"].([]any)
			if len(errs) != 1 || errs[0].(obj)["code"] != "managed_externally" ||
				!reflect.DeepEqual(errs[0].(obj)["details"].(obj)["managedBy"], source(objects[i])) {
				t.Errorf("%s item %d: %v", name, i, errs)
			}
		}
	}

	// An item that cannot even be read keeps those errors and gets this one.
	rep := e.impOK("true", obj{"companies": []obj{
		{"id": s.co["id"], "version": s.co["version"], "bogus": 1},
		{"id": s.co["id"]},
		{"id": s.co["id"], "version": 99, "name": "taken co"},
	}})
	wantErrs(t, rep, "companies", 0, "invalid_request:bogus", "managed_externally:")
	wantErrs(t, rep, "companies", 1, "if_match_required:version", "managed_externally:")
	wantErrs(t, rep, "companies", 2, "version_conflict:")
	e.requireSame(before)
}
