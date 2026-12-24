package external_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// keysOf are the records of s by key, to set their adopt fields.
func keysOf(s *external.State) map[string]**external.Adopt {
	out := map[string]**external.Adopt{}
	for i := range s.Categories {
		out[s.Categories[i].Key] = &s.Categories[i].Adopt
	}
	for i := range s.ParameterTemplates {
		out[s.ParameterTemplates[i].Key] = &s.ParameterTemplates[i].Adopt
	}
	for i := range s.Companies {
		out[s.Companies[i].Key] = &s.Companies[i].Adopt
	}
	for i := range s.Parts {
		p := &s.Parts[i]
		out[p.Key] = &p.Adopt
		for j := range p.ManufacturerParts {
			out[p.ManufacturerParts[j].Key] = &p.ManufacturerParts[j].Adopt
		}
		for j := range p.SupplierParts {
			out[p.SupplierParts[j].Key] = &p.SupplierParts[j].Adopt
		}
	}
	return out
}

// released applies s and then hands its objects to partbook, which gives
// partbook data with known content. It returns s with every record adopting
// its object.
func (e *env) released(s external.State) external.State {
	e.t.Helper()
	e.apply(s)
	byKey := map[string]*external.Adopt{}
	for id, d := range e.raw() {
		if by, ok := d["managedBy"].(bson.D); ok {
			for _, f := range by {
				if f.Key == "key" {
					byKey[f.Value.(string)] = &external.Adopt{ID: id.Hex(), Version: int(d["version"].(int32))}
				}
			}
		}
	}
	for key, adopt := range keysOf(&s) {
		*adopt = byKey[key]
	}
	for _, c := range collections {
		_, err := e.st.DB.Collection(c).UpdateMany(e.ctx, bson.D{{Key: "managedBy.source", Value: "repo"}},
			bson.D{{Key: "$unset", Value: bson.D{{Key: "managedBy", Value: ""}}}})
		if err != nil {
			e.t.Fatal(err)
		}
	}
	return s
}

// raw is every stored object by id.
func (e *env) raw() map[bson.ObjectID]bson.M {
	e.t.Helper()
	out := map[bson.ObjectID]bson.M{}
	for _, c := range collections {
		cur, err := e.st.DB.Collection(c).Find(e.ctx, bson.D{})
		if err != nil {
			e.t.Fatal(err)
		}
		var docs []bson.M
		if err := cur.All(e.ctx, &docs); err != nil {
			e.t.Fatal(err)
		}
		for _, d := range docs {
			delete(d, "refLock")
			out[d["_id"].(bson.ObjectID)] = d
		}
	}
	return out
}

// content is what an adoption must not change.
func content(d bson.M) bson.M {
	c := bson.M{}
	for k, v := range d {
		if k != "version" && k != "updatedAt" && k != "updatedBy" && k != "managedBy" {
			c[k] = v
		}
	}
	return c
}

func TestAdopt(t *testing.T) {
	e := newEnv(t)
	s := e.released(base())
	before, rows, events := e.raw(), e.dump()[store.CategoryParameters], len(e.events(bson.D{}))
	version := e.version("repo")

	stored := e.dump()
	preview, err := e.ext.Preview(e.ctx, actor, "repo", 0, s)
	if err != nil {
		t.Fatal(err)
	}
	e.same(stored)
	if preview.Summary != (external.Summary{Adopt: 10}) || preview.Removals != 0 {
		t.Fatalf("preview %s", dumpJSON(preview))
	}

	rep := e.apply(s)
	if rep.Summary != preview.Summary || rep.Version != version+1 {
		t.Fatalf("apply %s", dumpJSON(rep))
	}
	for _, it := range rep.Items {
		if it.Action != external.ActionAdopt || len(it.Changes) != 0 || it.ID != (*keysOf(&s)[it.Key]).ID {
			t.Errorf("item %s", dumpJSON(it))
		}
	}
	after := e.raw()
	if len(after) != len(before) {
		t.Fatalf("%d objects, were %d", len(after), len(before))
	}
	for id, d := range after {
		if !reflect.DeepEqual(content(d), content(before[id])) || d["version"].(int32) != before[id]["version"].(int32)+1 || d["managedBy"] == nil {
			t.Errorf("object %v\nbefore %v", d, before[id])
		}
	}
	if got := e.dump()[store.CategoryParameters]; !slices.Equal(got, rows) {
		t.Errorf("binding rows changed: %v", got)
	}
	added := e.events(bson.D{})[events:]
	if len(added) != 10 {
		t.Fatalf("%d events", len(added))
	}
	for _, ev := range added {
		if ev.Action != store.ActionUpdate || len(ev.Changes) == 0 {
			t.Errorf("event %+v", ev)
		}
		for _, c := range ev.Changes {
			if !strings.HasPrefix(c.Field, "managedBy") || c.From != nil {
				t.Errorf("change %+v", c)
			}
		}
	}

	// adopt has no effect once the object is the source's, stale version and all.
	for _, keep := range []bool{true, false} {
		next := s
		if !keep {
			next = base()
		}
		stored = e.dump()
		if rep := e.apply(next); rep.Summary != (external.Summary{Unchanged: 10}) || rep.Version != version+1 {
			t.Errorf("adopt kept %v: %s", keep, dumpJSON(rep))
		}
		e.same(stored)
	}

	// An adopted part that is removed is deactivated like any other.
	s.Parts = s.Parts[:1]
	if rep := e.apply(s); rep.Summary.Deactivate != 3 || e.doc("r-10k")["status"] != store.StatusInactive {
		t.Errorf("removal %s", dumpJSON(rep))
	}
}

func TestAdoptRefused(t *testing.T) {
	e := newEnv(t)
	s := e.released(base())
	other := external.State{Companies: []external.Company{{Key: "theirs", Path: "t", Name: "Theirs", IsSupplier: true}}}
	if rep := e.run("other", other); rep.Failed() {
		t.Fatal(dumpJSON(rep))
	}
	theirs, err := e.st.DB.Collection(store.Companies).FindOne(e.ctx, bson.D{{Key: "managedBy.source", Value: "other"}}).Raw()
	if err != nil {
		t.Fatal(err)
	}
	clone := func() external.State {
		c := base()
		from := keysOf(&s)
		for key, adopt := range keysOf(&c) {
			a := **from[key]
			*adopt = &a
		}
		return c
	}
	adopt := func(s *external.State, key string) *external.Adopt { return *keysOf(s)[key] }

	// errors, when not 0, is how many the report has: a failed version adds no
	// others. An object that is not taken also still holds its name.
	for name, c := range map[string]struct {
		change           func(*external.State)
		key, code, field string
		errors           int
	}{
		"does not exist": {func(s *external.State) { adopt(s, "digikey").ID = bson.NewObjectID().Hex() },
			"digikey", apierr.CodeNotFound, "adopt.id", 0},
		"another type": {func(s *external.State) {
			adopt(s, "package").ID = adopt(s, "digikey").ID
			adopt(s, "digikey").ID = bson.NewObjectID().Hex()
		},
			"package", apierr.CodeNotFound, "adopt.id", 0},
		"another source": {func(s *external.State) { adopt(s, "digikey").ID = theirs.Lookup("_id").ObjectID().Hex() },
			"digikey", apierr.CodeManagedExternally, "adopt.id", 0},
		"changed": {func(s *external.State) { adopt(s, "yageo").Version = 7 },
			"yageo", apierr.CodeVersionConflict, "adopt.version", 1},
		"changed part": {func(s *external.State) { adopt(s, "r-10k").Version = 7 },
			"r-10k", apierr.CodeVersionConflict, "adopt.version", 1},
		"changed category": {func(s *external.State) { adopt(s, "electronics").Version = 7 },
			"electronics", apierr.CodeVersionConflict, "adopt.version", 1},
		"malformed": {func(s *external.State) { adopt(s, "digikey").ID = "123" },
			"digikey", apierr.CodeInvalidRequest, "adopt.id", 0},
		"no version": {func(s *external.State) { adopt(s, "digikey").Version = 0 },
			"digikey", apierr.CodeInvalidRequest, "adopt.version", 1},
		"twice": {func(s *external.State) { adopt(s, "digikey").ID = adopt(s, "yageo").ID },
			"digikey", apierr.CodeInvalidRequest, "adopt.id", 0},
		"part number of another part": {func(s *external.State) {
			p, t := part(s, "r-10k"), part(s, "r-template")
			t.ManufacturerParts, p.ManufacturerParts = p.ManufacturerParts, nil
			p.SupplierParts[0].ManufacturerPart = nil
		}, "r-10k-yageo", apierr.CodeInvalidRequest, "adopt.id", 1},
		"supplier part of another part": {func(s *external.State) {
			p, t := part(s, "r-10k"), part(s, "r-template")
			t.SupplierParts, p.SupplierParts = p.SupplierParts, nil
			t.SupplierParts[0].ManufacturerPart, t.SupplierParts[0].PackUnit = nil, nil
		}, "r-10k-dk", apierr.CodeInvalidRequest, "adopt.id", 1},
	} {
		t.Run(name, func(t *testing.T) {
			e.t = t
			next := clone()
			c.change(&next)
			rep := e.refused(next)
			wantError(t, rep, c.key, c.code, c.field)
			if c.errors != 0 && rep.Summary.Errors != c.errors {
				t.Errorf("%d errors, want %d: %s", rep.Summary.Errors, c.errors, dumpJSON(rep))
			}
			if it := item(t, rep, c.key); c.code == apierr.CodeNotFound && (it.Action != external.ActionAdopt || it.ID != "") {
				t.Errorf("item %s", dumpJSON(it))
			}
		})
	}
	e.t = t

	next := clone()
	adopt(&next, "yageo").Version = 7
	got := wantError(t, e.refused(next), "yageo", apierr.CodeVersionConflict, "adopt.version")
	if got.Details["version"] != 1 || !strings.Contains(got.Message, "7") || !strings.Contains(got.Message, "since it was exported") {
		t.Errorf("error %+v", got)
	}
	next = clone()
	adopt(&next, "digikey").ID = theirs.Lookup("_id").ObjectID().Hex()
	if d := wantError(t, e.refused(next), "digikey", apierr.CodeManagedExternally, "").Details; d["managedBy"] == nil {
		t.Errorf("details %v", d)
	}

	// Inactive objects are not taken over.
	mp := must(e.src.GetManufacturerPart(e.ctx, adopt(&s, "r-10k-yageo").ID))(t)
	must(e.src.SetManufacturerPartStatus(e.ctx, actor, mp.ID.Hex(), mp.Version, store.StatusInactive))(t)
	next = clone()
	adopt(&next, "r-10k-yageo").Version = 2
	rep := e.refused(next)
	wantError(t, rep, "r-10k-yageo", apierr.CodeInvalidRequest, "adopt.id")
	if rep.Summary.Errors != 1 {
		t.Errorf("errors %s", dumpJSON(rep))
	}
}

func TestAdoptKeys(t *testing.T) {
	e := newEnv(t)
	s := e.released(base())
	e.apply(s)

	// A known key with another id, and a managed object under another key.
	next := base()
	next.Companies[0].Adopt = &external.Adopt{ID: bson.NewObjectID().Hex(), Version: 1}
	wantError(t, e.refused(next), "yageo", apierr.CodeInvalidRequest, "adopt.id")
	next = base()
	next.Companies[1].Key, next.Companies[1].Adopt = "other-key", s.Companies[1].Adopt
	next.Parts[1].SupplierParts[0].Company = "other-key"
	got := wantError(t, e.refused(next), "other-key", apierr.CodeInvalidRequest, "adopt.id")
	if !strings.Contains(got.Message, "digikey") {
		t.Errorf("message %q", got.Message)
	}
}

func TestAdoptWithChanges(t *testing.T) {
	e := newEnv(t)
	s := e.released(base())
	before := e.raw()

	s.Companies[0].Name, s.Companies[1].Name = s.Companies[1].Name, s.Companies[0].Name
	s.Companies[0].Aliases = nil
	s.ParameterTemplates[0].Name, s.ParameterTemplates[1].Name = "Package", "Resistance"
	s.Categories[0].Name, s.Categories[1].Name = "Resistors", "Electronics"
	// The tree is turned around, with the bindings.
	s.Categories[0].Parent, s.Categories[1].Parent = ptr("resistors"), nil
	s.Categories[0].Parameters = []external.CategoryParameter{{Template: "package", Required: ptr(true)}}
	s.Categories[1].Parameters = s.Categories[1].Parameters[:1]
	s.Parts[0].Name = "Template"
	s.Parts[1].ManufacturerParts[0].MPN = "NEW"
	s.Parts[1].SupplierParts[0].SKU = ptr("NEW-SKU")

	rep := e.apply(s)
	if rep.Summary != (external.Summary{Adopt: 10}) {
		t.Fatalf("report %s", dumpJSON(rep))
	}
	if got := changeFields(item(t, rep, "yageo").Changes); !slices.Equal(got, []string{"aliases[0]", "name"}) {
		t.Errorf("company changes %v", got)
	}
	if got := changeFields(item(t, rep, "package").Changes); !slices.Equal(got, []string{"name"}) {
		t.Errorf("template changes %v", got)
	}
	if got := changeFields(item(t, rep, "electronics").Changes); !slices.Contains(got, "parent") ||
		!slices.Contains(got, "parameters[0].template") {
		t.Errorf("category changes %v", got)
	}
	for key, adopt := range keysOf(&s) {
		if e.id(key).Hex() != (*adopt).ID || !reflect.DeepEqual(e.doc(key)["createdAt"], before[e.id(key)]["createdAt"]) {
			t.Errorf("%s moved", key)
		}
	}
	child := e.doc("electronics")
	if child["ancestorIds"].(bson.A)[0] != e.id("resistors") {
		t.Errorf("ancestors %v", child["ancestorIds"])
	}
	if n := len(e.dump()[store.CategoryParameters]); n != 2 {
		t.Errorf("%d binding rows", n)
	}
	if rep := e.apply(s); rep.Summary != (external.Summary{Unchanged: 10}) {
		t.Errorf("again %s", dumpJSON(rep))
	}
}

func TestAdoptLeavesTheRest(t *testing.T) {
	e := newEnv(t)
	s := e.released(base())
	p := part(&s, "r-10k")
	// The part numbers of the part stay with partbook, and new ones beside them.
	p.ManufacturerParts, p.SupplierParts = nil, nil
	yageo := s.Companies[0].Adopt.ID
	old := must(e.src.CreateManufacturerPart(e.ctx, actor, p.Adopt.ID, sourcing.ManufacturerPartCreate{CompanyID: yageo, MPN: "old"}))(t)
	must(e.src.SetManufacturerPartStatus(e.ctx, actor, old.ID.Hex(), 1, store.StatusInactive))(t)
	before := e.raw()
	e.apply(s)
	after := e.raw()
	untouched := 0
	for id, d := range after {
		if d["managedBy"] == nil {
			untouched++
			if !reflect.DeepEqual(d, before[id]) {
				t.Errorf("changed %v", d)
			}
		}
	}
	if untouched != 3 {
		t.Errorf("%d objects of partbook", untouched)
	}

	// They block what would break them, as for any object of the source.
	s.Companies[0].IsManufacturer, s.Companies[0].IsSupplier = false, true
	wantError(t, e.refused(s), "yageo", apierr.CodeBlocked, "")
}

func (e *env) renameCompany(id string, version int, name string) error {
	_, err := e.src.UpdateCompany(context.Background(), actor, id, version, sourcing.CompanyPatch{Name: optional.Of(name)})
	return err
}

func code(err error) string {
	if err == nil {
		return ""
	}
	return apierr.From(err).Code
}

func companyState(keys []string, ids []string) external.State {
	var s external.State
	for i, k := range keys {
		s.Companies = append(s.Companies, external.Company{Key: k, Path: k, Name: k, IsSupplier: true,
			Adopt: &external.Adopt{ID: ids[i], Version: 1}})
	}
	return s
}

func (e *env) newCompany(name string) string {
	e.t.Helper()
	return must(e.src.CreateCompany(e.ctx, actor, sourcing.CompanyCreate{Name: name, IsSupplier: true}))(e.t).ID.Hex()
}

func TestAdoptAndEditsInBothOrders(t *testing.T) {
	e := newEnv(t)
	id := e.newCompany("a")

	// An edit first: the adoption fails.
	if err := e.renameCompany(id, 1, "edited"); err != nil {
		t.Fatal(err)
	}
	s := companyState([]string{"a"}, []string{id})
	wantError(t, e.refused(s), "a", apierr.CodeVersionConflict, "adopt.version")

	// The adoption first: the edit fails.
	s.Companies[0].Adopt.Version = 2
	e.apply(s)
	if got := code(e.renameCompany(id, 2, "x")); got != apierr.CodeVersionConflict {
		t.Errorf("old version: %s", got)
	}
	if got := code(e.renameCompany(id, 3, "x")); got != apierr.CodeManagedExternally {
		t.Errorf("current version: %s", got)
	}

	// An edit that commits while the adoption runs.
	held := e.newCompany("b")
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		done <- e.st.WithTransaction(context.Background(), func(ctx context.Context) error {
			_, err := e.st.DB.Collection(store.Companies).UpdateOne(ctx, bson.D{{Key: "_id", Value: bsonID(t, held)}},
				bson.D{{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}})
			once.Do(func() { close(locked) })
			<-release
			return err
		})
	}()
	<-locked
	time.AfterFunc(300*time.Millisecond, func() { close(release) })
	s.Companies = append(s.Companies, companyState([]string{"b"}, []string{held}).Companies...)
	rep := e.run("repo", s)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantError(t, rep, "b", apierr.CodeVersionConflict, "adopt.version")
}

func TestAdoptRacesWithEdit(t *testing.T) {
	e := newEnv(t)
	var keys, ids []string
	outcomes := map[bool]int{}
	for i := range 30 {
		key := fmt.Sprintf("co%d", i)
		id := e.newCompany(key)
		s := companyState(append(slices.Clone(keys), key), append(slices.Clone(ids), id))
		var wg sync.WaitGroup
		var rep *external.Report
		var applyErr, editErr error
		wg.Add(2)
		version := e.version("repo")
		go func() {
			defer wg.Done()
			rep, applyErr = e.ext.Apply(e.ctx, actor, "repo", version, noLimit, s)
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i%10) * time.Millisecond)
			editErr = e.renameCompany(id, 1, key+" edited")
		}()
		wg.Wait()
		if applyErr != nil {
			t.Fatal(applyErr)
		}
		adopted := !rep.Failed()
		outcomes[adopted]++
		switch {
		case adopted:
			if c := code(editErr); c != apierr.CodeVersionConflict && c != apierr.CodeManagedExternally {
				t.Fatalf("round %d: adopted, edit: %v", i, editErr)
			}
			keys, ids = append(keys, key), append(ids, id)
		case editErr != nil:
			t.Fatalf("round %d: neither: %s, %v", i, dumpJSON(rep), editErr)
		default:
			wantError(t, rep, key, apierr.CodeVersionConflict, "adopt.version")
		}
	}
	t.Log("outcomes by adopted:", outcomes)
}

func TestTwoSourcesAdoptTheSameObject(t *testing.T) {
	e := newEnv(t)
	sources := []string{"one", "two"}
	owned := map[string][2][]string{}
	for i := range 20 {
		key := fmt.Sprintf("co%d", i)
		id := e.newCompany(key)
		var wg sync.WaitGroup
		var reps [2]*external.Report
		var errs [2]error
		for j, source := range sources {
			wg.Add(1)
			version := e.version(source)
			s := companyState(append(slices.Clone(owned[source][0]), key), append(slices.Clone(owned[source][1]), id))
			go func() {
				defer wg.Done()
				reps[j], errs[j] = e.ext.Apply(e.ctx, actor, source, version, noLimit, s)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs[0], errs[1]); err != nil {
			t.Fatal(err)
		}
		if reps[0].Failed() == reps[1].Failed() {
			t.Fatalf("round %d: %s %s", i, dumpJSON(reps[0]), dumpJSON(reps[1]))
		}
		for j, source := range sources {
			if reps[j].Failed() {
				wantError(t, reps[j], key, apierr.CodeManagedExternally, "adopt.id")
			} else {
				o := owned[source]
				owned[source] = [2][]string{append(o[0], key), append(o[1], id)}
			}
		}
	}
}

func TestWriteManagedAdoptionGuard(t *testing.T) {
	e := newEnv(t)
	mine := &store.ManagedBy{Source: "repo", Key: "k"}
	doc := func(by *store.ManagedBy) *parts.Part {
		return &parts.Part{Meta: store.Meta{ID: bson.NewObjectID(), Version: 1, ManagedBy: by}}
	}
	for name, w := range map[string]store.ManagedWrite{
		"not marked":     {Action: store.ActionUpdate, Before: doc(nil), After: doc(mine)},
		"another source": {Action: store.ActionUpdate, Before: doc(&store.ManagedBy{Source: "x"}), After: doc(mine), Adopt: true},
		"own":            {Action: store.ActionUpdate, Before: doc(mine), After: doc(mine), Adopt: true},
		"released":       {Action: store.ActionUpdate, Before: doc(nil), After: doc(nil), Adopt: true},
		"create":         {Action: store.ActionCreate, After: doc(mine), Adopt: true},
		"delete":         {Action: store.ActionDelete, Before: doc(nil), Adopt: true},
	} {
		w.Kind = parts.PartKind
		err := e.st.WithTransaction(e.ctx, func(ctx context.Context) error {
			return e.st.WriteManaged(ctx, actor, "repo", []store.ManagedWrite{w})
		})
		if err == nil || !strings.HasPrefix(err.Error(), "store:") || strings.Contains(err.Error(), "applied to") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
