package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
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
// reference to the same target concurrently (see race), many rounds. Each round
// must end in one of two states and never in both: the delete wins (204) and
// the write is refused because its target is gone (400 field error or 404),
// or the write wins (writeOK) and the delete is refused with 409 blocked_by_dependency.
// Without store.LockReferenced in the referencing write both would commit on
// their own snapshots and leave a dangling reference.
func (e *env) raceDeleteVsReference(rounds int, setup func(round int) (deletePath string, write func() (int, obj)), writeOK int, check func(round int, deleted bool)) {
	e.t.Helper()
	for round := 0; round < rounds; round++ {
		deletePath, write := setup(round)
		d, w := e.race(round,
			func() (int, obj) { return e.callQuietAs("carol", "DELETE", deletePath, nil) },
			write)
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

type raceResult struct {
	code int
	body obj
}

// race runs two writes concurrently and returns both outcomes. Over the rounds
// each write in turn is held back by 0 to 7 database round trips, so that both
// orders happen even when one write takes longer to reach its transaction.
func (e *env) race(round int, a, b func() (int, obj)) (raceResult, raceResult) {
	start := make(chan struct{})
	ra, rb := make(chan raceResult, 1), make(chan raceResult, 1)
	run := func(lag int, write func() (int, obj), to chan raceResult) {
		<-start
		for range lag {
			_ = e.st.Client.Ping(context.Background(), nil)
		}
		code, body := write()
		to <- raceResult{code, body}
	}
	lag := round / 2 % 8
	go run(lag*(round%2), a, ra)
	go run(lag*(1-round%2), b, rb)
	close(start)
	return <-ra, <-rb
}

// oneWins checks that exactly one of two conflicting writes succeeded and that
// the other was refused with the status and code expected of it, and reports
// whether the first one won.
func (e *env) oneWins(round int, a, b raceResult, aOK, aStatus int, aCode string, bOK, bStatus int, bCode string) bool {
	e.t.Helper()
	refused := func(r raceResult, status int, code string) bool {
		body, _ := r.body["error"].(obj)
		return r.code == status && body["code"] == code
	}
	switch {
	case a.code == aOK && refused(b, bStatus, bCode):
		return true
	case b.code == bOK && refused(a, aStatus, aCode):
		return false
	}
	e.t.Fatalf("round %d: unexpected outcome: %d %v / %d %v", round, a.code, a.body, b.code, b.body)
	return false
}

// A template changing its type while a part gets a value for it must never
// leave a value that the template does not allow.
func TestConcurrentTemplateChangeAndSetParameter(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	var changed int
	const rounds = 32
	for round := range rounds {
		tmpl := e.template(obj{"name": fmt.Sprintf("t%d", round), "type": "text"})
		part := e.newPart(fmt.Sprintf("p%d", round), cat, nil)
		patch, put := e.race(round,
			func() (int, obj) {
				return e.callQuiet("PATCH", path("/parameter-templates", tmpl), obj{"version": 1, "type": "boolean"})
			},
			func() (int, obj) {
				return e.callQuiet("PUT", paramPath(part, tmpl), obj{"version": 1, "value": "abc"})
			})
		won := e.oneWins(round, patch, put, 200, 409, "blocked_by_dependency", 200, 400, "invalid_value")
		typ := e.ok(200, "GET", path("/parameter-templates", tmpl), nil)["type"]
		oid, _ := bson.ObjectIDFromHex(idOf(tmpl))
		values := e.countWhere(store.Parts, bson.D{{Key: "parameters.templateId", Value: oid}})
		if won {
			changed++
		}
		if (won && (typ != "boolean" || values != 0)) || (!won && (typ != "text" || values != 1)) {
			t.Fatalf("round %d: template changed=%v, type %v, %d values", round, won, typ, values)
		}
	}
	t.Logf("template change won %d of %d", changed, rounds)
}

// A part changing its unit while a supplier part gets a packUnit, by creation
// or by patch, must never leave a packUnit that does not fit the part's unit.
func TestConcurrentUnitChangeAndPackUnit(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	co := e.company("co", false, true)
	for _, create := range []bool{false, true} {
		var changed int
		const rounds = 32
		for round := range rounds {
			part := e.newPart(fmt.Sprintf("p%v%d", create, round), cat, obj{"unit": "m"})
			sku := fmt.Sprintf("sku%v%d", create, round)
			var sp obj
			write, writeOK := func() (int, obj) {
				return e.callQuiet("POST", partPath(part)+"/supplier-parts", obj{"companyId": co["id"], "sku": sku, "packUnit": "m"})
			}, 201
			if !create {
				sp = e.spart(part, co, obj{"sku": sku})
				write, writeOK = func() (int, obj) {
					return e.callQuiet("PATCH", path("/supplier-parts", sp), obj{"version": 1, "packUnit": "m"})
				}, 200
			}
			patch, set := e.race(round,
				func() (int, obj) { return e.callQuiet("PATCH", partPath(part), obj{"version": 1, "unit": "kg"}) },
				write)
			won := e.oneWins(round, patch, set, 200, 409, "blocked_by_dependency", writeOK, 400, "incompatible_unit")
			unit := e.ok(200, "GET", partPath(part), nil)["unit"]
			oid, _ := bson.ObjectIDFromHex(idOf(part))
			packed := e.countWhere(store.SupplierParts, bson.D{{Key: "partId", Value: oid}, {Key: "packUnit", Value: "m"}})
			if won {
				changed++
			}
			if (won && (unit != "kg" || packed != 0)) || (!won && (unit != "m" || packed != 1)) {
				t.Fatalf("create=%v round %d: unit changed=%v, unit %v, %d pack units", create, round, won, unit, packed)
			}
		}
		t.Logf("create=%v: unit change won %d of %d", create, changed, rounds)
	}
}

// Deleting a manufacturer part while a supplier part starts to point at it, by
// creation or by patch, must never leave a dangling reference.
func TestConcurrentManufacturerPartDeleteAndReference(t *testing.T) {
	e := newEnv(t)
	part := e.newPart("p", e.category("c", nil), nil)
	co := e.company("co", true, true)
	for _, create := range []bool{true, false} {
		var mp obj
		var deletes int
		const rounds = 32
		writeOK := 200
		if create {
			writeOK = 201
		}
		e.raceDeleteVsReference(rounds, func(round int) (string, func() (int, obj)) {
			mp = e.mpart(part, co, fmt.Sprintf("m%v%d", create, round), nil)
			m, sku := mp, fmt.Sprintf("sku%v%d", create, round)
			var write func() (int, obj)
			if create {
				write = func() (int, obj) {
					return e.callQuiet("POST", partPath(part)+"/supplier-parts", obj{"companyId": co["id"], "sku": sku, "manufacturerPartId": m["id"]})
				}
			} else {
				sp := e.spart(part, co, obj{"sku": sku})
				write = func() (int, obj) {
					return e.callQuiet("PATCH", path("/supplier-parts", sp), obj{"version": 1, "manufacturerPartId": m["id"]})
				}
			}
			return path("/manufacturer-parts", m) + "?version=1", write
		}, writeOK, func(round int, deleted bool) {
			oid, _ := bson.ObjectIDFromHex(idOf(mp))
			sps := e.countWhere(store.SupplierParts, bson.D{{Key: "manufacturerPartId", Value: oid}})
			mps := e.countWhere(store.ManufacturerParts, bson.D{{Key: "_id", Value: oid}})
			if deleted {
				deletes++
			}
			if (deleted && (sps != 0 || mps != 0)) || (!deleted && (sps != 1 || mps != 1)) {
				t.Fatalf("create=%v round %d (deleted=%v): %d supplier parts, %d manufacturer parts", create, round, deleted, sps, mps)
			}
		})
		t.Logf("create=%v: delete won %d of %d", create, deletes, rounds)
	}
}

// Deleting a category while a subcategory is created in it, or another
// category is moved into it, must never leave a category without its parent.
func TestConcurrentCategoryDeleteAndChild(t *testing.T) {
	e := newEnv(t)
	for _, create := range []bool{true, false} {
		var cat obj
		var deletes int
		const rounds = 32
		writeOK := 200
		if create {
			writeOK = 201
		}
		e.raceDeleteVsReference(rounds, func(round int) (string, func() (int, obj)) {
			cat = e.category(fmt.Sprintf("parent%v%d", create, round), nil)
			c, name := cat, fmt.Sprintf("child%v%d", create, round)
			var write func() (int, obj)
			if create {
				write = func() (int, obj) {
					return e.callQuiet("POST", "/categories", obj{"name": name, "parentId": c["id"]})
				}
			} else {
				child := e.category(name, nil)
				write = func() (int, obj) {
					return e.callQuiet("PATCH", path("/categories", child), obj{"version": 1, "parentId": c["id"]})
				}
			}
			return path("/categories", c) + "?version=1", write
		}, writeOK, func(round int, deleted bool) {
			oid, _ := bson.ObjectIDFromHex(idOf(cat))
			children := e.countWhere(store.Categories, bson.D{{Key: "parentId", Value: oid}})
			below := e.countWhere(store.Categories, bson.D{{Key: "ancestorIds", Value: oid}})
			cats := e.countWhere(store.Categories, bson.D{{Key: "_id", Value: oid}})
			if deleted {
				deletes++
			}
			want := int64(1)
			if deleted {
				want = 0
			}
			if children != want || below != want || cats != want {
				t.Fatalf("create=%v round %d (deleted=%v): %d children, %d below, %d categories", create, round, deleted, children, below, cats)
			}
		})
		t.Logf("create=%v: delete won %d of %d", create, deletes, rounds)
	}
}

// Two moves that only together form a cycle (A under a descendant of B, B
// under a descendant of A) must never both succeed, at any depth.
func TestConcurrentIndirectMovesCannotCreateCycle(t *testing.T) {
	e := newEnv(t)
	for _, depth := range []int{1, 2} {
		var first int
		const rounds = 32
		for round := range rounds {
			chain := func(name string) (root, leaf obj) {
				root = e.category(fmt.Sprintf("%s%d-%d", name, depth, round), nil)
				leaf = root
				for i := range depth {
					leaf = e.category(fmt.Sprintf("%s%d-%d-%d", name, depth, round, i), leaf["id"])
				}
				return root, leaf
			}
			a, aLeaf := chain("a")
			b, bLeaf := chain("b")
			ra, rb := e.race(round,
				func() (int, obj) {
					return e.callQuiet("PATCH", path("/categories", a), obj{"version": 1, "parentId": bLeaf["id"]})
				},
				func() (int, obj) {
					return e.callQuiet("PATCH", path("/categories", b), obj{"version": 1, "parentId": aLeaf["id"]})
				})
			if e.oneWins(round, ra, rb, 200, 409, "invalid_parent", 200, 409, "invalid_parent") {
				first++
			}
			e.checkCategoryTree()
		}
		t.Logf("depth %d: first move won %d of %d", depth, first, rounds)
	}
}

// checkCategoryTree fails unless every category's ancestorIds is the chain of
// its parents, which ends at a root.
func (e *env) checkCategoryTree() {
	e.t.Helper()
	cur, err := e.st.DB.Collection(store.Categories).Find(context.Background(), bson.D{})
	if err != nil {
		e.t.Fatal(err)
	}
	var cats []struct {
		ID          bson.ObjectID   `bson:"_id"`
		ParentID    *bson.ObjectID  `bson:"parentId"`
		AncestorIDs []bson.ObjectID `bson:"ancestorIds"`
	}
	if err := cur.All(context.Background(), &cats); err != nil {
		e.t.Fatal(err)
	}
	parents := map[bson.ObjectID]*bson.ObjectID{}
	for _, c := range cats {
		parents[c.ID] = c.ParentID
	}
	for _, c := range cats {
		chain := []bson.ObjectID{}
		for p := c.ParentID; p != nil; p = parents[*p] {
			if _, ok := parents[*p]; !ok || len(chain) > len(cats) {
				e.t.Fatalf("category %s: parent chain is broken or loops", c.ID.Hex())
			}
			chain = append(chain, *p)
		}
		slices.Reverse(chain)
		if !slices.Equal(chain, c.AncestorIDs) {
			e.t.Fatalf("category %s: ancestorIds %v, parent chain %v", c.ID.Hex(), c.AncestorIDs, chain)
		}
	}
}

func (e *env) countWhere(coll string, filter bson.D) int64 {
	e.t.Helper()
	n, err := e.st.DB.Collection(coll).CountDocuments(context.Background(), filter)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// An entry leaving variantParameters while a variant gets a value for it must
// never leave a value of an unlisted parameter.
func TestConcurrentUnlistAndVariantValue(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	for _, create := range []bool{false, true} {
		var unlisted int
		const rounds = 32
		writeOK := 200
		if create {
			writeOK = 201
		}
		for round := range rounds {
			tmpl := e.tmplPart(fmt.Sprintf("t%v%d", create, round), f.child, f.a)
			var write func() (int, obj)
			if create {
				write = func() (int, obj) {
					return e.callQuiet("POST", "/parts", obj{"name": fmt.Sprintf("v%v%d", create, round), "categoryId": f.child["id"],
						"variantOfId": tmpl["id"], "parameters": []any{obj{"templateId": f.a["id"], "value": "v"}}})
				}
			} else {
				v := e.variantOf(fmt.Sprintf("v%v%d", create, round), tmpl)
				write = func() (int, obj) { return e.callQuiet("PUT", paramPath(v, f.a), obj{"version": 1, "value": "v"}) }
			}
			patch, put := e.race(round,
				func() (int, obj) {
					return e.callQuiet("PATCH", partPath(tmpl), obj{"version": 1, "variantParameters": []any{}})
				},
				write)
			if e.oneWins(round, patch, put, 200, 409, "blocked_by_dependency", writeOK, 400, "invalid_request") {
				unlisted++
			}
			oid, _ := bson.ObjectIDFromHex(idOf(tmpl))
			listed := e.countWhere(store.Parts, bson.D{{Key: "_id", Value: oid}, {Key: "variantParameters.0", Value: bson.D{{Key: "$exists", Value: true}}}})
			values := e.countWhere(store.Parts, bson.D{{Key: "variantOfId", Value: oid}, {Key: "parameters.0", Value: bson.D{{Key: "$exists", Value: true}}}})
			if listed == 0 && values != 0 {
				t.Fatalf("round %d: a value of an unlisted parameter", round)
			}
		}
		t.Logf("create=%v: unlisting won %d of %d", create, unlisted, rounds)
	}
}

// A binding that goes, of the part's category, of an ancestor, or of one of two
// levels that both bind it, while a template part lists the template, must
// never leave a listed template that is not effective.
func TestConcurrentUnbindAndList(t *testing.T) {
	e := newEnv(t)
	for _, mode := range []string{"own", "ancestor", "both", "move"} {
		var unbound int
		const rounds = 32
		for round := range rounds {
			name := fmt.Sprintf("%s%d", mode, round)
			root := e.category("r"+name, nil)
			leaf := e.category("l"+name, root["id"])
			tmpl := e.template(obj{"name": name, "type": "text"})
			holder := root
			if mode == "own" {
				holder = leaf
			}
			e.bind(holder, binding(tmpl, true))
			if mode == "both" {
				e.bind(leaf, binding(tmpl, true))
			}
			part := e.newPart("p"+name, leaf, obj{"isTemplate": true})
			list := func() (int, obj) {
				return e.callQuiet("PATCH", partPath(part), obj{"version": 1, "variantParameters": []any{tmpl["id"]}})
			}
			unbind := func(cat obj) func() (int, obj) {
				version := e.ok(200, "GET", path("/categories", cat), nil)["version"]
				return func() (int, obj) {
					return e.callQuiet("PUT", path("/categories", cat)+"/parameters", obj{"version": version, "parameters": []obj{}})
				}
			}
			var a, b raceResult
			switch mode {
			case "both": // each level relies on the other
				if code, out := list(); code != 200 {
					t.Fatal(code, out)
				}
				a, b = e.race(round, unbind(root), unbind(leaf))
				if (a.code == 200) == (b.code == 200) {
					t.Fatalf("round %d: %d %v / %d %v", round, a.code, a.body, b.code, b.body)
				}
				continue
			case "move":
				a, b = e.race(round, func() (int, obj) {
					return e.callQuiet("PATCH", path("/categories", leaf), obj{"version": 1, "parentId": nil})
				}, list)
			default:
				a, b = e.race(round, unbind(holder), list)
			}
			if e.oneWins(round, a, b, 200, 409, "blocked_by_dependency", 200, 400, "invalid_request") {
				unbound++
			}
		}
		t.Logf("%s: the removal won %d of %d", mode, unbound, rounds)
	}
}

// A template part getting a value while it lists the same parameter must never
// end with both.
func TestConcurrentTemplateValueAndList(t *testing.T) {
	e := newEnv(t)
	f := e.vpFixture()
	for round := range 16 {
		tmpl := e.tmplPart(fmt.Sprintf("t%d", round), f.child)
		list, put := e.race(round,
			func() (int, obj) {
				return e.callQuiet("PATCH", partPath(tmpl), obj{"version": 1, "variantParameters": ids(f.a)})
			},
			func() (int, obj) { return e.callQuiet("PUT", paramPath(tmpl, f.a), obj{"version": 1, "value": "v"}) })
		e.oneWins(round, list, put, 200, 412, "version_conflict", 200, 412, "version_conflict")
		got := e.part(tmpl)
		if len(got["variantParameters"].([]any))+len(got["parameters"].([]any)) != 1 {
			t.Fatalf("round %d: %v", round, got)
		}
	}
}

// A company renamed while an mpn of its changes: both compute the text of the
// part from the other's old data, so they must conflict on the part.
func TestConcurrentCompanyRenameAndMPNChange(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	for round := range 16 {
		co := e.company(fmt.Sprintf("maker %d", round), true, false)
		part := e.newPart(fmt.Sprintf("p%d", round), cat, nil)
		mp := e.mpart(part, co, fmt.Sprintf("old %d", round), nil)
		rename, change := e.race(round,
			func() (int, obj) {
				return e.callQuiet("PATCH", path("/companies", co), obj{"version": 1, "name": fmt.Sprintf("renamed %d", round)})
			},
			func() (int, obj) {
				return e.callQuiet("PATCH", path("/manufacturer-parts", mp), obj{"version": 1, "mpn": fmt.Sprintf("new %d", round)})
			})
		if rename.code != 200 || change.code != 200 {
			t.Fatalf("round %d: %d %v / %d %v", round, rename.code, rename.body, change.code, change.body)
		}
		e.requireFresh()
	}
}

// A template part's value changes while a variant of it is created: the variant
// must not keep the old value in its text.
func TestConcurrentTemplateValueAndNewVariant(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	material := e.template(obj{"name": "Material", "type": "text"})
	for round := range 16 {
		tmpl := e.newPart(fmt.Sprintf("t%d", round), cat, obj{"isTemplate": true,
			"parameters": []obj{{"templateId": material["id"], "value": "old"}}})
		put, create := e.race(round,
			func() (int, obj) {
				return e.callQuiet("PUT", paramPath(tmpl, material), obj{"version": 1, "value": "new"})
			},
			func() (int, obj) {
				return e.callQuiet("POST", "/parts", obj{"name": fmt.Sprintf("v%d", round), "categoryId": cat["id"], "variantOfId": tmpl["id"]})
			})
		if put.code != 200 || create.code != 201 {
			t.Fatalf("round %d: %d %v / %d %v", round, put.code, put.body, create.code, create.body)
		}
		e.requireFresh()
	}
}

// Two numbers of one company without a sku are deleted, or one deleted and one
// moved to another company: the names of the company are in the text once, so
// each write alone leaves it as it is, and they must conflict all the same.
func TestConcurrentChangesOfNumbersOfOneCompany(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	for round := range 32 {
		co := e.company(fmt.Sprintf("shop %d", round), false, true)
		part := e.newPart(fmt.Sprintf("p%d", round), cat, nil)
		one, two := e.spart(part, co, obj{"url": "https://example.com/1"}), e.spart(part, co, obj{"url": "https://example.com/2"})
		remove := func(sp obj) func() (int, obj) {
			return func() (int, obj) {
				return e.callQuietAs("carol", "DELETE", path("/supplier-parts", sp)+"?version=1", nil)
			}
		}
		second, want := remove(two), 204
		if round%4 >= 2 {
			other := e.company(fmt.Sprintf("other %d", round), false, true)
			second, want = func() (int, obj) {
				return e.callQuiet("PATCH", path("/supplier-parts", two), obj{"version": 1, "companyId": other["id"]})
			}, 200
		}
		a, b := e.race(round, remove(one), second)
		if a.code != 204 || b.code != want {
			t.Fatalf("round %d: %d %v / %d %v", round, a.code, a.body, b.code, b.body)
		}
		e.requireFresh()
	}
}
