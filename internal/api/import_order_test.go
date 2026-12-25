package api_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/team6083/partbook/internal/store"
)

// Variant links that can never work are invalid_variant with a message that
// names the problem, whatever the order of the items.
func TestImportVariantCycleChainAndSelf(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := func(ref, variantOf string, template bool) obj {
		p := obj{"ref": ref, "name": ref, "categoryId": cat["id"], "isTemplate": template}
		if variantOf != "" {
			p["variantOfRef"] = variantOf
		}
		return p
	}
	msg := func(rep obj, i int, want string) {
		t.Helper()
		it := wantErrs(t, rep, "parts", i, "invalid_variant:variantOfRef")
		if got := it["errors"].([]any)[0].(obj)["message"].(string); !strings.Contains(got, want) {
			t.Errorf("parts[%d]: message %q, want %q", i, got, want)
		}
	}

	for _, template := range []bool{false, true} {
		rep := e.impOK("true", obj{"parts": []any{
			part("a", "b", template), part("b", "c", template), part("c", "a", template),
			part("below", "a", false), part("self", "self", template),
		}})
		msg(rep, 0, "cycle")
		msg(rep, 1, "cycle")
		msg(rep, 2, "cycle")
		msg(rep, 3, "itself a variant")
		msg(rep, 4, "variant of itself")
	}

	// A chain, listed from either end; the first link is fine.
	for _, rev := range []bool{false, true} {
		items := []any{part("leaf", "mid", false), part("mid", "top", false), part("top", "", true)}
		leaf, mid := 0, 1
		if rev {
			items[0], items[2] = items[2], items[0]
			leaf = 2
		}
		rep := e.impOK("true", obj{"parts": items})
		msg(rep, leaf, "itself a variant")
		wantErrs(t, rep, "parts", mid)
	}
	// Through an existing template as well.
	tmpl := e.newPart("existing", cat, obj{"isTemplate": true})
	rep := e.impOK("true", obj{"parts": []any{
		part("leaf", "mid", false),
		obj{"ref": "mid", "name": "mid", "categoryId": cat["id"], "variantOfId": tmpl["id"]},
	}})
	msg(rep, 0, "itself a variant")
	wantErrs(t, rep, "parts", 1)

	// A plain part or a template named before or after the part that uses it.
	rep = e.impOK("true", obj{"parts": []any{
		part("a", "plain", false), part("plain", "", false),
		part("sub", "base", true), part("base", "", true),
	}})
	msg(rep, 0, "not a template")
	msg(rep, 2, "cannot itself be a variant")

	// An update item cannot be on a cycle, but it can name a variant.
	old := e.newPart("old", cat, nil)
	before := e.counts()
	rep = e.impOK("true", obj{"parts": []any{
		obj{"id": old["id"], "version": 1, "variantOfRef": "mid"},
		part("mid", "top", false), part("top", "", true),
	}})
	msg(rep, 0, "itself a variant")
	e.requireUnchanged(before)
}

// The result depends on the order of the items of one kind: names are checked
// against what earlier items left behind.
func TestImportNameOrderWithinKind(t *testing.T) {
	e := newEnv(t)
	a := e.company("Alpha", true, true)
	b := e.company("Beta", true, true)
	rename := func(o obj, version int, name string) obj {
		return obj{"id": o["id"], "version": version, "name": name}
	}
	create := obj{"name": "Alpha", "isSupplier": true}
	before := e.counts()

	rep := e.impFail(obj{"companies": []any{rename(a, 1, "Beta"), rename(b, 1, "Alpha")}})
	wantErrs(t, rep, "companies", 0, "duplicate:name")
	wantErrs(t, rep, "companies", 1, "duplicate:name")
	rep = e.impFail(obj{"companies": []any{create, rename(a, 1, "Gamma")}})
	wantErrs(t, rep, "companies", 0, "duplicate:name")
	e.requireUnchanged(before)
	for _, o := range []obj{a, b} {
		if got := getObj(e, path("/companies", o)); got["version"] != float64(1) || got["name"] != o["name"] {
			t.Fatalf("a failed import changed %v", got)
		}
	}

	// Renaming the holder first works.
	e.impOK("false", obj{"companies": []any{rename(a, 1, "Gamma"), create}})
	// A swap works by way of a temporary name.
	e.impOK("false", obj{"companies": []any{rename(a, 2, "tmp"), rename(b, 1, "Gamma"), rename(a, 3, "Beta")}})
	if getObj(e, path("/companies", a))["name"] != "Beta" || getObj(e, path("/companies", b))["name"] != "Gamma" {
		t.Fatal("names not swapped")
	}
}

// Moving existing categories in the same batch as creating categories.
func TestImportMoveCategoryBelowNewOne(t *testing.T) {
	e := newEnv(t)
	top := e.category("top", nil)
	mid := e.category("mid", top["id"])
	leaf := e.category("leaf", mid["id"])

	// Under its own subtree, by way of a new category.
	before := e.dump()
	body := obj{"categories": []any{
		obj{"id": top["id"], "version": 1, "parentRef": "new"},
		obj{"ref": "new", "name": "new", "parentId": leaf["id"]},
	}}
	rep := e.impFail(body)
	wantErrs(t, rep, "categories", 0, "invalid_parent:")
	wantErrs(t, rep, "categories", 1)
	e.requireSame(before)

	// Below a new category elsewhere, listed before it; the subtree follows.
	rep = e.impOK("false", obj{"categories": []any{
		obj{"id": mid["id"], "version": 1, "parentRef": "new"},
		obj{"ref": "new", "name": "new"},
	}})
	id := rep["createdIds"].(obj)["new"]
	if got := getObj(e, path("/categories", mid)); got["parentId"] != id {
		t.Fatalf("mid: %v", got)
	}
	if got := getObj(e, path("/categories", leaf))["ancestorIds"]; !reflect.DeepEqual(got, []any{id, mid["id"]}) {
		t.Fatalf("leaf ancestors: %v", got)
	}
}

// possible_duplicate compares with the names and categories that existing parts
// have after the whole batch.
func TestImportPossibleDuplicateAfterMoveAndRename(t *testing.T) {
	e := newEnv(t)
	cat := e.category("here", nil)
	other := e.category("there", nil)
	renamedAway := e.newPart("old name", cat, nil)
	renamedTo := e.newPart("something", cat, nil)
	movedOut := e.newPart("leaving", cat, nil)
	movedIn := e.newPart("arriving", other, nil)
	create := func(name string) obj { return obj{"name": name, "categoryId": cat["id"]} }
	rep := e.impOK("true", obj{"parts": []any{
		create("old name"), create("new name"), create("leaving"), create("arriving"),
		obj{"id": renamedAway["id"], "version": 1, "name": "other name"},
		obj{"id": renamedTo["id"], "version": 1, "name": "new name"},
		obj{"id": movedOut["id"], "version": 1, "categoryId": other["id"]},
		obj{"id": movedIn["id"], "version": 1, "categoryId": cat["id"]},
	}})
	for i, match := range []obj{nil, renamedTo, nil, movedIn} {
		ws := reportItem(t, rep, "parts", i)["warnings"].([]any)
		want := []any{}
		if match != nil {
			want = []any{obj{"id": match["id"]}}
		}
		got := []any{}
		for _, w := range ws {
			got = append(got, w.(obj)["matches"].([]any)...)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("parts[%d] matches %v, want %v", i, got, want)
		}
	}
}

func TestImportRepeatedDryRun(t *testing.T) {
	e := newEnv(t)
	body := obj{"companies": []any{obj{"name": "Acme", "isSupplier": true}}}
	before := e.counts()
	for _, q := range []string{"true&dryRun=false", "false&dryRun=true", "false&dryRun=false", "true&dryRun="} {
		code, out := e.imp(q, body)
		d := errBody(t, code, http.StatusBadRequest, "invalid_request", out)
		if fieldCodes(d)["dryRun"] != "invalid" {
			t.Errorf("%s: details %v", q, d)
		}
	}
	e.requireUnchanged(before)
}

// A pair that cannot be decoded must not be dropped: what is left could be
// dryRun=false.
func TestImportMalformedQuery(t *testing.T) {
	e := newEnv(t)
	body := obj{"companies": []any{obj{"name": "Acme", "isSupplier": true}}}
	before := e.counts()
	for _, q := range []string{"%zz&dryRun=false", "false&dryRun=%zz", "false&dry%zzRun=true", "false&dryRun=true;x", "%zz"} {
		code, out := e.imp(q, body)
		errBody(t, code, http.StatusBadRequest, "invalid_request", out)
	}
	// The same for the limit of an external source, which would be the default.
	for _, req := range [][2]string{{"POST", "/preview"}, {"PUT", "/state"}} {
		code, out := e.callH(req[0], sourcePath+req[1]+"?maxRemovals=%zz", "ann", `{}`, map[string]string{"If-Match": `"1"`})
		if d := errBody(t, code, http.StatusBadRequest, "invalid_request", out); d["fields"] != nil {
			t.Errorf("%s: refused for the body, not for the query: %v", req[1], d)
		}
	}
	e.requireUnchanged(before)
}

// holdWrite starts a transaction, as another writer would, that writes the
// given documents and stays open. end commits or aborts it.
func (e *env) holdWrite(docs map[string]obj) (end func(commit bool)) {
	e.t.Helper()
	ctx := context.Background()
	sess, err := e.st.Client.StartSession()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := sess.StartTransaction(); err != nil {
		e.t.Fatal(err)
	}
	sc := mongo.NewSessionContext(ctx, sess)
	for coll, o := range docs {
		id, err := bson.ObjectIDFromHex(idOf(o))
		if err != nil {
			e.t.Fatal(err)
		}
		res, err := e.st.DB.Collection(coll).UpdateOne(sc, bson.D{{Key: "_id", Value: id}},
			bson.D{{Key: "$inc", Value: bson.D{{Key: "refLock", Value: 1}}}})
		if err != nil || res.MatchedCount != 1 {
			e.t.Fatalf("hold %s: %v %v", coll, res, err)
		}
	}
	done := false
	end = func(commit bool) {
		if done {
			return
		}
		done = true
		finish := sess.AbortTransaction
		if commit {
			finish = sess.CommitTransaction
		}
		if err := finish(ctx); err != nil {
			e.t.Error(err)
		}
		sess.EndSession(ctx)
	}
	e.t.Cleanup(func() { end(false) })
	return end
}

// A preview only reads the objects it refers to, so it does not conflict with
// a writer that holds them.
func TestImportPreviewDoesNotLockReferences(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.template(obj{"name": "t", "type": "text"})
	co := e.company("co", true, true)
	e.bind(cat, binding(tmpl, false))
	base := e.tmplPart("base", cat, tmpl)
	mp := e.mpart(base, co, "m", nil)
	end := e.holdWrite(map[string]obj{
		store.Categories: cat, store.ParameterTemplates: tmpl, store.Companies: co,
		store.Parts: base, store.ManufacturerParts: mp,
	})

	body := obj{
		"categories": []any{obj{"name": "sub", "parentId": cat["id"],
			"parameters": []any{obj{"templateId": tmpl["id"], "required": true}}}},
		"parts": []any{obj{"name": "v", "categoryId": cat["id"], "variantOfId": base["id"],
			"parameters": []any{obj{"templateId": tmpl["id"], "value": "x"}}}},
		"manufacturerParts": []any{obj{"partId": base["id"], "companyId": co["id"], "mpn": "n"}},
		"supplierParts": []any{obj{"partId": base["id"], "companyId": co["id"], "sku": "s",
			"manufacturerPartId": mp["id"]}},
	}
	type result struct {
		code int
		body obj
	}
	done := make(chan result, 1)
	go func() {
		code, out := e.callQuiet("POST", "/imports", body)
		done <- result{code, out}
	}()
	select {
	case r := <-done:
		if r.code != 200 || r.body["summary"].(obj)["errors"] != float64(0) {
			t.Fatalf("preview: %d %v", r.code, r.body)
		}
	case <-time.After(30 * time.Second): // it would retry until the writer ends
		end(false)
		<-done
		t.Fatal("the preview waited for the other writer")
	}
}

// writeConflicts is the server's count of write conflicts so far.
func (e *env) writeConflicts() int64 {
	e.t.Helper()
	var s struct {
		Metrics struct {
			Operation struct {
				WriteConflicts int64 `bson:"writeConflicts"`
			} `bson:"operation"`
		} `bson:"metrics"`
	}
	if err := e.st.DB.RunCommand(context.Background(), bson.D{{Key: "serverStatus", Value: 1}}).Decode(&s); err != nil {
		e.t.Fatal(err)
	}
	return s.Metrics.Operation.WriteConflicts
}

// A write conflict makes the driver run the import again: the audit log holds
// only the writes of the attempt that committed, under one importId.
func TestImportRetryAuditsEachWriteOnce(t *testing.T) {
	e := newEnv(t)
	co := e.company("co", true, true)
	audits := len(e.audit(bson.D{}))
	conflicts := e.writeConflicts()
	end := e.holdWrite(map[string]obj{store.Companies: co})

	type result struct {
		code int
		body obj
	}
	done := make(chan result, 1)
	go func() {
		// The template and the category are written before the company is.
		code, out := e.callQuiet("POST", "/imports?dryRun=false", obj{
			"parameterTemplates": []any{obj{"name": "t", "type": "text"}},
			"categories":         []any{obj{"name": "c"}},
			"companies":          []any{obj{"id": co["id"], "version": 1, "description": "new"}},
		})
		done <- result{code, out}
	}()
	deadline := time.After(30 * time.Second)
	for e.writeConflicts() == conflicts {
		select {
		case r := <-done:
			t.Fatalf("the import ended without a conflict: %d %v", r.code, r.body)
		case <-deadline:
			end(false)
			t.Fatal("no write conflict")
		case <-time.After(5 * time.Millisecond): // poll interval only
		}
	}
	end(true)
	r := <-done
	if r.code != 200 {
		t.Fatalf("import: %d %v", r.code, r.body)
	}
	events := e.audit(bson.D{})[audits:]
	got := map[string]int{}
	for _, ev := range events {
		got[ev.ObjectType]++
		if ev.Action != "import" || ev.ImportID == nil || *ev.ImportID != r.body["importId"] {
			t.Errorf("event %+v", ev)
		}
	}
	if len(events) != 3 || got[store.TypeParameterTemplate] != 1 || got[store.TypeCategory] != 1 || got[store.TypeCompany] != 1 {
		t.Fatalf("events: %v", got)
	}
}
