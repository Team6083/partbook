package external_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }

var actor = store.Actor{ID: "sync", Name: "Sync"}

type env struct {
	t     *testing.T
	ctx   context.Context
	st    *store.Store
	ext   *external.Service
	cat   *catalog.Service
	parts *parts.Service
	src   *sourcing.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := testutil.NewStore(t)
	if err := store.Migrate(context.Background(), st.DB); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, ctx: context.Background(), st: st, ext: external.New(st),
		cat: catalog.New(st), parts: parts.New(st), src: sourcing.New(st)}
}

// noLimit is a maxRemovals that no test reaches.
const noLimit = 1 << 30

func ptr[T any](v T) *T { return &v }

// base has every type of record, referring to each other.
func base() external.State {
	return external.State{
		Categories: []external.Category{
			{Key: "electronics", Path: "c/electronics.yaml", Name: "Electronics"},
			{Key: "resistors", Path: "c/resistors.yaml", Name: "Resistors", Parent: ptr("electronics"),
				Parameters: []external.CategoryParameter{{Template: "resistance", Required: ptr(true)}, {Template: "package", Required: ptr(false)}}},
		},
		ParameterTemplates: []external.ParameterTemplate{
			{Key: "resistance", Path: "t/resistance.yaml", Name: "Resistance", Type: "number", Unit: ptr("ohm")},
			{Key: "package", Path: "t/package.yaml", Name: "Package", Type: "choice", Choices: []string{"0402", "0603"}},
		},
		Companies: []external.Company{
			{Key: "yageo", Path: "co/yageo.yaml", Name: "Yageo", IsManufacturer: true, Aliases: []string{"Phycomp"}},
			{Key: "digikey", Path: "co/digikey.yaml", Name: "DigiKey", IsSupplier: true, Website: ptr("https://digikey.example"), DefaultCurrency: ptr("USD")},
		},
		Parts: []external.Part{
			{Key: "r-template", Path: "p/r.yaml", Name: "Resistor", Category: "resistors", IsTemplate: ptr(true),
				VariantParameters: []string{"resistance"},
				Parameters:        []external.ParameterValue{{Template: "package", Value: "0402"}}},
			{Key: "r-10k", Path: "p/r-10k.yaml", Name: "10k", Category: "resistors", VariantOf: ptr("r-template"), Unit: ptr("m"),
				Parameters:        []external.ParameterValue{{Template: "resistance", Value: "10", Unit: ptr("kohm")}},
				ManufacturerParts: []external.ManufacturerPart{{Key: "r-10k-yageo", Company: "yageo", MPN: "RC0402-10K"}},
				SupplierParts: []external.SupplierPart{{Key: "r-10k-dk", Company: "digikey", ManufacturerPart: ptr("r-10k-yageo"),
					SKU: ptr("311-10K"), PackQuantity: ptr("100"), PackUnit: ptr("mm")}}},
		},
	}
}

func (e *env) version(source string) int {
	e.t.Helper()
	v, err := e.ext.Version(e.ctx, source)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) run(source string, s external.State) *external.Report {
	e.t.Helper()
	rep, err := e.ext.Apply(e.ctx, actor, source, e.version(source), noLimit, s)
	if err != nil {
		e.t.Fatalf("apply: %v", err)
	}
	return rep
}

// apply applies s as the source "repo" and requires no errors.
func (e *env) apply(s external.State) *external.Report {
	e.t.Helper()
	rep := e.run("repo", s)
	if rep.Failed() {
		e.t.Fatalf("apply has errors: %s", dumpJSON(rep))
	}
	return rep
}

// refused applies s, requires errors and that nothing was stored.
func (e *env) refused(s external.State) *external.Report {
	e.t.Helper()
	before := e.dump()
	rep := e.run("repo", s)
	if !rep.Failed() {
		e.t.Fatalf("apply succeeded: %s", dumpJSON(rep))
	}
	e.same(before)
	return rep
}

func dumpJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}

func (e *env) dump() map[string][]string {
	e.t.Helper()
	out := map[string][]string{}
	for _, c := range store.Collections {
		cur, err := e.st.DB.Collection(c).Find(e.ctx, bson.D{})
		if err != nil {
			e.t.Fatal(err)
		}
		var docs []bson.D
		if err := cur.All(e.ctx, &docs); err != nil {
			e.t.Fatal(err)
		}
		for _, d := range docs {
			// The lock counter of a source changes with every apply.
			d = slices.DeleteFunc(d, func(f bson.E) bool { return c == store.ExternalSources && f.Key == "lock" })
			out[c] = append(out[c], fmt.Sprint(d))
		}
		slices.Sort(out[c])
	}
	return out
}

func (e *env) same(before map[string][]string) {
	e.t.Helper()
	if after := e.dump(); !reflect.DeepEqual(before, after) {
		e.t.Errorf("stored data changed:\n before %v\n after %v", before, after)
	}
}

var collections = []string{
	store.Categories, store.ParameterTemplates, store.Companies, store.Parts, store.ManufacturerParts, store.SupplierParts,
}

// doc is the stored document of a key of the source "repo", nil when absent.
func (e *env) doc(key string) bson.M {
	e.t.Helper()
	for _, c := range collections {
		cur, err := e.st.DB.Collection(c).Find(e.ctx, bson.D{{Key: "managedBy.source", Value: "repo"}, {Key: "managedBy.key", Value: key}})
		if err != nil {
			e.t.Fatal(err)
		}
		var docs []bson.M
		if err := cur.All(e.ctx, &docs); err != nil {
			e.t.Fatal(err)
		}
		if len(docs) > 0 {
			return docs[0]
		}
	}
	return nil
}

func (e *env) id(key string) bson.ObjectID {
	e.t.Helper()
	d := e.doc(key)
	if d == nil {
		e.t.Fatalf("no document %q", key)
	}
	return d["_id"].(bson.ObjectID)
}

func (e *env) events(filter bson.D) []store.AuditEvent {
	e.t.Helper()
	cur, err := e.st.DB.Collection(store.AuditEvents).Find(e.ctx, filter)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditEvent
	if err := cur.All(e.ctx, &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func eventsOf(e *env, key string) []store.AuditEvent {
	return e.events(bson.D{{Key: "objectId", Value: e.id(key).Hex()}})
}

func item(t *testing.T, rep *external.Report, key string) external.Item {
	t.Helper()
	for _, it := range rep.Items {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("no item %q in %s", key, dumpJSON(rep))
	return external.Item{}
}

// wantError requires an error of the item key with the code and, when not
// empty, the field.
func wantError(t *testing.T, rep *external.Report, key, code, field string) imports.ItemError {
	t.Helper()
	it := item(t, rep, key)
	for _, e := range it.Errors {
		if e.Code == code && (field == "" || e.Field == field) {
			return e
		}
	}
	t.Errorf("item %q: no error %s %s in %s", key, code, field, dumpJSON(it.Errors))
	return imports.ItemError{}
}

func part(s *external.State, key string) *external.Part {
	for i := range s.Parts {
		if s.Parts[i].Key == key {
			return &s.Parts[i]
		}
	}
	panic("no part " + key)
}

func changeFields(c []store.Change) []string {
	out := []string{}
	for _, x := range c {
		out = append(out, x.Field)
	}
	return out
}

func TestFirstApplyAndUnchanged(t *testing.T) {
	e := newEnv(t)
	rep := e.apply(base())
	want := external.Summary{Create: 10}
	if rep.Summary != want || rep.BaseVersion != 1 || rep.Version != 2 || e.version("repo") != 2 {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	for _, it := range rep.Items {
		if it.ID != e.id(it.Key).Hex() || it.Action != "create" || it.Path == "" {
			t.Errorf("item %+v", it)
		}
		ev := eventsOf(e, it.Key)
		if len(ev) != 1 || ev[0].Action != "create" || ev[0].Actor != actor {
			t.Errorf("%s events %+v", it.Key, ev)
		}
		if e.doc(it.Key)["version"] != int32(1) {
			t.Errorf("%s version", it.Key)
		}
	}
	// The changes of a create are only in its audit event.
	if got := item(t, rep, "resistors").Changes; got == nil || len(got) != 0 {
		t.Errorf("category changes %v", got)
	}
	if !slices.Contains(changeFields(eventsOf(e, "resistors")[0].Changes), "parameters[1].required") {
		t.Errorf("category event %+v", eventsOf(e, "resistors")[0])
	}
	if anc := e.doc("resistors")["ancestorIds"].(bson.A); len(anc) != 1 || anc[0] != e.id("electronics") {
		t.Errorf("ancestors %v", anc)
	}

	before := e.dump()
	rep = e.apply(base())
	if rep.Summary != (external.Summary{Unchanged: 10}) || len(rep.Items) != 0 || rep.Version != 2 || rep.BaseVersion != 2 {
		t.Errorf("report %s", dumpJSON(rep))
	}
	e.same(before)

	// A changed path alone is a change, of the nested records too.
	s := base()
	part(&s, "r-10k").Path = "p/moved.yaml"
	rep = e.apply(s)
	if rep.Summary != (external.Summary{Update: 3, Unchanged: 7}) || rep.Version != 3 {
		t.Errorf("report %s", dumpJSON(rep))
	}
	if got := changeFields(item(t, rep, "r-10k-dk").Changes); !slices.Equal(got, []string{"path"}) {
		t.Errorf("changes %v", got)
	}
}

func TestOmittedFieldsReset(t *testing.T) {
	e := newEnv(t)
	s := base()
	p := part(&s, "r-10k")
	p.Description, p.IsPurchaseable, p.IsAssembly = "d", ptr(false), ptr(true)
	s.Companies[1].Description = "shop"
	e.apply(s)
	s = base()
	s.Companies[1].Website, s.Companies[1].DefaultCurrency = nil, nil
	part(&s, "r-10k").SupplierParts[0].PackQuantity = nil
	rep := e.apply(s)
	for key, fields := range map[string][]string{
		"r-10k":    {"description", "isAssembly", "isPurchaseable"},
		"digikey":  {"defaultCurrency", "description", "website"},
		"r-10k-dk": {"packQuantity"},
	} {
		if got := changeFields(item(t, rep, key).Changes); !slices.Equal(got, fields) {
			t.Errorf("%s changes %v, want %v", key, got, fields)
		}
	}
	d := e.doc("r-10k")
	if d["description"] != "" || d["isPurchaseable"] != true || d["isAssembly"] != false || d["version"] != int32(2) {
		t.Errorf("part %v", d)
	}
	if e.doc("digikey")["website"] != nil || e.doc("r-10k-dk")["packQuantity"] != "1" {
		t.Errorf("not reset")
	}
}

func TestRemovalAndReactivation(t *testing.T) {
	e := newEnv(t)
	s := base()
	// Records that can be removed entirely: a category with a child, a
	// template and a company that only removed categories refer to.
	s.Categories = append(s.Categories,
		external.Category{Key: "tmp", Path: "c/tmp.yaml", Name: "Tmp", Parameters: []external.CategoryParameter{{Template: "extra", Required: ptr(false)}}},
		external.Category{Key: "tmp-child", Path: "c/tmp2.yaml", Name: "Child", Parent: ptr("tmp")})
	s.ParameterTemplates = append(s.ParameterTemplates, external.ParameterTemplate{Key: "extra", Path: "t/x.yaml", Name: "Extra", Type: "text"})
	s.Companies = append(s.Companies, external.Company{Key: "unused", Path: "co/u.yaml", Name: "Unused", IsSupplier: true})
	e.apply(s)
	partID, mpID := e.id("r-10k"), e.id("r-10k-yageo")
	tmpID := e.id("tmp")

	without := base()
	without.Parts = without.Parts[:1]
	rep := e.apply(without)
	if rep.Summary != (external.Summary{Deactivate: 3, Delete: 4, Unchanged: 7}) {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	var actions []string
	for _, it := range rep.Items {
		actions = append(actions, it.Action+" "+it.Key)
	}
	want := []string{"deactivate r-10k", "deactivate r-10k-yageo", "deactivate r-10k-dk",
		"delete tmp", "delete tmp-child", "delete extra", "delete unused"}
	if !slices.Equal(actions, want) {
		t.Errorf("items %v", actions)
	}
	for _, k := range []string{"tmp", "tmp-child", "extra", "unused"} {
		if e.doc(k) != nil {
			t.Errorf("%s still stored", k)
		}
	}
	if n, _ := e.st.DB.Collection(store.CategoryParameters).CountDocuments(e.ctx, bson.D{{Key: "categoryId", Value: tmpID}}); n != 0 {
		t.Errorf("binding rows left: %d", n)
	}
	del := e.events(bson.D{{Key: "objectId", Value: tmpID.Hex()}, {Key: "action", Value: "delete"}})
	if len(del) != 1 || !slices.Contains(changeFields(del[0].Changes), "parameters[0].templateId") {
		t.Fatalf("delete events %+v", del)
	}
	// The event also says who made the object and what its last version was,
	// which the report, comparing content only, does not list.
	for _, f := range []string{"createdAt", "createdBy.id", "updatedAt", "updatedBy.id", "version"} {
		if !slices.Contains(changeFields(del[0].Changes), f) {
			t.Errorf("delete event lacks %s: %+v", f, del[0].Changes)
		}
		if slices.Contains(changeFields(item(t, rep, "tmp").Changes), f) {
			t.Errorf("report lists %s", f)
		}
	}
	if d := e.doc("r-10k"); d["status"] != "inactive" || d["version"] != int32(2) {
		t.Errorf("part %v", d)
	}
	if ev := eventsOf(e, "r-10k"); len(ev) != 2 || ev[1].Action != "deactivate" || !slices.Equal(changeFields(ev[1].Changes), []string{"status"}) {
		t.Errorf("events %+v", ev)
	}

	// Already inactive: neither written nor reported.
	before := e.dump()
	if rep := e.apply(without); len(rep.Items) != 0 || rep.Summary != (external.Summary{Unchanged: 7}) {
		t.Errorf("report %s", dumpJSON(rep))
	}
	e.same(before)

	// The keys come back: the same records are reactivated.
	back := base()
	part(&back, "r-10k").Name = "10 k"
	rep = e.apply(back)
	if rep.Summary != (external.Summary{Activate: 3, Unchanged: 7}) {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	if e.id("r-10k") != partID || e.id("r-10k-yageo") != mpID || e.doc("r-10k")["status"] != "active" {
		t.Errorf("not the same record")
	}
	ev := eventsOf(e, "r-10k")
	if len(ev) != 3 || ev[2].Action != "activate" || !slices.Equal(changeFields(ev[2].Changes), []string{"name", "status"}) {
		t.Errorf("events %+v", ev)
	}
}

func TestRemovalBlocked(t *testing.T) {
	e := newEnv(t)
	e.apply(base())

	// The removed parts stay as inactive records, which still refer to the
	// category, the templates and the companies.
	rep := e.refused(external.State{})
	for _, k := range []string{"resistors", "resistance", "package", "yageo", "digikey"} {
		wantError(t, rep, k, apierr.CodeBlocked, "")
	}
	if it := item(t, rep, "electronics"); len(it.Errors) != 0 || it.Action != "delete" {
		t.Errorf("parent %+v", it)
	}

	// A category with an inactive part of the source.
	s := base()
	s.Categories = append(s.Categories, external.Category{Key: "other", Path: "c/o.yaml", Name: "Other"})
	s.Parts = append(s.Parts, external.Part{Key: "gone", Path: "p/g.yaml", Name: "Gone", Category: "other"})
	e.apply(s)
	s.Parts = s.Parts[:2]
	e.apply(s)
	s.Categories = s.Categories[:2]
	rep = e.refused(s)
	got := wantError(t, rep, "other", apierr.CodeBlocked, "")
	bl := got.Details["blockers"].([]apierr.Blocker)
	if len(bl) != 1 || bl[0].ObjectType != store.TypePart || bl[0].Count != 1 || bl[0].Sample[0].ID != e.id("gone").Hex() || bl[0].Sample[0].Label != "Gone" {
		t.Errorf("blockers %+v", bl)
	}

	// Partbook data referring to managed data.
	e2 := newEnv(t)
	s = base()
	s.Categories = append(s.Categories, external.Category{Key: "lonely", Path: "c/l.yaml", Name: "Lonely"})
	s.ParameterTemplates = append(s.ParameterTemplates,
		external.ParameterTemplate{Key: "bound", Path: "t/b.yaml", Name: "Bound", Type: "text"},
		external.ParameterTemplate{Key: "valued", Path: "t/v.yaml", Name: "Valued", Type: "text"})
	s.Companies = append(s.Companies, external.Company{Key: "maker", Path: "co/m.yaml", Name: "Maker", IsManufacturer: true})
	e2.apply(s)
	own := must(e2.cat.CreateCategory(e2.ctx, actor, catalog.CategoryCreate{Name: "own"}))(t)
	must(e2.cat.CreateCategory(e2.ctx, actor, catalog.CategoryCreate{Name: "sub", ParentID: ptr(e2.id("lonely").Hex())}))(t)
	must(e2.cat.SetBindings(e2.ctx, actor, own.ID.Hex(), 1, catalog.BindingsPut{Parameters: &[]catalog.BindingInput{{TemplateID: e2.id("bound").Hex(), Required: ptr(true)}}}))(t)
	p := must(e2.parts.Create(e2.ctx, actor, parts.PartCreate{Name: "own", CategoryID: own.ID.Hex(),
		Parameters: []parts.ParameterInput{{TemplateID: e2.id("valued").Hex(), Value: "v"}}}))(t)
	must(e2.src.CreateManufacturerPart(e2.ctx, actor, p.ID, sourcing.ManufacturerPartCreate{CompanyID: e2.id("maker").Hex(), MPN: "x"}))(t)
	rep = e2.refused(base())
	for k, typ := range map[string]string{
		"lonely": store.TypeCategory, "bound": store.TypeCategory, "valued": store.TypePart, "maker": store.TypeManufacturerPart,
	} {
		bl := wantError(t, rep, k, apierr.CodeBlocked, "").Details["blockers"].([]apierr.Blocker)
		if len(bl) != 1 || bl[0].ObjectType != typ || bl[0].Count != 1 {
			t.Errorf("%s blockers %+v", k, bl)
		}
	}
}

// must fails the test on err.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// Changes that are only valid together: an intermediate state would violate a
// unique index or a rule.
func TestChangesValidAsAWhole(t *testing.T) {
	e := newEnv(t)
	s := base()
	s.Categories = append(s.Categories,
		external.Category{Key: "a", Path: "c/a", Name: "Alpha"}, external.Category{Key: "b", Path: "c/b", Name: "Beta"},
		external.Category{Key: "c", Path: "c/c", Name: "Gamma"})
	s.Companies = append(s.Companies,
		external.Company{Key: "acme", Path: "co/a", Name: "Acme", IsManufacturer: true, IsSupplier: true, Aliases: []string{"Ace"}},
		external.Company{Key: "bolt", Path: "co/b", Name: "Bolt", IsManufacturer: true, IsSupplier: true, Aliases: []string{"Nut"}})
	p := part(&s, "r-10k")
	p.ManufacturerParts = append(p.ManufacturerParts,
		external.ManufacturerPart{Key: "m1", Company: "acme", MPN: "ONE"}, external.ManufacturerPart{Key: "m2", Company: "acme", MPN: "TWO"})
	p.SupplierParts = append(p.SupplierParts,
		external.SupplierPart{Key: "s1", Company: "acme", SKU: ptr("S1")}, external.SupplierPart{Key: "s2", Company: "acme", SKU: ptr("S2")})
	e.apply(s)

	// Swaps of template names, sibling category names (with a chain), company
	// names and aliases, mpns and skus.
	s.ParameterTemplates[0].Name, s.ParameterTemplates[1].Name = "Package", "Resistance"
	s.Categories[2].Name, s.Categories[3].Name, s.Categories[4].Name = "beta", "Gamma", "Alpha"
	s.Companies[2].Name, s.Companies[2].Aliases = "Bolt", []string{"Nut"}
	s.Companies[3].Name, s.Companies[3].Aliases = "Ace", []string{"acme"}
	p = part(&s, "r-10k")
	p.ManufacturerParts[1].MPN, p.ManufacturerParts[2].MPN = "TWO", "ONE"
	p.SupplierParts[1].SKU, p.SupplierParts[2].SKU = ptr("S2"), ptr("S1")
	rep := e.apply(s)
	if rep.Summary.Update != 11 {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	if e.doc("a")["name"] != "beta" || e.doc("b")["name"] != "Gamma" || e.doc("bolt")["name"] != "Ace" ||
		e.doc("m1")["mpn"] != "TWO" || e.doc("s2")["sku"] != "S1" {
		t.Errorf("not swapped")
	}
	if keys := e.doc("acme")["nameKeys"].(bson.A); !reflect.DeepEqual(keys, bson.A{"Bolt", "Nut"}) {
		t.Errorf("nameKeys %v", keys)
	}
	if n := len(e.events(bson.D{{Key: "changes.to", Value: bson.D{{Key: "$regex", Value: "parked"}}}})); n != 0 {
		t.Errorf("parked values audited")
	}
	for _, ev := range e.events(bson.D{{Key: "changes.from", Value: bson.D{{Key: "$regex", Value: "parked"}}}}) {
		t.Errorf("parked value audited %+v", ev)
	}
	for _, k := range []string{"a", "resistance", "acme", "m1", "s1"} {
		if e.doc(k)["version"] != int32(2) || len(eventsOf(e, k)) != 2 {
			t.Errorf("%s: more than one write", k)
		}
	}

	// A template's choices together with the values, a part's unit together
	// with packUnit, and a company dropping a role while its parts move away.
	s.ParameterTemplates[1].Choices = []string{"small", "large"}
	part(&s, "r-template").Parameters[0].Value = "small"
	p = part(&s, "r-10k")
	p.Unit, p.SupplierParts[0].PackUnit = ptr("kg"), ptr("g")
	s.Companies[2].IsManufacturer = false
	p.ManufacturerParts[1].Company, p.ManufacturerParts[2].Company = "bolt", "bolt"
	rep = e.apply(s)
	if rep.Failed() || e.doc("acme")["isManufacturer"] != false || e.doc("r-10k")["unit"] != "kg" {
		t.Errorf("report %s", dumpJSON(rep))
	}
}

func TestOutsideChecks(t *testing.T) {
	e := newEnv(t)
	s := base()
	s.Categories = append(s.Categories, external.Category{Key: "other", Path: "c/o", Name: "Other"})
	s.Companies = append(s.Companies, external.Company{Key: "both", Path: "co/b", Name: "Both", IsManufacturer: true, IsSupplier: true})
	s.Parts = append(s.Parts, external.Part{Key: "tp2", Path: "p/tp2", Name: "T2", Category: "resistors", IsTemplate: ptr(true)})
	e.apply(s)
	cat := must(e.cat.CreateCategory(e.ctx, actor, catalog.CategoryCreate{Name: "Own", ParentID: ptr(e.id("electronics").Hex())}))(t)
	must(e.cat.CreateTemplate(e.ctx, actor, catalog.TemplateCreate{Name: "Color", Type: "text"}))(t)
	must(e.src.CreateCompany(e.ctx, actor, sourcing.CompanyCreate{Name: "Mine", Aliases: []string{"Ours"}, IsSupplier: true}))(t)
	// A variant keeps the category of its template part.
	must(e.parts.Create(e.ctx, actor, parts.PartCreate{Name: "v1", CategoryID: e.id("resistors").Hex(), VariantOfID: ptr(e.id("r-template").Hex())}))(t)
	must(e.parts.Create(e.ctx, actor, parts.PartCreate{Name: "v2", CategoryID: e.id("resistors").Hex(), VariantOfID: ptr(e.id("tp2").Hex())}))(t)
	own := must(e.parts.Create(e.ctx, actor, parts.PartCreate{Name: "own", CategoryID: cat.ID.Hex(),
		Parameters: []parts.ParameterInput{{TemplateID: e.id("package").Hex(), Value: "0603"}}}))(t)
	must(e.src.CreateManufacturerPart(e.ctx, actor, own.ID, sourcing.ManufacturerPartCreate{CompanyID: e.id("both").Hex(), MPN: "OWN-1"}))(t)
	must(e.src.CreateSupplierPart(e.ctx, actor, own.ID, sourcing.SupplierPartCreate{CompanyID: e.id("both").Hex(), SKU: ptr("OWN-SKU")}))(t)
	must(e.src.CreateSupplierPart(e.ctx, actor, e.id("r-10k").Hex(), sourcing.SupplierPartCreate{CompanyID: e.id("digikey").Hex(), SKU: ptr("OWN-M"), PackUnit: ptr("mm")}))(t)

	s.ParameterTemplates[1].Choices = []string{"0402"}
	s.ParameterTemplates[0].Name = "color"
	s.Categories = append(s.Categories, external.Category{Key: "clash", Path: "c/x", Name: "OWN", Parent: ptr("electronics")})
	s.Companies[0].Name = "ours"
	part(&s, "r-10k").Unit, part(&s, "r-10k").SupplierParts[0].PackUnit = ptr("kg"), ptr("g")
	part(&s, "r-10k").VariantOf = nil
	part(&s, "r-template").IsTemplate = ptr(false)
	part(&s, "tp2").Category = "other"
	p := part(&s, "r-10k")
	p.ManufacturerParts = append(p.ManufacturerParts, external.ManufacturerPart{Key: "m-clash", Company: "both", MPN: "own-1"})
	p.SupplierParts = append(p.SupplierParts, external.SupplierPart{Key: "s-clash", Company: "both", SKU: ptr("own-sku")})
	rep := e.refused(s)
	wantError(t, rep, "package", apierr.CodeBlocked, "")
	wantError(t, rep, "resistance", apierr.CodeDuplicate, "name")
	wantError(t, rep, "clash", apierr.CodeDuplicate, "name")
	wantError(t, rep, "yageo", apierr.CodeDuplicate, "name")
	wantError(t, rep, "r-10k", apierr.CodeBlocked, "")
	wantError(t, rep, "r-template", apierr.CodeInvalidVariant, "")
	wantError(t, rep, "tp2", apierr.CodeInvalidVariant, "")
	wantError(t, rep, "m-clash", apierr.CodeDuplicate, "mpn")
	wantError(t, rep, "s-clash", apierr.CodeDuplicate, "sku")
	if len(rep.Items) != 10 {
		t.Errorf("items %s", dumpJSON(rep))
	}

	// Company role removal.
	s = base()
	s.Categories = append(s.Categories, external.Category{Key: "other", Path: "c/o", Name: "Other"})
	s.Companies = append(s.Companies, external.Company{Key: "both", Path: "co/b", Name: "Both", IsSupplier: true})
	s.Parts = append(s.Parts, external.Part{Key: "tp2", Path: "p/tp2", Name: "T2", Category: "resistors", IsTemplate: ptr(true)})
	rep = e.refused(s)
	bl := wantError(t, rep, "both", apierr.CodeBlocked, "").Details["blockers"].([]apierr.Blocker)
	if len(bl) != 1 || bl[0].ObjectType != store.TypeManufacturerPart {
		t.Errorf("blockers %+v", bl)
	}
	s.Companies[2].IsSupplier, s.Companies[2].IsManufacturer = false, true
	bl = wantError(t, e.refused(s), "both", apierr.CodeBlocked, "").Details["blockers"].([]apierr.Blocker)
	if len(bl) != 1 || bl[0].ObjectType != store.TypeSupplierPart {
		t.Errorf("blockers %+v", bl)
	}
}

func TestBindingsAreOneWrite(t *testing.T) {
	e := newEnv(t)
	s := base()
	e.apply(s)
	rows := func() map[any]bson.M {
		cur, err := e.st.DB.Collection(store.CategoryParameters).Find(e.ctx, bson.D{})
		if err != nil {
			t.Fatal(err)
		}
		var docs []bson.M
		if err := cur.All(e.ctx, &docs); err != nil {
			t.Fatal(err)
		}
		out := map[any]bson.M{}
		for _, d := range docs {
			out[d["templateId"]] = d
		}
		return out
	}
	old := rows()
	// One binding changes, one goes, one comes.
	s.ParameterTemplates = append(s.ParameterTemplates, external.ParameterTemplate{Key: "new", Path: "t/n", Name: "New", Type: "boolean"})
	s.Categories[1].Parameters = []external.CategoryParameter{{Template: "resistance", Required: ptr(false)}, {Template: "new", Required: ptr(true)}}
	rep := e.apply(s)
	if rep.Summary.Update != 1 || rep.Summary.Create != 1 {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	ev := eventsOf(e, "resistors")
	if len(ev) != 2 || ev[1].Action != "update" || e.doc("resistors")["version"] != int32(2) {
		t.Errorf("events %+v", ev)
	}
	for _, f := range changeFields(ev[1].Changes) {
		if !strings.HasPrefix(f, "parameters[") {
			t.Errorf("change of %s", f)
		}
	}
	now := rows()
	kept := now[e.id("resistance")]
	if len(now) != 2 || kept["_id"] != old[e.id("resistance")]["_id"] || kept["version"] != int32(2) || kept["required"] != false {
		t.Errorf("rows %v", now)
	}
}

// A pair that the checks do not see as equal, though the unique index does
// (see folder): the database still refuses it, without naming a record.
func TestDuplicateKeyFailsTheRequest(t *testing.T) {
	e := newEnv(t)
	s := external.State{ParameterTemplates: []external.ParameterTemplate{
		{Key: "a", Path: "a", Name: "5", Type: "text"}, {Key: "b", Path: "b", Name: "\u0665", Type: "text"},
	}}
	before := e.dump()
	_, previewErr := e.ext.Preview(e.ctx, actor, "repo", noLimit, s)
	_, applyErr := e.ext.Apply(e.ctx, actor, "repo", 1, noLimit, s)
	for _, err := range []error{previewErr, applyErr} {
		if err == nil || apierr.From(err).Code != apierr.CodeDuplicate {
			t.Errorf("error %v", err)
		}
	}
	e.same(before)
}

func TestSeveralErrorsAtOnce(t *testing.T) {
	e := newEnv(t)
	e.apply(base())
	s := base()
	s.Categories[0].Parent = ptr("resistors")
	s.Categories = append(s.Categories,
		external.Category{Key: "Bad Key", Path: "/abs", Name: " x", Parent: ptr("nope"), Parameters: []external.CategoryParameter{{Template: "nope2"}}},
		external.Category{Key: "resistance", Path: "a/../b", Name: "Twin"},
		external.Category{Key: "resistors", Path: "", Name: "Twin"})
	s.ParameterTemplates = append(s.ParameterTemplates, external.ParameterTemplate{Key: "t3", Path: "t", Name: "resistance", Type: "nope"})
	s.Companies = append(s.Companies, external.Company{Key: "c3", Path: "co", Name: "phycomp"})
	p := part(&s, "r-10k")
	p.Category, p.TrackingMode = "nope", ptr("x")
	p.Parameters = []external.ParameterValue{{Template: "package", Value: "9999"}, {Template: "resistance", Value: "1"}, {Template: "gone", Value: "1"}}
	p.ManufacturerParts[0].Company = "digikey"
	p.SupplierParts[0].ManufacturerPart = ptr("nope")
	p.SupplierParts[0].PackUnit = ptr("g")
	s.Parts = append(s.Parts, external.Part{Key: "p3", Path: "p", Name: "p3", Category: "electronics",
		SupplierParts: []external.SupplierPart{{Key: "s3", Company: "digikey", ManufacturerPart: ptr("r-10k-yageo")}}})
	rep := e.refused(s)
	for _, w := range []struct{ key, code, field string }{
		{"electronics", apierr.CodeInvalidParent, "parent"},
		{"Bad Key", apierr.CodeInvalidRequest, "key"},
		{"Bad Key", apierr.CodeInvalidRequest, "path"},
		{"Bad Key", apierr.CodeInvalidRequest, "name"},
		{"Bad Key", apierr.CodeInvalidRequest, "parent"},
		{"Bad Key", apierr.CodeInvalidRequest, "parameters[0].template"},
		{"Bad Key", apierr.CodeInvalidRequest, "parameters[0].required"},
		{"t3", apierr.CodeInvalidRequest, "type"},
		{"t3", apierr.CodeDuplicate, "name"},
		{"c3", apierr.CodeInvalidRequest, "isSupplier"},
		{"c3", apierr.CodeDuplicate, "name"},
		{"r-10k", apierr.CodeInvalidRequest, "category"},
		{"r-10k", apierr.CodeInvalidRequest, "trackingMode"},
		{"r-10k", apierr.CodeInvalidRequest, "parameters[2].template"},
		{"r-10k", apierr.CodeInvalidValue, "parameters[0].value"},
		{"r-10k", apierr.CodeIncompatibleUnit, "parameters[1].unit"},
		{"r-10k-yageo", apierr.CodeInvalidRequest, "company"},
		{"r-10k-dk", apierr.CodeInvalidRequest, "manufacturerPart"},
		{"r-10k-dk", apierr.CodeIncompatibleUnit, "packUnit"},
		{"s3", apierr.CodeInvalidRequest, "manufacturerPart"},
		{"s3", apierr.CodeInvalidRequest, "sku"},
	} {
		wantError(t, rep, w.key, w.code, w.field)
	}
	// The second record of a key and the key of another type.
	var keyErrors []string
	for _, it := range rep.Items {
		for _, x := range it.Errors {
			if x.Field == "key" {
				keyErrors = append(keyErrors, it.Kind+" "+it.Key)
			}
		}
	}
	slices.Sort(keyErrors)
	if want := []string{"categories Bad Key", "categories resistance", "categories resistors", "parameterTemplates resistance"}; !slices.Equal(keyErrors, want) {
		t.Errorf("key errors %v", keyErrors)
	}
	for _, it := range rep.Items {
		if it.Action == "create" && it.ID != "" {
			t.Errorf("failed create has an id: %+v", it)
		}
	}

	// A key stored under another type, and a moved manufacturer part.
	s = base()
	s.Companies = append(s.Companies, external.Company{Key: "resistors", Path: "co", Name: "n", IsSupplier: true})
	moved := part(&s, "r-10k").ManufacturerParts
	part(&s, "r-10k").ManufacturerParts, part(&s, "r-10k").SupplierParts = nil, nil
	part(&s, "r-10k").Key = "r-new"
	part(&s, "r-template").ManufacturerParts = moved
	rep = e.refused(s)
	for _, it := range rep.Items {
		if it.Key == "resistors" && it.Kind == imports.KindCompanies && len(it.Errors) != 1 {
			t.Errorf("company with a category's key: %+v", it)
		}
	}
	wantError(t, rep, "r-10k-yageo", apierr.CodeInvalidRequest, "key")

	for _, name := range []string{"", "Repo", "a..b", strings.Repeat("a", 51)} {
		if _, err := e.ext.Preview(e.ctx, actor, name, noLimit, base()); err == nil || apierr.From(err).Code != apierr.CodeInvalidRequest {
			t.Errorf("source %q: %v", name, err)
		}
	}
}

func TestPreviewMatchesApply(t *testing.T) {
	e := newEnv(t)
	preview := func(s external.State) *external.Report {
		t.Helper()
		before := e.dump()
		rep, err := e.ext.Preview(e.ctx, actor, "repo", noLimit, s)
		if err != nil {
			t.Fatal(err)
		}
		e.same(before)
		return rep
	}
	check := func(s external.State) {
		t.Helper()
		p := preview(s)
		a := e.apply(s)
		if !p.DryRun || a.DryRun || p.Version != p.BaseVersion || a.BaseVersion != p.BaseVersion || p.Summary != a.Summary {
			t.Errorf("preview %s\napply %s", dumpJSON(p), dumpJSON(a))
		}
		for i := range a.Items {
			if a.Items[i].Action == "create" {
				a.Items[i].ID = ""
			}
		}
		if !reflect.DeepEqual(p.Items, a.Items) {
			t.Errorf("preview %s\napply %s", dumpJSON(p.Items), dumpJSON(a.Items))
		}
	}
	check(base())
	s := base()
	s.Parts = s.Parts[:1]
	s.Categories[1].Parameters = s.Categories[1].Parameters[:1]
	s.ParameterTemplates[1].Name = "Case"
	check(s)
}

func TestVersionConflictAndConcurrentApplies(t *testing.T) {
	e := newEnv(t)
	for round, version := range []int{1, 2} {
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := base()
				s.Categories[0].Description = fmt.Sprintf("%d %d", round, i)
				_, errs[i] = e.ext.Apply(e.ctx, actor, "repo", version, noLimit, s)
			}()
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
				continue
			}
			var ae *apierr.Error
			if !errors.As(err, &ae) || ae.Status != 412 || ae.Details["version"] != version+1 {
				t.Errorf("round %d: %v", round, err)
			}
		}
		if won != 1 || e.version("repo") != version+1 {
			t.Fatalf("round %d: %d applies won", round, won)
		}
	}
	before := e.dump()
	_, err := e.ext.Apply(e.ctx, actor, "repo", 2, noLimit, external.State{})
	if err == nil || apierr.From(err).Code != apierr.CodeVersionConflict {
		t.Errorf("stale version: %v", err)
	}
	e.same(before)
}

// A partbook user creating a reference to something an apply deletes: exactly
// one of the two succeeds.
func TestApplyRacesWithNewReference(t *testing.T) {
	e := newEnv(t)
	keep := external.State{Categories: []external.Category{{Key: "keep", Path: "c/k", Name: "Keep"}}}
	full := keep
	full.Categories = append(slices.Clone(keep.Categories), external.Category{Key: "doomed", Path: "c/d", Name: "Doomed"})
	full.ParameterTemplates = []external.ParameterTemplate{{Key: "t", Path: "t", Name: "T", Type: "text"}}
	full.Companies = []external.Company{{Key: "co", Path: "co", Name: "Co", IsSupplier: true}}
	own := must(e.cat.CreateCategory(e.ctx, actor, catalog.CategoryCreate{Name: "own"}))(t)
	ownPart := must(e.parts.Create(e.ctx, actor, parts.PartCreate{Name: "own", CategoryID: own.ID.Hex()}))(t)
	outcomes := map[string]int{}
	for i := range 42 {
		e.apply(full)
		cat, tmpl, co := e.id("doomed").Hex(), e.id("t").Hex(), e.id("co").Hex()
		var wg sync.WaitGroup
		var rep *external.Report
		var applyErr, refErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			rep, applyErr = e.ext.Apply(e.ctx, actor, "repo", e.version("repo"), noLimit, keep)
		}()
		go func() {
			defer wg.Done()
			// The apply is the slower one: delay the reference by 0 to 26 ms,
			// so that either can come first.
			time.Sleep(time.Duration(i/3) * 2 * time.Millisecond)
			switch i % 3 {
			case 0:
				_, refErr = e.parts.Create(e.ctx, actor, parts.PartCreate{Name: fmt.Sprint(i), CategoryID: cat})
			case 1:
				_, refErr = e.parts.Create(e.ctx, actor, parts.PartCreate{Name: fmt.Sprint(i), CategoryID: own.ID.Hex(),
					Parameters: []parts.ParameterInput{{TemplateID: tmpl, Value: "v"}}})
			default:
				_, refErr = e.src.CreateSupplierPart(e.ctx, actor, ownPart.ID, sourcing.SupplierPartCreate{CompanyID: co, SKU: ptr(fmt.Sprint(i))})
			}
		}()
		wg.Wait()
		if applyErr != nil {
			t.Fatal(applyErr)
		}
		applied := !rep.Failed()
		if applied == (refErr == nil) {
			t.Fatalf("round %d: applied %v, reference error %v", i, applied, refErr)
		}
		outcomes[fmt.Sprint(i%3, applied)]++
		if refErr == nil {
			// Remove the new reference for the next round.
			for _, c := range []string{store.Parts, store.SupplierParts} {
				if _, err := e.st.DB.Collection(c).DeleteMany(e.ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: bsonID(t, ownPart.ID)}}}}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Log("outcomes by (kind, applied):", outcomes)
}

func bsonID(t *testing.T, s string) bson.ObjectID {
	t.Helper()
	id, err := bson.ObjectIDFromHex(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMoveWithOutsideDescendants(t *testing.T) {
	e := newEnv(t)
	s := external.State{Categories: []external.Category{
		{Key: "a", Path: "c/a", Name: "A"}, {Key: "b", Path: "c/b", Name: "B"},
		{Key: "m", Path: "c/m", Name: "M", Parent: ptr("a")}, {Key: "n", Path: "c/n", Name: "N", Parent: ptr("m")},
	}}
	e.apply(s)
	o1 := must(e.cat.CreateCategory(e.ctx, actor, catalog.CategoryCreate{Name: "o1", ParentID: ptr(e.id("n").Hex())}))(t)
	o2 := must(e.cat.CreateCategory(e.ctx, actor, catalog.CategoryCreate{Name: "o2", ParentID: ptr(o1.ID.Hex())}))(t)
	s.Categories[2].Parent = ptr("b")
	rep := e.apply(s)
	if rep.Summary != (external.Summary{Update: 1, Unchanged: 3}) {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	chain := []bson.ObjectID{e.id("b"), e.id("m"), e.id("n"), o1.ID, o2.ID}
	for i, id := range chain[2:] {
		c := must(e.cat.GetCategory(e.ctx, id.Hex()))(t)
		if !slices.Equal(c.AncestorIDs, chain[:i+2]) {
			t.Errorf("%s ancestors %v, want %v", c.Name, c.AncestorIDs, chain[:i+2])
		}
		if c.Version != 1 || len(e.events(bson.D{{Key: "objectId", Value: id.Hex()}})) != 1 {
			t.Errorf("%s was not rewritten silently", c.Name)
		}
	}
}

func TestOthersUntouched(t *testing.T) {
	e := newEnv(t)
	other := external.State{Categories: []external.Category{{Key: "electronics", Path: "x", Name: "Theirs"}}}
	if rep := e.run("other", other); rep.Failed() {
		t.Fatal(dumpJSON(rep))
	}
	own := must(e.cat.CreateCategory(e.ctx, actor, catalog.CategoryCreate{Name: "own"}))(t)
	must(e.parts.Create(e.ctx, actor, parts.PartCreate{Name: "own", CategoryID: own.ID.Hex()}))(t)
	must(e.src.CreateCompany(e.ctx, actor, sourcing.CompanyCreate{Name: "own", IsSupplier: true}))(t)
	before := e.dump()
	e.apply(base())
	s := base()
	s.Parts = nil
	e.apply(s)
	after := e.dump()
	for c, docs := range before {
		for _, d := range docs {
			if c != store.ExternalSources && !slices.Contains(after[c], d) {
				t.Errorf("%s changed: %s", c, d)
			}
		}
	}
	if e.version("other") != 2 {
		t.Errorf("other source version")
	}
}

// The events of an apply are inserted in (objectType, objectId) order: in
// another order a large transaction can exceed its lifetime (see
// store.WriteManaged).
func TestAuditInsertOrder(t *testing.T) {
	e := newEnv(t)
	e.apply(base())
	cur, err := e.st.DB.Collection(store.AuditEvents).Find(e.ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatal(err)
	}
	var events []store.AuditEvent
	if err := cur.All(e.ctx, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 10 || !slices.IsSortedFunc(events, func(a, b store.AuditEvent) int {
		return cmp.Or(cmp.Compare(a.ObjectType, b.ObjectType), cmp.Compare(a.ObjectID, b.ObjectID))
	}) {
		t.Errorf("events %s", dumpJSON(events))
	}
}

// The key of a deleted record is free only after the apply that deletes it,
// as docs/external-sources.md says.
func TestKeyOfADeletedRecordAndAnotherType(t *testing.T) {
	e := newEnv(t)
	s := base()
	s.Categories = append(s.Categories, external.Category{Key: "spare", Path: "c/spare.yaml", Name: "Spare"})
	e.apply(s)

	next := base()
	next.Companies = append(next.Companies, external.Company{Key: "spare", Path: "co/spare.yaml", Name: "Spare", IsSupplier: true})
	// Two items have the key: the category that would go and the new company.
	rep := e.refused(next)
	i := slices.IndexFunc(rep.Items, func(it external.Item) bool { return it.Key == "spare" && it.Kind == imports.KindCompanies })
	if i < 0 || len(rep.Items[i].Errors) != 1 || rep.Items[i].Errors[0].Field != "key" ||
		rep.Items[i].Errors[0].Details["fieldCode"] != "duplicate" {
		t.Fatalf("report %s", dumpJSON(rep))
	}

	// The workaround: apply without both, then with the new record.
	e.apply(base())
	e.apply(next)
	if d := e.doc("spare"); d == nil || d["isSupplier"] != true {
		t.Errorf("company %v", d)
	}
}

// Two categories change places in the tree, keeping names that are only unique
// because of their parents: in between, two siblings would have one name.
func TestCategoriesSwapParents(t *testing.T) {
	for name, names := range map[string]struct{ before, after [2]string }{
		"parents only":     {[2]string{"Same", "Same"}, [2]string{"Same", "Same"}},
		"parents and name": {[2]string{"One", "Two"}, [2]string{"Two", "One"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			s := base()
			n := len(s.Categories)
			s.Categories = append(s.Categories,
				external.Category{Key: "left", Path: "c/l", Name: "Left"},
				external.Category{Key: "right", Path: "c/r", Name: "Right"},
				external.Category{Key: "a", Path: "c/a", Name: names.before[0], Parent: ptr("left")},
				external.Category{Key: "b", Path: "c/b", Name: names.before[1], Parent: ptr("right")},
				external.Category{Key: "below", Path: "c/below", Name: "Below", Parent: ptr("a")})
			e.apply(s)

			a, b := &s.Categories[n+2], &s.Categories[n+3]
			a.Parent, b.Parent = ptr("right"), ptr("left")
			a.Name, b.Name = names.after[0], names.after[1]
			if rep := e.apply(s); rep.Summary.Update != 2 {
				t.Fatalf("report %s", dumpJSON(rep))
			}
			for i, c := range []struct{ key, parent string }{{"a", "right"}, {"b", "left"}} {
				d := e.doc(c.key)
				if d["parentId"] != e.id(c.parent) || d["name"] != names.after[i] || d["version"] != int32(2) {
					t.Errorf("%s: %v", c.key, d)
				}
			}
			if got := e.doc("below")["ancestorIds"].(bson.A); !reflect.DeepEqual(got, bson.A{e.id("right"), e.id("a")}) {
				t.Errorf("ancestors %v", got)
			}
		})
	}
}

// Of two first applies of a new source at the same time, one writes its state
// and the other is told to start over.
func TestConcurrentFirstApplies(t *testing.T) {
	e := newEnv(t)
	// Several sources, as one race does not take every path.
	for round := range 20 {
		source := fmt.Sprintf("new%d", round)
		states := [2]external.State{}
		for i := range states {
			// Nothing in common, so that a mix of the two would be stored.
			id := fmt.Sprintf("%d-%d", round, i)
			states[i] = external.State{
				Categories: []external.Category{{Key: "cat-" + id, Path: "c", Name: "Cat " + id}},
				Companies:  []external.Company{{Key: "co-" + id, Path: "co", Name: "Co " + id, IsSupplier: true}},
			}
		}
		var wg sync.WaitGroup
		var errs [2]error
		var reps [2]*external.Report
		start := make(chan struct{})
		for i := range states {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				reps[i], errs[i] = e.ext.Apply(e.ctx, actor, source, 1, noLimit, states[i])
			}()
		}
		close(start)
		wg.Wait()

		winner := slices.Index(errs[:], nil)
		if winner < 0 || errs[1-winner] == nil {
			t.Fatalf("%s: errors %v", source, errs)
		}
		var ae *apierr.Error
		if !errors.As(errs[1-winner], &ae) || ae.Code != apierr.CodeVersionConflict || ae.Details["version"] != 2 {
			t.Fatalf("%s: loser got %v", source, errs[1-winner])
		}
		if reps[winner].Failed() || e.version(source) != 2 {
			t.Fatalf("%s: report %s", source, dumpJSON(reps[winner]))
		}
		var keys []string
		for _, coll := range []string{store.Categories, store.Companies} {
			cur, err := e.st.DB.Collection(coll).Find(e.ctx, bson.D{{Key: "managedBy.source", Value: source}})
			if err != nil {
				t.Fatal(err)
			}
			var docs []struct {
				ManagedBy store.ManagedBy `bson:"managedBy"`
			}
			if err := cur.All(e.ctx, &docs); err != nil {
				t.Fatal(err)
			}
			for _, d := range docs {
				keys = append(keys, d.ManagedBy.Key)
			}
		}
		id := fmt.Sprintf("%d-%d", round, winner)
		if !slices.Equal(keys, []string{"cat-" + id, "co-" + id}) {
			t.Fatalf("%s: stored %v, winner %d", source, keys, winner)
		}
	}
}

// A document that changed between the read and the write of an apply is not
// overwritten or deleted.
func TestWriteManagedVersionCondition(t *testing.T) {
	e := newEnv(t)
	e.apply(base())
	id := e.id("yageo")
	coll := e.st.DB.Collection(store.Companies)
	var read sourcing.Company
	if err := coll.FindOne(e.ctx, bson.D{{Key: "_id", Value: id}}).Decode(&read); err != nil {
		t.Fatal(err)
	}
	// Someone else writes.
	if _, err := coll.UpdateOne(e.ctx, bson.D{{Key: "_id", Value: id}}, bson.D{
		{Key: "$set", Value: bson.D{{Key: "description", Value: "newer"}}},
		{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}},
	}); err != nil {
		t.Fatal(err)
	}
	before := e.dump()
	for name, w := range map[string]struct {
		action string
		after  bool
		park   bson.D
	}{
		"replace":            {action: store.ActionUpdate, after: true},
		"park and replace":   {action: store.ActionUpdate, after: true, park: bson.D{{Key: "name", Value: "parked"}}},
		"deactivation write": {action: store.ActionDeactivate, after: true},
		"delete":             {action: store.ActionDelete},
	} {
		old, next := read, read
		next.Description = "older"
		write := store.ManagedWrite{Kind: sourcing.CompanyKind, Action: w.action, Before: &old, Park: w.park}
		if w.after {
			write.After = &next
		}
		err := e.st.WithTransaction(e.ctx, func(ctx context.Context) error {
			return e.st.WriteManaged(ctx, actor, "repo", []store.ManagedWrite{write})
		})
		if err == nil || !strings.Contains(err.Error(), "applied to 0 of 1") {
			t.Errorf("%s: %v", name, err)
		}
		e.same(before)
	}
}
