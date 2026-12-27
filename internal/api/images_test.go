package api_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

func img(url string, alt any) obj { return obj{"url": url, "alt": alt} }

func shown(url string, alt any, source string) []any {
	return []any{obj{"url": url, "alt": alt, "source": source}}
}

func TestImagesWriteAndAudit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, obj{"images": []any{obj{"url": "https://example.com/a.png"}}})
	if !reflect.DeepEqual(p["images"], []any{img("https://example.com/a.png", nil)}) ||
		!reflect.DeepEqual(p["effectiveImages"], shown("https://example.com/a.png", nil, "own")) {
		t.Errorf("created: %v / %v", p["images"], p["effectiveImages"])
	}
	// The same list writes nothing.
	if same := patchOK(t, e, p, obj{"images": []any{img("https://example.com/a.png", nil)}}); ver(same) != 1 {
		t.Errorf("no-op: version %v", same["version"])
	}
	p = patchOK(t, e, p, obj{"images": []any{img("https://example.com/b.png", "side")}})
	p = patchOK(t, e, p, obj{"name": "q"})
	if !reflect.DeepEqual(p["images"], []any{img("https://example.com/b.png", "side")}) {
		t.Errorf("another field changed the images: %v", p["images"])
	}
	p = patchOK(t, e, p, obj{"images": []any{}})
	if !reflect.DeepEqual(p["images"], []any{}) || !reflect.DeepEqual(p["effectiveImages"], []any{}) {
		t.Errorf("cleared: %v / %v", p["images"], p["effectiveImages"])
	}

	evs := e.audit(bson.D{{Key: "objectId", Value: p["id"]}})
	if len(evs) != 4 {
		t.Fatalf("%d events", len(evs))
	}
	if c := byField(evs[0].Changes)["images[0].url"]; c.From != nil || c.To != "https://example.com/a.png" {
		t.Errorf("create: %+v", evs[0].Changes)
	}
	for i, want := range map[int]store.Changes{
		1: {{Field: "images[0].alt", To: "side"}, {Field: "images[0].url", From: "https://example.com/a.png", To: "https://example.com/b.png"}},
		3: {{Field: "images[0].alt", From: "side"}, {Field: "images[0].url", From: "https://example.com/b.png"}},
	} {
		if !reflect.DeepEqual(evs[i].Changes, want) {
			t.Errorf("event %d: %+v", i, evs[i].Changes)
		}
	}
}

func TestImagesValidation(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, nil)
	const ok = "https://example.com/a.png"
	atMax := "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))
	p = patchOK(t, e, p, obj{"images": []any{img(atMax, strings.Repeat("圖", 200))}})
	for name, c := range map[string]struct {
		images any
		field  string
	}{
		"two":            {[]any{img(ok, nil), img(ok, nil)}, "images"},
		"http":           {[]any{img("http://example.com/a.png", nil)}, "images[0].url"},
		"data":           {[]any{img("data:image/png;base64,AAAA", nil)}, "images[0].url"},
		"relative":       {[]any{img("/a.png", nil)}, "images[0].url"},
		"long url":       {[]any{img(atMax+"a", nil)}, "images[0].url"},
		"no url":         {[]any{obj{"alt": "x"}}, "images[0].url"},
		"null entry":     {[]any{nil}, "images[0].url"},
		"empty alt":      {[]any{img(ok, "")}, "images[0].alt"},
		"long alt":       {[]any{img(ok, strings.Repeat("圖", 201))}, "images[0].alt"},
		"unknown field":  {[]any{obj{"url": ok, "width": 3}}, "images[0].width"},
		"computed field": {[]any{obj{"url": ok, "source": "own"}}, "images[0].source"},
		"not a list":     {img(ok, nil), "images"},
	} {
		t.Run(name, func(t *testing.T) {
			e.fieldErr("POST", "/parts", obj{"name": "x", "categoryId": cat["id"], "images": c.images}, c.field)
			e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "images": c.images}, c.field)
			batch := obj{"parts": []any{
				obj{"name": "x", "categoryId": cat["id"], "images": c.images},
				obj{"id": p["id"], "version": p["version"], "images": c.images},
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
	e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "images": nil}, "images")
	e.fieldErr("PATCH", partPath(p), obj{"version": p["version"], "effectiveImages": []any{}}, "effectiveImages")
}

func TestImagesInheritance(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.newPart("t", cat, obj{"isTemplate": true, "images": []any{img("https://example.com/t.png", "t")}})
	v := e.newPart("v", cat, obj{"variantOfId": tmpl["id"]})
	param := e.template(obj{"name": "p", "type": "text"})
	check := func(own, want []any) {
		t.Helper()
		got := e.part(v)
		if !reflect.DeepEqual(got["images"], own) || !reflect.DeepEqual(got["effectiveImages"], want) {
			t.Errorf("GET: %v / %v, want %v / %v", got["images"], got["effectiveImages"], own, want)
		}
		// Both ways to page a list, and the list of variants.
		for _, q := range []string{"/parts?isTemplate=false", "/parts?isTemplate=false&sort=param." + param["id"].(string), partPath(tmpl) + "/variants"} {
			items := e.ok(200, "GET", q, nil)["items"].([]any)
			if len(items) != 1 || !reflect.DeepEqual(items[0].(obj)["effectiveImages"], want) {
				t.Errorf("%s: %v", q, items)
			}
		}
	}
	check([]any{}, shown("https://example.com/t.png", "t", "template"))
	// Own images replace the list, also the text.
	v = patchOK(t, e, v, obj{"images": []any{img("https://example.com/v.png", nil)}})
	check([]any{img("https://example.com/v.png", nil)}, shown("https://example.com/v.png", nil, "own"))
	v = patchOK(t, e, v, obj{"images": []any{}})
	patchOK(t, e, tmpl, obj{"images": []any{}})
	check([]any{}, []any{})
}

// Parts stored before the field read as without images, and a change of
// another field does not record one.
func TestImagesOfOldDocuments(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, nil)
	id, err := bson.ObjectIDFromHex(idOf(p))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.st.DB.Collection(store.Parts).UpdateOne(context.Background(), bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$unset", Value: bson.D{{Key: "images", Value: ""}}}})
	if err != nil || res.ModifiedCount != 1 {
		t.Fatalf("unset images: %+v %v", res, err)
	}
	if got := e.part(p); !reflect.DeepEqual(got, p) {
		t.Errorf("got %v", got)
	}
	patchOK(t, e, p, obj{"name": "q"})
	evs := e.audit(bson.D{{Key: "objectId", Value: p["id"]}, {Key: "action", Value: "update"}})
	if len(evs) != 1 || len(evs[0].Changes) != 1 {
		t.Errorf("events %+v", evs)
	}
}

func TestImagesImport(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	kept := e.newPart("kept", cat, obj{"images": []any{img("https://example.com/k.png", nil)}})
	changed := e.newPart("changed", cat, obj{"images": []any{img("https://example.com/c.png", nil)}})
	rep := e.impOK("false", obj{"parts": []any{
		obj{"ref": "n", "name": "new", "categoryId": cat["id"], "images": []any{img("https://example.com/n.png", "n")}},
		obj{"id": kept["id"], "version": 1, "description": "d"},
		obj{"id": changed["id"], "version": 1, "images": []any{}},
	}})
	created := obj{"id": rep["createdIds"].(obj)["n"]}
	for _, c := range []struct {
		p    obj
		want []any
	}{
		{created, []any{img("https://example.com/n.png", "n")}},
		{kept, kept["images"].([]any)},
		{changed, []any{}},
	} {
		if got := e.part(c.p)["images"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v, want %v", got, c.want)
		}
	}
}
