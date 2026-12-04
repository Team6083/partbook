package api_test

import (
	"context"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

func binding(tmpl obj, required bool) obj {
	return obj{"templateId": tmpl["id"], "required": required}
}

func item(tmpl obj, required bool, definedIn, requiredSetIn obj, own bool) obj {
	return obj{"templateId": tmpl["id"], "required": required, "definedIn": definedIn["id"], "requiredSetIn": requiredSetIn["id"], "own": own}
}

func TestBindingsAndInheritance(t *testing.T) {
	e := newEnv(t)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	material := e.template(obj{"name": "Material", "type": "text"})
	color := e.template(obj{"name": "Color", "type": "text"})
	root := e.category("root", nil)
	mid := e.category("mid", root["id"])
	leaf := e.category("leaf", mid["id"])
	params := func(c obj) string { return "/categories/" + c["id"].(string) + "/parameters" }

	// Nothing bound yet.
	got := e.ok(200, "GET", params(leaf), nil)
	if !reflect.DeepEqual(got, obj{"categoryId": leaf["id"], "version": float64(1), "items": []any{}}) {
		t.Errorf("empty: %v", got)
	}

	// root binds Length (required) and Material.
	put := e.ok(200, "PUT", params(root), obj{"version": 1, "parameters": []obj{binding(length, true), binding(material, false)}})
	wantRoot := []any{item(length, true, root, root, true), item(material, false, root, root, true)}
	if put["version"] != float64(2) || !reflect.DeepEqual(put["items"], wantRoot) {
		t.Errorf("root PUT: %v", put)
	}
	// mid flips Material to required and adds Color; leaf overrides Length.
	e.ok(200, "PUT", params(mid), obj{"version": 1, "parameters": []obj{binding(material, true), binding(color, false)}})
	e.ok(200, "PUT", params(leaf), obj{"version": 1, "parameters": []obj{binding(length, false)}})

	// Effective list of leaf: topmost definer first, then by name.
	got = e.ok(200, "GET", params(leaf), nil)
	want := []any{
		item(length, false, root, leaf, true),  // required overridden at the leaf
		item(material, true, root, mid, false), // required set in mid, inherited
		item(color, false, mid, mid, false),    // added in mid
	}
	if got["version"] != float64(2) || !reflect.DeepEqual(got["items"], want) {
		t.Errorf("leaf effective:\n got %v\nwant %v", got["items"], want)
	}
	// mid sees its own rows as own, root's as inherited.
	got = e.ok(200, "GET", params(mid), nil)
	want = []any{
		item(length, true, root, root, false),
		item(material, true, root, mid, true),
		item(color, false, mid, mid, true),
	}
	if !reflect.DeepEqual(got["items"], want) {
		t.Errorf("mid effective:\n got %v\nwant %v", got["items"], want)
	}
	// Users can read it.
	if code, _ := e.call("GET", params(leaf), "alice", nil); code != 200 {
		t.Errorf("user read: %d", code)
	}

	// Template usage counts categories with a direct binding.
	if u := e.ok(200, "GET", "/parameter-templates/"+material["id"].(string), nil)["usage"]; u.(obj)["categoryCount"] != float64(2) {
		t.Errorf("usage %v", u)
	}

	// Replace: drop Color, flip Material back, keep nothing else.
	put = e.ok(200, "PUT", params(mid), obj{"version": 2, "parameters": []obj{binding(material, false)}})
	if put["version"] != float64(3) {
		t.Errorf("version after replace: %v", put["version"])
	}
	got = e.ok(200, "GET", params(leaf), nil)
	want = []any{
		item(length, false, root, leaf, true),
		item(material, false, root, mid, false),
	}
	if !reflect.DeepEqual(got["items"], want) {
		t.Errorf("leaf after replace:\n got %v\nwant %v", got["items"], want)
	}
	if n := e.count(store.CategoryParameters); n != 4 { // root 2, mid 1, leaf 1
		t.Errorf("%d binding rows, want 4", n)
	}
	// Stored rows carry the common fields; the flipped row got a new version.
	var row struct {
		store.Meta `bson:",inline"`
		Required   bool `bson:"required"`
	}
	mid0, _ := bson.ObjectIDFromHex(mid["id"].(string))
	mat0, _ := bson.ObjectIDFromHex(material["id"].(string))
	err := e.st.DB.Collection(store.CategoryParameters).FindOne(context.Background(),
		bson.D{{Key: "categoryId", Value: mid0}, {Key: "templateId", Value: mat0}}).Decode(&row)
	if err != nil || row.Version != 2 || row.CreatedBy.Name != "Bob" || row.Required {
		t.Errorf("row %+v err %v", row, err)
	}

	// An identical PUT is a no-op: no version bump, no audit event.
	before := len(e.audit(bson.D{{Key: "objectId", Value: mid["id"]}}))
	put = e.ok(200, "PUT", params(mid), obj{"version": 3, "parameters": []obj{binding(material, false)}})
	if put["version"] != float64(3) || len(e.audit(bson.D{{Key: "objectId", Value: mid["id"]}})) != before {
		t.Errorf("no-op PUT changed state: %v", put["version"])
	}
	// Clearing with an empty list.
	put = e.ok(200, "PUT", params(mid), obj{"version": 3, "parameters": []obj{}})
	if put["version"] != float64(4) {
		t.Errorf("clear: %v", put)
	}
	// Binding changes bump the category's version for later PATCHes too.
	e.expectErr("PATCH", "/categories/"+mid["id"].(string), obj{"version": 3, "name": "x"}, 409, "version_conflict")
}

func TestBindingsValidation(t *testing.T) {
	e := newEnv(t)
	tpl := e.template(obj{"name": "T", "type": "text"})
	c := e.category("c", nil)
	p := "/categories/" + c["id"].(string) + "/parameters"
	unknown := bson.NewObjectID().Hex()

	tests := []struct {
		name   string
		body   any
		status int
		code   string
		fields map[string]string
	}{
		{"missing version", obj{"parameters": []any{}}, 400, "invalid_request", map[string]string{"version": "required"}},
		{"missing parameters", obj{"version": 1}, 400, "invalid_request", map[string]string{"parameters": "required"}},
		{"unknown template", obj{"version": 1, "parameters": []obj{{"templateId": unknown, "required": true}}}, 400, "invalid_request",
			map[string]string{"parameters[0].templateId": "not_found"}},
		{"duplicate template", obj{"version": 1, "parameters": []obj{binding(tpl, true), binding(tpl, false)}}, 400, "invalid_request",
			map[string]string{"parameters[1].templateId": "duplicate"}},
		{"bad id and missing required", obj{"version": 1, "parameters": []obj{{"templateId": "zz"}}}, 400, "invalid_request",
			map[string]string{"parameters[0].templateId": "invalid", "parameters[0].required": "required"}},
		{"unknown field", obj{"version": 1, "parameters": []any{}, "x": 1}, 400, "invalid_request", nil},
		{"stale version", obj{"version": 5, "parameters": []any{}}, 409, "version_conflict", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := e.expectErr("PUT", p, tt.body, tt.status, tt.code)
			if tt.fields != nil && !reflect.DeepEqual(fieldCodes(d), tt.fields) {
				t.Errorf("fields %v, want %v", fieldCodes(d), tt.fields)
			}
		})
	}
	e.expectErr("PUT", "/categories/"+unknown+"/parameters", obj{"version": 1, "parameters": []any{}}, 404, "not_found")
	e.expectErr("GET", "/categories/"+unknown+"/parameters", nil, 404, "not_found")
	if n := e.count(store.CategoryParameters); n != 0 {
		t.Errorf("%d rows written by failed requests", n)
	}
}

func TestAuditEvents(t *testing.T) {
	e := newEnv(t)
	root := e.category("root", nil)
	child := e.ok(201, "POST", "/categories", obj{"name": "child", "parentId": root["id"], "description": "d"})
	cid := child["id"].(string)

	evs := e.audit(bson.D{{Key: "objectId", Value: cid}})
	if len(evs) != 1 {
		t.Fatalf("%d events after create", len(evs))
	}
	ev := evs[0]
	if ev.Action != "create" || ev.ObjectType != "category" || ev.Actor != (store.Actor{ID: "sub-bob", Name: "Bob"}) || ev.ImportID != nil || ev.At.IsZero() {
		t.Errorf("create event %+v", ev)
	}
	wantCreate := map[string]store.Change{
		"name":        {After: "child"},
		"description": {After: "d"},
		"parentId":    {After: root["id"]},
		"ancestorIds": {After: []any{root["id"]}},
	}
	if !reflect.DeepEqual(ev.Changes, wantCreate) {
		t.Errorf("create changes:\n got %v\nwant %v", ev.Changes, wantCreate)
	}

	e.ok(200, "PATCH", "/categories/"+cid, obj{"version": 1, "name": "renamed"})
	tpl := e.template(obj{"name": "Len", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+cid+"/parameters", obj{"version": 2, "parameters": []obj{binding(tpl, true)}})
	e.ok(200, "PUT", "/categories/"+cid+"/parameters", obj{"version": 3, "parameters": []obj{binding(tpl, false)}})

	evs = e.audit(bson.D{{Key: "objectId", Value: cid}})
	if len(evs) != 4 {
		t.Fatalf("%d events, want 4", len(evs))
	}
	if evs[1].Action != "update" || !reflect.DeepEqual(evs[1].Changes, map[string]store.Change{"name": {Before: "child", After: "renamed"}}) {
		t.Errorf("rename event %+v", evs[1])
	}
	tid := tpl["id"]
	if evs[2].Action != "update" || evs[2].ObjectType != "category" ||
		!reflect.DeepEqual(evs[2].Changes, map[string]store.Change{"parameters": {
			Before: []any{}, After: []any{obj{"templateId": tid, "required": true}}}}) {
		t.Errorf("bind event %+v", evs[2])
	}
	if !reflect.DeepEqual(evs[3].Changes, map[string]store.Change{"parameters": {
		Before: []any{obj{"templateId": tid, "required": true}}, After: []any{obj{"templateId": tid, "required": false}}}}) {
		t.Errorf("flip event %+v", evs[3])
	}

	tevs := e.audit(bson.D{{Key: "objectId", Value: tid}})
	if len(tevs) != 1 || tevs[0].ObjectType != "parameter_template" || tevs[0].Changes["unit"].After != "mm" || tevs[0].Changes["unit"].Before != nil {
		t.Errorf("template events %+v", tevs)
	}
	e.ok(200, "PATCH", "/parameter-templates/"+tid.(string), obj{"version": 1, "unit": "in", "description": "x"})
	tevs = e.audit(bson.D{{Key: "objectId", Value: tid}})
	if len(tevs) != 2 || !reflect.DeepEqual(tevs[1].Changes, map[string]store.Change{
		"unit": {Before: "mm", After: "in"}, "description": {Before: "", After: "x"}}) {
		t.Errorf("template update events %+v", tevs)
	}
}

// A write and its audit event commit together: when the audit insert fails
// (here: a collection validator that rejects every event) nothing is stored.
func TestWriteAndAuditAreAtomic(t *testing.T) {
	e := newEnv(t)
	c := e.category("keep", nil)
	tpl := e.template(obj{"name": "keep", "type": "text"})

	err := e.st.DB.RunCommand(context.Background(), bson.D{
		{Key: "collMod", Value: store.AuditEvents},
		{Key: "validator", Value: bson.D{{Key: "action", Value: "never"}}},
		{Key: "validationLevel", Value: "strict"},
	}).Err()
	if err != nil {
		t.Fatal(err)
	}
	events := e.count(store.AuditEvents)

	// Create: 500 and no document.
	d := e.expectErr("POST", "/categories", obj{"name": "ghost"}, 500, "internal_error")
	_ = d
	e.expectErr("POST", "/parameter-templates", obj{"name": "ghost", "type": "text"}, 500, "internal_error")
	// Update: 500 and the document is unchanged (version, name).
	e.expectErr("PATCH", "/categories/"+c["id"].(string), obj{"version": 1, "name": "changed"}, 500, "internal_error")
	// Binding replacement: the rows and the version roll back too.
	e.expectErr("PUT", "/categories/"+c["id"].(string)+"/parameters", obj{"version": 1, "parameters": []obj{binding(tpl, true)}}, 500, "internal_error")
	// Move with a subtree: the descendant's ancestorIds roll back.
	child := bson.M{"_id": bson.NewObjectID(), "name": "kid", "ancestorIds": bson.A{}, "parentId": nil}
	cid, _ := bson.ObjectIDFromHex(c["id"].(string))
	child["parentId"], child["ancestorIds"] = cid, bson.A{cid}
	if _, err := e.st.DB.Collection(store.Categories).InsertOne(context.Background(), child); err != nil {
		t.Fatal(err)
	}
	other := bson.NewObjectID()
	if _, err := e.st.DB.Collection(store.Categories).InsertOne(context.Background(), bson.M{
		"_id": other, "name": "other", "ancestorIds": bson.A{}, "parentId": nil, "version": 1, "description": ""}); err != nil {
		t.Fatal(err)
	}
	e.expectErr("PATCH", "/categories/"+c["id"].(string), obj{"version": 1, "parentId": other.Hex()}, 500, "internal_error")

	if n := e.count(store.Categories); n != 3 { // keep, kid, other
		t.Errorf("%d categories, want 3", n)
	}
	if n := e.count(store.ParameterTemplates); n != 1 {
		t.Errorf("%d templates, want 1", n)
	}
	if n := e.count(store.CategoryParameters); n != 0 {
		t.Errorf("%d binding rows, want 0", n)
	}
	if n := e.count(store.AuditEvents); n != events {
		t.Errorf("audit events changed: %d -> %d", events, n)
	}
	var got struct {
		Version     int             `bson:"version"`
		Name        string          `bson:"name"`
		ParentID    *bson.ObjectID  `bson:"parentId"`
		AncestorIDs []bson.ObjectID `bson:"ancestorIds"`
	}
	if err := e.st.DB.Collection(store.Categories).FindOne(context.Background(), bson.D{{Key: "_id", Value: cid}}).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Name != "keep" || got.ParentID != nil {
		t.Errorf("category after failed writes: %+v", got)
	}
	var kid struct {
		AncestorIDs []bson.ObjectID `bson:"ancestorIds"`
	}
	if err := e.st.DB.Collection(store.Categories).FindOne(context.Background(), bson.D{{Key: "_id", Value: child["_id"]}}).Decode(&kid); err != nil {
		t.Fatal(err)
	}
	if len(kid.AncestorIDs) != 1 || kid.AncestorIDs[0] != cid {
		t.Errorf("descendant ancestorIds changed: %v", kid.AncestorIDs)
	}
}
