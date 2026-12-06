package api_test

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// ----- helpers -----

// del deletes the object at p as the admin with ?version=version and
// returns the status and error body (nil on 204).
func (e *env) del(p string, version any) (int, obj) {
	e.t.Helper()
	q := ""
	if version != nil {
		q = fmt.Sprintf("?version=%v", version)
	}
	return e.call("DELETE", p+q, "carol", nil)
}

// delOK deletes the object o at prefix as the admin at its current version.
func (e *env) delOK(prefix string, o obj) {
	e.t.Helper()
	code, out := e.del(path(prefix, o), o["version"])
	if code != 204 {
		e.t.Fatalf("DELETE %s: status %d: %v", path(prefix, o), code, out)
	}
}

// delInUse expects 409 in_use and returns its details.
func (e *env) delInUse(prefix string, o obj) obj {
	e.t.Helper()
	code, out := e.del(path(prefix, o), o["version"])
	return errBody(e.t, code, 409, "in_use", out)
}

func (e *env) get(prefix string, o obj) obj {
	e.t.Helper()
	return e.ok(200, "GET", path(prefix, o), nil)
}

func (e *env) gone(prefix string, o obj) {
	e.t.Helper()
	if code, _ := e.call("GET", path(prefix, o), "bob", nil); code != 404 {
		e.t.Fatalf("%s still exists (%d)", path(prefix, o), code)
	}
}

// deleteEvent returns the single delete event of an object and checks that
// it holds the whole pre-delete view (taken from before, a GET of the
// object) with after null everywhere. computed lists response fields that
// are not part of the stored view.
func (e *env) deleteEvent(objType string, before obj, computed ...string) store.AuditEvent {
	e.t.Helper()
	var del []store.AuditEvent
	for _, ev := range e.audit(bson.D{{Key: "objectType", Value: objType}, {Key: "objectId", Value: before["id"]}}) {
		if ev.Action == store.ActionDelete {
			del = append(del, ev)
		}
	}
	if len(del) != 1 {
		e.t.Fatalf("%s %v: %d delete events", objType, before["id"], len(del))
	}
	ev := del[0]
	if ev.Actor != (store.Actor{ID: "sub-carol", Name: "Carol"}) || ev.ImportID != nil {
		e.t.Errorf("event actor/import: %+v", ev)
	}
	skip := map[string]bool{"id": true, "version": true, "createdAt": true, "updatedAt": true, "createdBy": true, "updatedBy": true}
	for _, c := range computed {
		skip[c] = true
	}
	for k, v := range before {
		if skip[k] {
			continue
		}
		c, ok := ev.Changes[k]
		if !ok {
			e.t.Errorf("%s event lacks field %q", objType, k)
			continue
		}
		if !reflect.DeepEqual(c.Before, v) || c.After != nil {
			e.t.Errorf("%s field %q: before %#v after %#v, want before %#v after nil", objType, k, c.Before, c.After, v)
		}
	}
	for k, c := range ev.Changes {
		_, inView := before[k]
		bindings := k == "parameters" && objType == store.TypeCategory // not part of the category view
		if c.After != nil || (!inView && !bindings) {
			e.t.Errorf("%s event has unexpected change %q: %+v", objType, k, c)
		}
	}
	return ev
}

// ----- part deactivate / activate -----

func TestPartDeactivateActivate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("Resistor", cat, nil)
	e.newPart("Capacitor", cat, nil)

	e.expectErr("POST", partPath(p)+"/deactivate", nil, 428, "if_match_required")
	e.expectErr("POST", partPath(p)+"/deactivate", obj{}, 428, "if_match_required")
	d := e.expectErr("POST", partPath(p)+"/deactivate", obj{"version": 7}, 412, "version_conflict")
	if d["version"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	e.expectErr("POST", "/parts/"+strings.Repeat("0", 24)+"/deactivate", obj{"version": 1}, 404, "not_found")
	e.expectErr("POST", partPath(p)+"/activate", obj{"version": 1}, 409, "invalid_transition")
	for _, tok := range []string{"alice"} {
		if code, out := e.call("POST", partPath(p)+"/deactivate", tok, obj{"version": 1}); code != 403 {
			t.Errorf("%s: status %d %v", tok, code, out)
		}
	}

	got := e.ok(200, "POST", partPath(p)+"/deactivate", obj{"version": 1})
	if got["status"] != "inactive" || got["version"] != float64(2) || got["effectiveParameters"] == nil {
		t.Errorf("deactivated: %v", got)
	}
	if names := itemNames(e.list("")); !reflect.DeepEqual(names, []string{"Capacitor"}) {
		t.Errorf("default list: %v", names)
	}
	if names := itemNames(e.list("?status=inactive")); !reflect.DeepEqual(names, []string{"Resistor"}) {
		t.Errorf("inactive list: %v", names)
	}
	if names := itemNames(e.list("?status=all")); !reflect.DeepEqual(names, []string{"Capacitor", "Resistor"}) {
		t.Errorf("all list: %v", names)
	}
	if got := e.ok(200, "GET", partPath(p), nil); got["status"] != "inactive" {
		t.Errorf("inactive parts stay readable: %v", got)
	}
	e.expectErr("POST", partPath(p)+"/deactivate", obj{"version": 2}, 409, "invalid_transition")
	// PATCH still cannot set the status.
	e.expectErr("PATCH", partPath(p), obj{"version": 2, "status": "active"}, 400, "invalid_request")

	got = e.ok(200, "POST", partPath(p)+"/activate", obj{"version": 2})
	if got["status"] != "active" || got["version"] != float64(3) {
		t.Errorf("activated: %v", got)
	}
	if names := itemNames(e.list("")); !reflect.DeepEqual(names, []string{"Capacitor", "Resistor"}) {
		t.Errorf("list after activate: %v", names)
	}

	evs := e.audit(bson.D{{Key: "objectType", Value: "part"}, {Key: "objectId", Value: p["id"]}})
	if len(evs) != 3 || evs[1].Action != "deactivate" || evs[2].Action != "activate" {
		t.Fatalf("events: %+v", evs)
	}
	want := map[string]store.Change{"status": {Before: "active", After: "inactive"}}
	if !reflect.DeepEqual(evs[1].Changes, want) {
		t.Errorf("deactivate changes: %v", evs[1].Changes)
	}
}

// ----- deletes -----

func TestDeleteNeedsAdminAndVersion(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tpl := e.template(obj{"name": "T", "type": "text"})
	part := e.newPart("p", cat, nil)
	co := e.company("Co", true, true)
	mp := e.mpart(part, co, "M-1", nil)
	sp := e.spart(part, co, obj{"sku": "S-1"})
	targets := map[string]obj{
		"/categories": cat, "/parameter-templates": tpl, "/parts": part,
		"/companies": co, "/manufacturer-parts": mp, "/supplier-parts": sp,
	}
	for prefix, o := range targets {
		p := path(prefix, o)
		// Maintainers and plain users may not delete.
		for _, tok := range []string{"bob", "alice"} {
			code, out := e.call("DELETE", p+"?version=1", tok, nil)
			errBody(t, code, 403, "forbidden", out)
		}
		// A missing If-Match is 428, a malformed one 400, a stale or
		// unusable (0) one 412 with the current version.
		code, out := e.callH("DELETE", p, "carol", nil, nil)
		errBody(t, code, 428, "if_match_required", out)
		code, out = e.callH("DELETE", p, "carol", nil, map[string]string{"If-Match": "1"})
		if details := errBody(t, code, 400, "invalid_request", out); fieldCodes(details)["If-Match"] != "invalid" {
			t.Errorf("%s unquoted: details %v", p, details)
		}
		code, out = e.del(p, "0")
		errBody(t, code, 412, "version_conflict", out)
		code, out = e.del(p, 9)
		if d := errBody(t, code, 412, "version_conflict", out); d["version"] != float64(1) {
			t.Errorf("%s: details %v", p, d)
		}
		// Unknown and malformed ids are 404.
		code, out = e.del(prefix+"/"+strings.Repeat("0", 24), 1)
		errBody(t, code, 404, "not_found", out)
		code, out = e.del(prefix+"/zzz", 1)
		errBody(t, code, 404, "not_found", out)
		// Nothing was deleted or recorded by the refusals.
		e.get(prefix, o)
	}
	if n := len(e.audit(bson.D{{Key: "action", Value: "delete"}})); n != 0 {
		t.Errorf("%d delete events after refused deletes", n)
	}
	// A non-admin body-less POST is irrelevant; the body version is not used for DELETE.
	code, out := e.call("DELETE", path("/supplier-parts", sp)+"?version=1", "carol", obj{"version": 1})
	if code != 204 {
		t.Errorf("delete with a body: %d %v", code, out)
	}
	// Deleting twice: the second is 404.
	code, out = e.del(path("/supplier-parts", sp), 1)
	errBody(t, code, 404, "not_found", out)
}

func TestDeleteSupplierPartAndManufacturerPart(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	co := e.company("Co", true, true)
	mp := e.mpart(part, co, "M-1", obj{"url": "https://example.com/m", "description": "d"})
	sp := e.spart(part, co, obj{"sku": "S-1", "manufacturerPartId": mp["id"], "packQuantity": "2.5"})
	sp2 := e.spart(part, co, obj{"sku": "S-2"})

	// An inactive supplier part still blocks deleting its manufacturer part.
	e.ok(200, "POST", path("/supplier-parts", sp)+"/deactivate", obj{"version": 1})
	sp = e.get("/supplier-parts", sp)
	d := e.delInUse("/manufacturer-parts", mp)
	if d["supplierPartCount"] != float64(1) {
		t.Errorf("details: %v", d)
	}

	e.delOK("/supplier-parts", sp)
	e.gone("/supplier-parts", sp)
	e.deleteEvent("supplier_part", sp)
	// The unreferenced sibling is untouched.
	e.get("/supplier-parts", sp2)

	e.delOK("/manufacturer-parts", mp)
	e.gone("/manufacturer-parts", mp)
	ev := e.deleteEvent("manufacturer_part", mp)
	if ev.Changes["mpn"].Before != "M-1" || ev.Changes["status"].Before != "active" {
		t.Errorf("mp event: %v", ev.Changes)
	}
	e.delOK("/supplier-parts", sp2)
}

func TestDeleteCompany(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	co := e.company("Co", true, true)
	empty := e.ok(201, "POST", "/companies", obj{"name": "Empty", "isSupplier": true, "website": "https://example.com"})

	mp := e.mpart(part, co, "M-1", nil)
	d := e.delInUse("/companies", co)
	if d["manufacturerPartCount"] != float64(1) || d["supplierPartCount"] != float64(0) {
		t.Errorf("details: %v", d)
	}
	// Inactive manufacturer and supplier parts block as well.
	e.ok(200, "POST", path("/manufacturer-parts", mp)+"/deactivate", obj{"version": 1})
	sp := e.spart(part, co, obj{"sku": "S-1"})
	e.ok(200, "POST", path("/supplier-parts", sp)+"/deactivate", obj{"version": 1})
	d = e.delInUse("/companies", co)
	if d["manufacturerPartCount"] != float64(1) || d["supplierPartCount"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	e.get("/companies", co)

	e.delOK("/supplier-parts", e.get("/supplier-parts", sp))
	e.delOK("/manufacturer-parts", e.get("/manufacturer-parts", mp))
	co = e.get("/companies", co)
	e.delOK("/companies", co)
	e.gone("/companies", co)
	e.deleteEvent("company", co)

	empty = e.get("/companies", empty)
	e.delOK("/companies", empty)
	ev := e.deleteEvent("company", empty)
	if ev.Changes["website"].Before != "https://example.com" || ev.Changes["isSupplier"].Before != true {
		t.Errorf("event: %v", ev.Changes)
	}
}

func TestDeletePartCascade(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tpl := e.template(obj{"name": "Note", "type": "text"})
	part := e.newPart("p", cat, nil)
	e.ok(200, "PUT", paramPath(part, tpl), obj{"version": 1, "value": "hello"})
	part = e.get("/parts", part)
	other := e.newPart("other", cat, nil)
	co := e.company("Co", true, true)
	mp1 := e.mpart(part, co, "M-1", nil)
	mp2 := e.mpart(part, co, "M-2", nil)
	e.ok(200, "POST", path("/manufacturer-parts", mp2)+"/deactivate", obj{"version": 1})
	sp1 := e.spart(part, co, obj{"sku": "S-1", "manufacturerPartId": mp1["id"]})
	sp2 := e.spart(part, co, obj{"sku": "S-2"})
	e.ok(200, "POST", path("/supplier-parts", sp2)+"/deactivate", obj{"version": 1})
	otherMP := e.mpart(other, co, "M-9", nil)
	otherSP := e.spart(other, co, obj{"sku": "S-9"})
	mp1, mp2 = e.get("/manufacturer-parts", mp1), e.get("/manufacturer-parts", mp2)
	sp1, sp2 = e.get("/supplier-parts", sp1), e.get("/supplier-parts", sp2)

	e.delOK("/parts", part)
	e.gone("/parts", part)
	for prefix, o := range map[string]obj{
		"/manufacturer-parts": mp1, "/supplier-parts": sp1,
	} {
		e.gone(prefix, o)
	}
	e.gone("/manufacturer-parts", mp2)
	e.gone("/supplier-parts", sp2)
	// Other parts' children survive.
	e.get("/manufacturer-parts", otherMP)
	e.get("/supplier-parts", otherSP)
	if n, n2 := e.count(store.ManufacturerParts), e.count(store.SupplierParts); n != 1 || n2 != 1 {
		t.Errorf("remaining mps %d sps %d", n, n2)
	}

	ev := e.deleteEvent("part", part, "effectiveParameters", "missingParameters")
	params := ev.Changes["parameters"]
	if !reflect.DeepEqual(params.Before, []any{obj{"templateId": tpl["id"], "value": "hello", "unit": nil}}) || params.After != nil {
		t.Errorf("part parameters change: %+v", params)
	}
	e.deleteEvent("manufacturer_part", mp1)
	e.deleteEvent("manufacturer_part", mp2)
	e.deleteEvent("supplier_part", sp1)
	e.deleteEvent("supplier_part", sp2)
	if n := len(e.audit(bson.D{{Key: "action", Value: "delete"}})); n != 5 {
		t.Errorf("%d delete events, want 5", n)
	}
	// The values of the deleted part no longer block the template.
	e.delOK("/parameter-templates", e.get("/parameter-templates", tpl))
}

func TestDeletePartWithVariantsInUse(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.newPart("tmpl", cat, obj{"isTemplate": true})
	v := e.newPart("v1", cat, obj{"variantOfId": tmpl["id"]})
	// An inactive variant still blocks.
	e.ok(200, "POST", partPath(v)+"/deactivate", obj{"version": 1})
	d := e.delInUse("/parts", tmpl)
	if d["variantCount"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	e.get("/parts", tmpl)
	e.delOK("/parts", e.get("/parts", v))
	e.delOK("/parts", tmpl)
	e.deleteEvent("part", tmpl, "effectiveParameters", "missingParameters")
}

func TestDeleteCategory(t *testing.T) {
	e := newEnv(t)
	root := e.category("root", nil)
	child := e.category("child", root["id"])
	tpl := e.template(obj{"name": "T", "type": "text"})
	tpl2 := e.template(obj{"name": "T2", "type": "text"})
	e.ok(200, "PUT", path("/categories", root)+"/parameters", obj{"version": 1, "parameters": []obj{binding(tpl, true), binding(tpl2, false)}})
	root = e.get("/categories", root)

	d := e.delInUse("/categories", root)
	if d["subcategoryCount"] != float64(1) || d["partCount"] != float64(0) {
		t.Errorf("details: %v", d)
	}
	p := e.newPart("p", child, nil)
	e.ok(200, "POST", partPath(p)+"/deactivate", obj{"version": 1}) // inactive parts block too
	d = e.delInUse("/categories", child)
	if d["subcategoryCount"] != float64(0) || d["partCount"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	if n := e.count(store.CategoryParameters); n != 2 {
		t.Fatalf("%d binding rows", n)
	}

	e.delOK("/parts", e.get("/parts", p))
	e.delOK("/categories", e.get("/categories", child))
	e.gone("/categories", child)
	// root still has its bindings after the refused deletes and the child's delete.
	if n := e.count(store.CategoryParameters); n != 2 {
		t.Fatalf("%d binding rows after child delete", n)
	}
	root = e.get("/categories", root)
	e.delOK("/categories", root)
	e.gone("/categories", root)
	if n := e.count(store.CategoryParameters); n != 0 {
		t.Errorf("%d binding rows left after the category was deleted", n)
	}
	rootEv := e.deleteEvent("category", root)
	want := []any{
		obj{"templateId": tpl["id"], "required": true},
		obj{"templateId": tpl2["id"], "required": false},
	}
	sort.Slice(want, func(i, j int) bool {
		return want[i].(obj)["templateId"].(string) < want[j].(obj)["templateId"].(string)
	})
	if c := rootEv.Changes["parameters"]; !reflect.DeepEqual(c.Before, want) || c.After != nil {
		t.Errorf("parameters change: %+v, want before %v", c, want)
	}
	// The templates survive their bindings.
	e.get("/parameter-templates", tpl)
}

func TestDeleteParameterTemplate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	bound := e.template(obj{"name": "Bound", "type": "text"})
	held := e.template(obj{"name": "Held", "type": "number", "unit": "mm"})
	free := e.template(obj{"name": "Free", "type": "choice", "choices": []string{"a", "b"}})

	e.ok(200, "PUT", path("/categories", cat)+"/parameters", obj{"version": 1, "parameters": []obj{binding(bound, false)}})
	d := e.delInUse("/parameter-templates", bound)
	if d["categoryCount"] != float64(1) || d["partCount"] != float64(0) {
		t.Errorf("details: %v", d)
	}
	e.ok(200, "PUT", path("/categories", cat)+"/parameters", obj{"version": 2, "parameters": []obj{}})
	e.delOK("/parameter-templates", e.get("/parameter-templates", bound))
	e.gone("/parameter-templates", bound)

	// A value in an inactive part blocks (also for a template outside the category's set).
	p := e.newPart("p", cat, nil)
	e.ok(200, "PUT", paramPath(p, held), obj{"version": 1, "value": "5", "unit": "mm"})
	e.ok(200, "POST", partPath(p)+"/deactivate", obj{"version": 2})
	d = e.delInUse("/parameter-templates", held)
	if d["categoryCount"] != float64(0) || d["partCount"] != float64(1) {
		t.Errorf("details: %v", d)
	}
	e.get("/parameter-templates", held) // refused: still there
	e.ok(200, "DELETE", paramPath(p, held)+"?version=3", nil)
	e.delOK("/parameter-templates", e.get("/parameter-templates", held))
	e.delOK("/parameter-templates", e.get("/parameter-templates", free))

	ev := e.deleteEvent("parameter_template", held, "usage")
	if ev.Changes["unit"].Before != "mm" || ev.Changes["type"].Before != "number" {
		t.Errorf("event: %v", ev.Changes)
	}
	fe := e.deleteEvent("parameter_template", free, "usage")
	if !reflect.DeepEqual(fe.Changes["choices"].Before, []any{"a", "b"}) {
		t.Errorf("event: %v", fe.Changes)
	}
}

// ----- GET /audit-events -----

type eventPage = obj

func (e *env) events(query string) eventPage {
	e.t.Helper()
	return e.ok(200, "GET", "/audit-events"+query, nil)
}

func eventIDs(page eventPage) []string {
	var out []string
	for _, it := range page["items"].([]any) {
		out = append(out, it.(obj)["id"].(string))
	}
	return out
}

func TestAuditEventsReadAccessAndValidation(t *testing.T) {
	e := newEnv(t)
	e.category("c", nil)
	for _, tc := range []struct {
		tok  string
		want int
	}{{"alice", 403}, {"bob", 200}, {"carol", 200}} {
		code, out := e.call("GET", "/audit-events", tc.tok, nil)
		if code != tc.want {
			t.Errorf("%s: status %d %v", tc.tok, code, out)
		}
		if tc.want == 403 {
			errBody(t, code, 403, "forbidden", out)
		}
	}
	for _, q := range []string{
		"?objectType=bogus", "?objectType=", "?objectType=Part", "?objectId=abc", "?objectId=abc&actor=x",
		"?objectType=part&objectId=", "?actor=", "?importId=", "?limit=0", "?limit=x", "?cursor=!!!", "?cursor=e30",
	} {
		code, out := e.call("GET", "/audit-events"+q, "bob", nil)
		d := errBody(t, code, 400, "invalid_request", out)
		if q != "?limit=0" && q != "?limit=x" && q != "?cursor=!!!" && q != "?cursor=e30" && len(fieldCodes(d)) == 0 {
			t.Errorf("%s: no field errors: %v", q, d)
		}
	}
	// limit above the maximum is clamped.
	e.events("?limit=1000")
	// Unknown ids and ids of other types just match nothing.
	if n := len(e.events("?objectType=part&objectId=" + strings.Repeat("0", 24))["items"].([]any)); n != 0 {
		t.Errorf("%d events for an unknown object", n)
	}
}

func TestAuditEventsFiltersAndShape(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	p := e.newPart("p", cat, nil)
	co := e.company("Co", true, true)
	// Carol (admin) is a second actor.
	code, _ := e.call("POST", "/companies", "carol", obj{"name": "Carols", "isSupplier": true})
	if code != 201 {
		t.Fatal(code)
	}
	e.ok(200, "PATCH", partPath(p), obj{"version": 1, "name": "p2"})
	e.ok(200, "POST", partPath(p)+"/deactivate", obj{"version": 2})
	// Events of a batch import.
	ctx := store.WithImport(context.Background(), "imp-1")
	oid, _ := bson.ObjectIDFromHex(cat["id"].(string))
	if err := e.st.RecordAudit(ctx, store.Actor{ID: "sub-bob", Name: "Bob"}, store.ActionCreate, store.TypeCategory, oid,
		map[string]store.Change{"name": {After: "imported"}}); err != nil {
		t.Fatal(err)
	}

	all := e.events("")
	if n := len(all["items"].([]any)); n != 7 || all["nextCursor"] != nil {
		t.Fatalf("%d events, nextCursor %v", n, all["nextCursor"])
	}
	first := all["items"].([]any)[0].(obj)
	if first["action"] != "import" || first["importId"] != "imp-1" || first["objectType"] != "category" ||
		first["objectId"] != cat["id"] || !rfc3339ms.MatchString(first["at"].(string)) ||
		!reflect.DeepEqual(first["actor"], obj{"id": "sub-bob", "name": "Bob"}) ||
		!reflect.DeepEqual(first["changes"], obj{"name": obj{"before": nil, "after": "imported"}}) {
		t.Errorf("first event: %v", first)
	}
	for _, it := range all["items"].([]any)[1:] {
		if v, present := it.(obj)["importId"]; !present || v != nil {
			t.Errorf("importId of %v: %v present=%v", it.(obj)["id"], v, present)
		}
	}

	actions := func(page eventPage) []string {
		var out []string
		for _, it := range page["items"].([]any) {
			out = append(out, it.(obj)["action"].(string))
		}
		return out
	}
	// objectType + objectId, newest first.
	got := e.events("?objectType=part&objectId=" + idOf(p))
	if !reflect.DeepEqual(actions(got), []string{"deactivate", "update", "create"}) {
		t.Errorf("part events: %v", actions(got))
	}
	ev := got["items"].([]any)[1].(obj)
	if !reflect.DeepEqual(ev["changes"], obj{"name": obj{"before": "p", "after": "p2"}}) {
		t.Errorf("update changes: %v", ev["changes"])
	}
	// A create event has before null for every field.
	create := got["items"].([]any)[2].(obj)
	for f, c := range create["changes"].(obj) {
		if m := c.(obj); m["before"] != nil {
			t.Errorf("create field %s: %v", f, m)
		}
	}
	// objectType alone.
	if got := e.events("?objectType=company"); len(got["items"].([]any)) != 2 {
		t.Errorf("company events: %v", actions(got))
	}
	if got := e.events("?objectType=category"); len(got["items"].([]any)) != 2 {
		t.Errorf("category events: %v", actions(got))
	}
	// actor.
	if got := e.events("?actor=sub-carol"); len(got["items"].([]any)) != 1 || got["items"].([]any)[0].(obj)["objectType"] != "company" {
		t.Errorf("carol events: %v", got)
	}
	if got := e.events("?actor=sub-bob"); len(got["items"].([]any)) != 6 {
		t.Errorf("bob events: %v", actions(got))
	}
	// importId.
	if got := e.events("?importId=imp-1"); len(got["items"].([]any)) != 1 {
		t.Errorf("import events: %v", got)
	}
	if got := e.events("?importId=other"); len(got["items"].([]any)) != 0 {
		t.Errorf("other import events: %v", got)
	}
	// Combined.
	if got := e.events("?objectType=company&actor=sub-bob"); len(got["items"].([]any)) != 1 || got["items"].([]any)[0].(obj)["objectId"] != co["id"] {
		t.Errorf("combined: %v", got)
	}
	// Delete events show after null.
	e.delOK("/parts", e.get("/parts", p))
	del := e.events("?objectType=part&objectId=" + idOf(p))["items"].([]any)[0].(obj)
	if del["action"] != "delete" || del["actor"].(obj)["id"] != "sub-carol" {
		t.Fatalf("delete event: %v", del)
	}
	if c := del["changes"].(obj)["name"].(obj); c["before"] != "p2" || c["after"] != nil {
		t.Errorf("delete name change: %v", c)
	}
	if c, ok := del["changes"].(obj)["status"].(obj); !ok || c["before"] != "inactive" || c["after"] != nil {
		t.Errorf("delete status change: %v", del["changes"])
	}
}

func TestAuditEventsPaginationWalk(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	for i := 0; i < 6; i++ {
		e.newPart(fmt.Sprintf("p%d", i), cat, nil)
	}
	total := int(e.count(store.AuditEvents))
	if total != 7 {
		t.Fatalf("%d events", total)
	}
	ids, pages := e.walk("/audit-events", 2, "id")
	if len(ids) != total || pages != 4 {
		t.Fatalf("walk: %d items in %d pages", len(ids), pages)
	}
	seen := map[any]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Errorf("event %v listed twice", id)
		}
		seen[id] = true
	}
	// Same order as one big page, which is (at, id) descending.
	if one := eventIDs(e.events("")); !reflect.DeepEqual(one, anyStrings(ids)) {
		t.Errorf("walk order differs:\n walk %v\n page %v", ids, one)
	}
	// A filtered walk.
	partIDs, _ := e.walk("/audit-events?objectType=part", 4, "id")
	if len(partIDs) != 6 {
		t.Errorf("filtered walk: %d", len(partIDs))
	}
	// A new event does not disturb a walk in progress: the cursor is a keyset position.
	first := e.ok(200, "GET", "/audit-events?limit=3", nil)
	e.newPart("late", cat, nil)
	rest := e.ok(200, "GET", "/audit-events?limit=100&cursor="+first["nextCursor"].(string), nil)
	if got := len(first["items"].([]any)) + len(rest["items"].([]any)); got != 7 {
		t.Errorf("walk across a new event: %d items, want the original 7", got)
	}
	// limit=1 at the end of the data gives no cursor.
	last := e.events("?limit=100")
	if last["nextCursor"] != nil {
		t.Errorf("nextCursor %v on the last page", last["nextCursor"])
	}
}

func anyStrings(in []any) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = v.(string)
	}
	return out
}

// Events with the same timestamp are ordered by id and paged without loss or
// repetition.
func TestAuditEventsSameTimestamp(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC)
	var want []string
	for i := 0; i < 7; i++ {
		id := bson.NewObjectID()
		ev := store.AuditEvent{
			ID: id, Actor: store.Actor{ID: "x", Name: "X"}, Action: "update", ObjectType: "part",
			ObjectID: id.Hex(), At: at, Changes: map[string]store.Change{"name": {Before: "a", After: "b"}},
		}
		if _, err := e.st.DB.Collection(store.AuditEvents).InsertOne(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		want = append([]string{id.Hex()}, want...) // newest id first
	}
	ids, pages := e.walk("/audit-events", 2, "id")
	if pages != 4 || !reflect.DeepEqual(anyStrings(ids), want) {
		t.Errorf("walk (%d pages):\n got %v\nwant %v", pages, ids, want)
	}
}
