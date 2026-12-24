package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// callQuiet performs a request as the maintainer without failing the test,
// for use from goroutines (t.Fatal must not be called off the test goroutine).
func (e *env) callQuiet(method, path string, body any) (int, obj) {
	return e.callQuietAs("bob", method, path, body)
}

// callQuietAs is callQuiet as another user ("carol" is the admin).
func (e *env) callQuietAs(token, method, path string, body any) (int, obj) {
	body, path, hdr := ifMatchFromVersion(method, path, body)
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	var out obj
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// A variant created while its template stops being a template must never
// survive both: LockReferenced makes the two transactions conflict, and the
// loser sees the winner's result.
func TestConcurrentVariantAndUntemplate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	for round := 0; round < 5; round++ {
		tmpl := e.newPart(fmt.Sprintf("t%d", round), cat, obj{"isTemplate": true})
		done := make(chan int, 2)
		go func() {
			code, _ := e.callQuiet("POST", "/parts", obj{"name": fmt.Sprintf("v%d", round), "categoryId": cat["id"], "variantOfId": tmpl["id"]})
			done <- code
		}()
		go func() {
			code, _ := e.callQuiet("PATCH", partPath(tmpl), obj{"version": 1, "isTemplate": false})
			done <- code
		}()
		<-done
		<-done
		got := e.ok(200, "GET", partPath(tmpl), nil)
		variants := e.ok(200, "GET", partPath(tmpl)+"/variants?status=all", nil)
		if n := len(variants["items"].([]any)); n > 0 && got["isTemplate"] != true {
			t.Fatalf("round %d: %d variants of a part that is no template", round, n)
		}
	}
}

// A company that stops being a supplier while a supplier part is created for
// it must never end up with both outcomes: the part creation locks the
// company (LockReferenced), the role removal replaces it, so they conflict
// and the loser sees the winner's result.
func TestConcurrentRoleRemovalAndSupplierPartCreate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	for round := 0; round < 8; round++ {
		co := e.company(fmt.Sprintf("co%d", round), true, true)
		type result struct {
			code int
			body obj
		}
		created := make(chan result, 1)
		removed := make(chan result, 1)
		go func() {
			code, body := e.callQuiet("POST", partPath(part)+"/supplier-parts", obj{"companyId": co["id"], "sku": fmt.Sprintf("sku%d", round)})
			created <- result{code, body}
		}()
		go func() {
			code, body := e.callQuiet("PATCH", path("/companies", co), obj{"version": 1, "isSupplier": false})
			removed <- result{code, body}
		}()
		c, r := <-created, <-removed
		if c.code == 201 && r.code == 200 {
			t.Fatalf("round %d: part created and role removed: %v %v", round, c.body, r.body)
		}
		if c.code != 201 && r.code != 200 {
			t.Fatalf("round %d: both failed: %d %v / %d %v", round, c.code, c.body, r.code, r.body)
		}
		got := e.ok(200, "GET", path("/companies", co), nil)
		cnt := len(e.ok(200, "GET", "/supplier-parts?status=all&companyId="+idOf(co), nil)["items"].([]any))
		if got["isSupplier"] != true && cnt > 0 {
			t.Fatalf("round %d: company lost isSupplier but has %d supplier parts", round, cnt)
		}
		if r.code == 409 {
			if code, _ := r.body["error"].(obj)["code"].(string); code != "blocked_by_dependency" {
				t.Fatalf("round %d: role removal failed with %v", round, r.body)
			}
		}
		if c.code != 201 && c.code != 400 {
			t.Fatalf("round %d: part creation failed with %d %v", round, c.code, c.body)
		}
	}
}

// raceDeleteVsReference runs a delete (as the admin) and a write that creates a
// reference to the same target at the same moment, many rounds. Each round
// must end in one of two states and never in both: the delete wins (204) and
// the write is refused because its target is gone (400 field error or 404),
// or the write wins (writeOK) and the delete is refused with 409 blocked_by_dependency.
// Without store.LockReferenced in the referencing write both would commit on
// their own snapshots and leave a dangling reference.
func (e *env) raceDeleteVsReference(rounds int, setup func(round int) (deletePath string, write func() (int, obj)), writeOK int, check func(round int, deleted bool)) {
	e.t.Helper()
	for round := 0; round < rounds; round++ {
		deletePath, write := setup(round)
		type result struct {
			code int
			body obj
		}
		start := make(chan struct{})
		del := make(chan result, 1)
		wr := make(chan result, 1)
		go func() {
			<-start
			code, body := e.callQuietAs("carol", "DELETE", deletePath, nil)
			del <- result{code, body}
		}()
		go func() {
			<-start
			code, body := write()
			wr <- result{code, body}
		}()
		close(start)
		d, w := <-del, <-wr
		switch {
		case d.code == 204 && w.code == writeOK:
			e.t.Fatalf("round %d: the target was deleted and the referencing write succeeded: %v", round, w.body)
		case d.code == 204 && (w.code == 400 || w.code == 404):
			check(round, true)
		case d.code == 409 && w.code == writeOK:
			if code, _ := d.body["error"].(obj)["code"].(string); code != "blocked_by_dependency" {
				e.t.Fatalf("round %d: delete refused with %v", round, d.body)
			}
			check(round, false)
		default:
			e.t.Fatalf("round %d: unexpected outcome: delete %d %v / write %d %v", round, d.code, d.body, w.code, w.body)
		}
	}
}

// Deleting a template while it is bound to a category must never leave a
// binding to a deleted template.
func TestConcurrentTemplateDeleteAndBind(t *testing.T) {
	e := newEnv(t)
	var tpl, cat obj
	e.raceDeleteVsReference(20, func(round int) (string, func() (int, obj)) {
		tpl = e.template(obj{"name": fmt.Sprintf("t%d", round), "type": "text"})
		cat = e.category(fmt.Sprintf("c%d", round), nil)
		c, tp := cat, tpl
		return path("/parameter-templates", tp) + "?version=1", func() (int, obj) {
			return e.callQuiet("PUT", path("/categories", c)+"/parameters", obj{"version": 1, "parameters": []obj{binding(tp, true)}})
		}
	}, 200, func(round int, deleted bool) {
		oid, _ := bson.ObjectIDFromHex(tpl["id"].(string))
		rows, _ := e.st.DB.Collection(store.CategoryParameters).CountDocuments(context.Background(), bson.D{{Key: "templateId", Value: oid}})
		tmpl, _ := e.st.DB.Collection(store.ParameterTemplates).CountDocuments(context.Background(), bson.D{{Key: "_id", Value: oid}})
		if (deleted && (rows != 0 || tmpl != 0)) || (!deleted && (rows != 1 || tmpl != 1)) {
			t.Fatalf("round %d (deleted=%v): %d binding rows, %d templates", round, deleted, rows, tmpl)
		}
	})
}

// Deleting a category while a part is created in it must never leave a part
// in a deleted category.
func TestConcurrentCategoryDeleteAndPartCreate(t *testing.T) {
	e := newEnv(t)
	var cat obj
	e.raceDeleteVsReference(20, func(round int) (string, func() (int, obj)) {
		cat = e.category(fmt.Sprintf("c%d", round), nil)
		c := cat
		return path("/categories", c) + "?version=1", func() (int, obj) {
			return e.callQuiet("POST", "/parts", obj{"name": fmt.Sprintf("p%d", round), "categoryId": c["id"]})
		}
	}, 201, func(round int, deleted bool) {
		oid, _ := bson.ObjectIDFromHex(cat["id"].(string))
		parts, _ := e.st.DB.Collection(store.Parts).CountDocuments(context.Background(), bson.D{{Key: "categoryId", Value: oid}})
		cats, _ := e.st.DB.Collection(store.Categories).CountDocuments(context.Background(), bson.D{{Key: "_id", Value: oid}})
		if (deleted && (parts != 0 || cats != 0)) || (!deleted && (parts != 1 || cats != 1)) {
			t.Fatalf("round %d (deleted=%v): %d parts, %d categories", round, deleted, parts, cats)
		}
	})
}

// Deleting a company while a supplier part is created for it must never leave
// a supplier part of a deleted company.
func TestConcurrentCompanyDeleteAndSupplierPartCreate(t *testing.T) {
	e := newEnv(t)
	part := e.newPart("p", e.category("c", nil), nil)
	var co obj
	e.raceDeleteVsReference(20, func(round int) (string, func() (int, obj)) {
		co = e.company(fmt.Sprintf("co%d", round), true, true)
		c := co
		return path("/companies", c) + "?version=1", func() (int, obj) {
			return e.callQuiet("POST", partPath(part)+"/supplier-parts", obj{"companyId": c["id"], "sku": fmt.Sprintf("sku%d", round)})
		}
	}, 201, func(round int, deleted bool) {
		oid, _ := bson.ObjectIDFromHex(co["id"].(string))
		sps, _ := e.st.DB.Collection(store.SupplierParts).CountDocuments(context.Background(), bson.D{{Key: "companyId", Value: oid}})
		cos, _ := e.st.DB.Collection(store.Companies).CountDocuments(context.Background(), bson.D{{Key: "_id", Value: oid}})
		if (deleted && (sps != 0 || cos != 0)) || (!deleted && (sps != 1 || cos != 1)) {
			t.Fatalf("round %d (deleted=%v): %d supplier parts, %d companies", round, deleted, sps, cos)
		}
	})
}
