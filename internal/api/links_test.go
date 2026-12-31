package api_test

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

func link(kind, url string, title any) obj { return obj{"kind": kind, "url": url, "title": title} }

func sourced(source string, l obj) obj {
	return obj{"kind": l["kind"], "url": l["url"], "title": l["title"], "source": source}
}

func nLinks(n int) []any {
	out := []any{}
	for i := range n {
		out = append(out, link("cad", "https://example.com/"+strconv.Itoa(i), nil))
	}
	return out
}

func TestLinksWriteAndAudit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, obj{"links": []any{obj{"kind": "cad", "url": "http://example.com/a.step"}}})
	a := link("cad", "http://example.com/a.step", nil)
	if !reflect.DeepEqual(p["links"], []any{a}) || !reflect.DeepEqual(p["effectiveLinks"], []any{sourced("own", a)}) {
		t.Errorf("created: %v / %v", p["links"], p["effectiveLinks"])
	}
	// The same list writes nothing.
	if same := patchOK(t, e, p, obj{"links": []any{a}}); ver(same) != 1 {
		t.Errorf("no-op: version %v", same["version"])
	}
	b := link("other", "https://example.com/b", "notes")
	p = patchOK(t, e, p, obj{"links": []any{b}})
	p = patchOK(t, e, p, obj{"name": "q"})
	if !reflect.DeepEqual(p["links"], []any{b}) {
		t.Errorf("another field changed the links: %v", p["links"])
	}
	p = patchOK(t, e, p, obj{"links": []any{}})
	if !reflect.DeepEqual(p["links"], []any{}) || !reflect.DeepEqual(p["effectiveLinks"], []any{}) {
		t.Errorf("cleared: %v / %v", p["links"], p["effectiveLinks"])
	}

	evs := e.audit(bson.D{{Key: "objectId", Value: p["id"]}})
	if len(evs) != 4 {
		t.Fatalf("%d events", len(evs))
	}
	if c := byField(evs[0].Changes)["links[0].url"]; c.From != nil || c.To != "http://example.com/a.step" {
		t.Errorf("create: %+v", evs[0].Changes)
	}
	want := store.Changes{
		{Field: "links[0].kind", From: "cad", To: "other"},
		{Field: "links[0].title", To: "notes"},
		{Field: "links[0].url", From: "http://example.com/a.step", To: "https://example.com/b"},
	}
	if !reflect.DeepEqual(evs[1].Changes, want) {
		t.Errorf("update: %+v", evs[1].Changes)
	}
}

func TestLinksValidation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, nil)
	const ok = "https://example.com/a"
	atMax := "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))

	// At the limits, with every kind and the same URL twice.
	full := nLinks(20)
	full[0] = link("other", atMax, strings.Repeat("圖", 200))
	full[1] = link("drawing", ok, nil)
	full[2] = link("datasheet", ok, nil)
	full[3] = link("guide", "http://example.com/a", "g")
	p = patchOK(t, e, p, obj{"links": full})
	if !reflect.DeepEqual(p["links"], full) {
		t.Errorf("links %v", p["links"])
	}
	e.newPart("full", cat, obj{"links": full})

	for name, c := range map[string]struct {
		links any
		field string
	}{
		"too many":       {nLinks(21), "links"},
		"no kind":        {[]any{obj{"url": ok}}, "links[0].kind"},
		"unknown kind":   {[]any{link("video", ok, nil)}, "links[0].kind"},
		"kind case":      {[]any{link("CAD", ok, nil)}, "links[0].kind"},
		"no url":         {[]any{obj{"kind": "cad"}}, "links[0].url"},
		"second":         {[]any{link("cad", ok, nil), link("cad", "/a", nil)}, "links[1].url"},
		"ftp":            {[]any{link("cad", "ftp://example.com/a", nil)}, "links[0].url"},
		"no host":        {[]any{link("cad", "https:///a", nil)}, "links[0].url"},
		"space":          {[]any{link("cad", "https://example.com/a b", nil)}, "links[0].url"},
		"long url":       {[]any{link("cad", atMax+"a", nil)}, "links[0].url"},
		"empty title":    {[]any{link("cad", ok, "")}, "links[0].title"},
		"long title":     {[]any{link("cad", ok, strings.Repeat("圖", 201))}, "links[0].title"},
		"other, no key":  {[]any{obj{"kind": "other", "url": ok}}, "links[0].title"},
		"other, null":    {[]any{link("other", ok, nil)}, "links[0].title"},
		"other, empty":   {[]any{link("other", ok, "")}, "links[0].title"},
		"other, blank":   {[]any{link("other", ok, " \t　")}, "links[0].title"},
		"blank title":    {[]any{link("cad", ok, "  ")}, "links[0].title"},
		"leading space":  {[]any{link("cad", ok, " a")}, "links[0].title"},
		"trailing space": {[]any{link("cad", ok, "a　")}, "links[0].title"},
		"unknown field":  {[]any{obj{"kind": "cad", "url": ok, "size": 3}}, "links[0].size"},
		"computed field": {[]any{obj{"kind": "cad", "url": ok, "source": "own"}}, "links[0].source"},
		"not a list":     {link("cad", ok, nil), "links"},
	} {
		t.Run(name, func(t *testing.T) {
			e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": cat["id"], "links": c.links}, c.field)
			e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "links": c.links}, c.field)
			batch := obj{"parts": []any{
				obj{"name": "x", "categoryId": cat["id"], "links": c.links},
				obj{"id": p["id"], "version": p["version"], "links": c.links},
			}}
			rep := e.impOK("true", batch)
			for i := range 2 {
				it := reportItem(t, rep, "parts", i)
				errs := it["errors"].([]any)
				if len(errs) != 1 || errs[0].(obj)["field"] != c.field {
					t.Errorf("import item %d: %v, want field %s", i, errs, c.field)
				}
			}
		})
	}
	// The code tells surrounding whitespace, also of a blank title, from none.
	for _, c := range []struct {
		kind  string
		title any
		code  string
	}{
		{"cad", " a", "surrounding_whitespace"},
		{"cad", "a\t", "surrounding_whitespace"},
		{"cad", "  ", "surrounding_whitespace"},
		{"other", "  ", "surrounding_whitespace"},
		{"other", nil, "required"},
		{"cad", "", "required"},
	} {
		got := fieldCodes(e.expectErr("PATCH", partPath(p), obj{"version": p["version"], "links": []any{link(c.kind, ok, c.title)}}, 400, "invalid_request"))
		if len(got) != 1 || got["links[0].title"] != c.code {
			t.Errorf("%s %q: %v, want %s", c.kind, c.title, got, c.code)
		}
	}
	patchOK(t, e, p, obj{"links": []any{link("cad", ok, "a b")}}) // inside is fine
	p = e.part(p)
	e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "links": nil}, "links")
	e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "effectiveLinks": []any{}}, "effectiveLinks")
}

func TestLinksInheritance(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	t1 := link("datasheet", "https://example.com/t1", "t")
	t2 := link("cad", "https://example.com/t2", nil)
	own := link("guide", "https://example.com/v", nil)
	tmpl := e.newPart("t", cat, obj{"isTemplate": true, "links": []any{t1, t2}})
	v := e.newPart("v", cat, obj{"variantOfId": tmpl["id"]})
	param := e.template(obj{"name": "p", "type": "text"})
	check := func(mine, want []any) {
		t.Helper()
		got := e.part(v)
		if !reflect.DeepEqual(got["links"], mine) || !reflect.DeepEqual(got["effectiveLinks"], want) {
			t.Errorf("GET: %v / %v, want %v / %v", got["links"], got["effectiveLinks"], mine, want)
		}
		// Both ways to page a list, and the list of variants.
		for _, q := range []string{"/parts?isTemplate=false", "/parts?isTemplate=false&sort=param." + param["id"].(string), partPath(tmpl) + "/variants"} {
			items := e.ok(200, "GET", q, nil)["items"].([]any)
			if len(items) != 1 || !reflect.DeepEqual(items[0].(obj)["effectiveLinks"], want) {
				t.Errorf("%s: %v", q, items)
			}
		}
	}
	check([]any{}, []any{sourced("template", t1), sourced("template", t2)})
	// Own links come after those of the template part, also a duplicate.
	v = patchOK(t, e, v, obj{"links": []any{own, t1}})
	check([]any{own, t1}, []any{sourced("template", t1), sourced("template", t2), sourced("own", own), sourced("own", t1)})
	if got := e.part(tmpl)["effectiveLinks"]; !reflect.DeepEqual(got, []any{sourced("own", t1), sourced("own", t2)}) {
		t.Errorf("template part: %v", got)
	}
	patchOK(t, e, tmpl, obj{"links": []any{}})
	check([]any{own, t1}, []any{sourced("own", own), sourced("own", t1)})
}

// Parts stored before the field read as without links, and neither sending an
// empty list nor changing another field records one.
func TestLinksOfOldDocuments(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, nil)
	id, err := bson.ObjectIDFromHex(idOf(p))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.st.DB.Collection(store.Parts).UpdateOne(context.Background(), bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$unset", Value: bson.D{{Key: "links", Value: ""}}}})
	if err != nil || res.ModifiedCount != 1 {
		t.Fatalf("unset links: %+v %v", res, err)
	}
	if got := e.part(p); !reflect.DeepEqual(got, p) {
		t.Errorf("got %v", got)
	}
	if same := patchOK(t, e, p, obj{"links": []any{}}); ver(same) != 1 {
		t.Errorf("empty list: version %v", same["version"])
	}
	patchOK(t, e, p, obj{"name": "q"})
	evs := e.audit(bson.D{{Key: "objectId", Value: p["id"]}, {Key: "action", Value: "update"}})
	if len(evs) != 1 || len(evs[0].Changes) != 1 {
		t.Errorf("events %+v", evs)
	}
}

func TestLinksImport(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	k := link("cad", "https://example.com/k", nil)
	n := link("other", "https://example.com/n", "n")
	kept := e.newPart("kept", cat, obj{"links": []any{k}})
	changed := e.newPart("changed", cat, obj{"links": []any{k}})
	rep := e.impOK("false", obj{"parts": []any{
		obj{"ref": "n", "name": "new", "categoryId": cat["id"], "links": []any{n}},
		obj{"id": kept["id"], "version": 1, "description": "d"},
		obj{"id": changed["id"], "version": 1, "links": []any{n}},
	}})
	created := obj{"id": rep["createdIds"].(obj)["n"]}
	for _, c := range []struct {
		p    obj
		want []any
	}{
		{created, []any{n}},
		{kept, []any{k}},
		{changed, []any{n}},
	} {
		if got := e.part(c.p)["links"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v, want %v", got, c.want)
		}
	}
}
