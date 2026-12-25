package catalog

import (
	"context"
	"fmt"
	"reflect"
	"sort"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/store"
)

// CategoryParameter is a document of the categoryParameters collection: one
// template bound by one category.
type CategoryParameter struct {
	store.Meta `bson:",inline"`
	CategoryID bson.ObjectID `bson:"categoryId"`
	TemplateID bson.ObjectID `bson:"templateId"`
	Required   bool          `bson:"required"`
}

// BindingInput is one entry of BindingsPut.Parameters.
type BindingInput struct {
	TemplateID string `json:"templateId"`
	Required   *bool  `json:"required"`
}

// BindingsPut is the input of SetBindings (PUT /categories/{id}/parameters).
// Parameters replaces the category's own bindings entirely; an empty list
// removes them all. A nil Parameters (field absent) is a 400.
type BindingsPut struct {
	Version    *int            `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Parameters *[]BindingInput `json:"parameters"`
}

// EffectiveParameterView is one entry of the effective parameter list.
type EffectiveParameterView struct {
	TemplateID    string `json:"templateId"`
	Required      bool   `json:"required"`
	DefinedIn     string `json:"definedIn"`
	RequiredSetIn string `json:"requiredSetIn"`
	Own           bool   `json:"own"`
}

// BindingsView is the response of GET and PUT /categories/{id}/parameters.
type BindingsView struct {
	CategoryID string                   `json:"categoryId"`
	Version    int                      `json:"version"` // the category's version
	Items      []EffectiveParameterView `json:"items"`
}

// EffectiveParameters returns the effective parameter templates of c: the
// bindings of its ancestor chain (root first) combined by
// domain.EffectiveParameters. Parts use it to learn which templates
// and required flags apply to their category.
func (s *Service) EffectiveParameters(ctx context.Context, c *Category) ([]domain.Effective, error) {
	chain := append(append([]bson.ObjectID{}, c.AncestorIDs...), c.ID)
	cur, err := s.st.DB.Collection(store.CategoryParameters).Find(ctx, bson.D{{Key: "categoryId", Value: bson.D{{Key: "$in", Value: chain}}}})
	if err != nil {
		return nil, err
	}
	var rows []CategoryParameter
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	byCat := map[bson.ObjectID][]domain.Binding{}
	tmplIDs := make([]bson.ObjectID, 0, len(rows))
	for _, r := range rows {
		byCat[r.CategoryID] = append(byCat[r.CategoryID], domain.Binding{TemplateID: r.TemplateID.Hex(), Required: r.Required})
		tmplIDs = append(tmplIDs, r.TemplateID)
	}
	names, err := s.templateNames(ctx, tmplIDs)
	if err != nil {
		return nil, err
	}
	levels := make([]domain.Level, len(chain))
	for i, id := range chain {
		levels[i] = domain.Level{CategoryID: id.Hex(), Bindings: byCat[id]}
	}
	return domain.EffectiveParameters(levels, names), nil
}

func (s *Service) templateNames(ctx context.Context, ids []bson.ObjectID) (map[string]string, error) {
	cur, err := s.st.DB.Collection(store.ParameterTemplates).Find(ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var ts []struct {
		ID   bson.ObjectID `bson:"_id"`
		Name string        `bson:"name"`
	}
	if err := cur.All(ctx, &ts); err != nil {
		return nil, err
	}
	names := make(map[string]string, len(ts))
	for _, t := range ts {
		names[t.ID.Hex()] = t.Name
	}
	return names, nil
}

// GetBindings returns the effective parameters of category id.
func (s *Service) GetBindings(ctx context.Context, id string) (*BindingsView, error) {
	c, err := s.GetCategory(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.bindingsView(ctx, c)
}

func (s *Service) bindingsView(ctx context.Context, c *Category) (*BindingsView, error) {
	eff, err := s.EffectiveParameters(ctx, c)
	if err != nil {
		return nil, err
	}
	v := &BindingsView{CategoryID: c.ID.Hex(), Version: c.Version, Items: make([]EffectiveParameterView, len(eff))}
	for i, e := range eff {
		v.Items[i] = EffectiveParameterView{
			TemplateID: e.TemplateID, Required: e.Required, DefinedIn: e.DefinedIn, RequiredSetIn: e.RequiredSetIn, Own: e.Own,
		}
	}
	return v, nil
}

// SetBindings replaces the own bindings of category id (read at version),
// bumps the category's version and writes one audit event: objectType
// category, action update, with the changes of parameters (a list of
// {templateId, required} sorted by templateId). It returns the effective
// parameters after the change. Binding rows carry the common fields but have
// no audit events of their own. Replacing with the same bindings changes
// nothing (no version bump, no audit event).
func (s *Service) SetBindings(ctx context.Context, actor store.Actor, id string, version int, in BindingsPut) (*BindingsView, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("category not found")
	}
	if in.Parameters == nil {
		var f domain.FieldErrors
		f.Add("parameters", domain.FieldRequired, "the list of bindings is required (use [] for none)")
		return nil, f.Err()
	}
	wants, err := CheckBindings(*in.Parameters)
	if err != nil {
		return nil, err
	}
	updated, err := store.Update(ctx, s.st, categoryKind, actor, oid, version,
		func(ctx context.Context, c *Category) (store.Extra, error) {
			return s.replaceRows(ctx, actor, c, *in.Parameters, wants)
		})
	if err != nil {
		return nil, err
	}
	return s.bindingsView(ctx, updated)
}

// Binding is one validated BindingInput.
type Binding struct {
	TemplateID bson.ObjectID
	Required   bool
}

// CheckBindings validates the entries of a binding list on their own (not
// that the templates exist). The valid entries are returned even with an
// error.
func CheckBindings(in []BindingInput) ([]Binding, error) {
	var f domain.FieldErrors
	var out []Binding
	seen := map[bson.ObjectID]bool{}
	for i, p := range in {
		field := fmt.Sprintf("parameters[%d]", i)
		tid, ok := ParseID(p.TemplateID)
		switch {
		case !ok:
			f.Add(field+".templateId", domain.FieldInvalid, "not a valid template id")
		case seen[tid]:
			f.Add(field+".templateId", domain.FieldDuplicate, "template listed more than once")
		}
		if p.Required == nil {
			f.Add(field+".required", domain.FieldRequired, "required must be true or false")
		}
		if ok && p.Required != nil {
			seen[tid] = true
			out = append(out, Binding{tid, *p.Required})
		}
	}
	return out, f.Err()
}

// BindingList is the audit value of a category's binding rows (the field
// "parameters").
func BindingList(rows []CategoryParameter) []any {
	return bindingList(func(yield func(bson.ObjectID, bool)) {
		for _, r := range rows {
			yield(r.TemplateID, r.Required)
		}
	})
}

// replaceRows makes the own rows of category cat equal to want and returns
// the audited field "parameters" (nil when nothing differs). Rows that are
// unchanged are left alone; changed ones get their version bumped. Every
// template that gets a new or changed row is locked (store.LockReferenced) so
// a concurrent delete of the template conflicts with this write. A template
// part that would lose a listed template blocks the change.
func (s *Service) replaceRows(ctx context.Context, actor store.Actor, c *Category, input []BindingInput, want []Binding) (store.Extra, error) {
	cat := c.ID
	// Templates must exist (field errors by input position).
	ids := make([]bson.ObjectID, len(want))
	for i, w := range want {
		ids[i] = w.TemplateID
	}
	names, err := s.templateNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	var f domain.FieldErrors
	for i, p := range input {
		if tid, ok := ParseID(p.TemplateID); ok {
			if _, exists := names[tid.Hex()]; !exists {
				f.Add(fmt.Sprintf("parameters[%d].templateId", i), domain.FieldNotFound, "no such parameter template")
			}
		}
	}
	if err := f.Err(); err != nil {
		return nil, err
	}

	coll := s.st.DB.Collection(store.CategoryParameters)
	cur, err := coll.Find(ctx, bson.D{{Key: "categoryId", Value: cat}})
	if err != nil {
		return nil, err
	}
	var existing []CategoryParameter
	if err := cur.All(ctx, &existing); err != nil {
		return nil, err
	}
	have := make(map[bson.ObjectID]*CategoryParameter, len(existing))
	for i := range existing {
		have[existing[i].TemplateID] = &existing[i]
	}

	before := BindingList(existing)
	after := bindingList(func(yield func(bson.ObjectID, bool)) {
		for _, w := range want {
			yield(w.TemplateID, w.Required)
		}
	})
	if reflect.DeepEqual(before, after) {
		return nil, nil
	}

	keep := map[bson.ObjectID]bool{}
	var insert []any
	for _, w := range want {
		keep[w.TemplateID] = true
		row, ok := have[w.TemplateID]
		switch {
		case !ok:
			if err := s.st.LockReferenced(ctx, templateKind, w.TemplateID); err != nil {
				return nil, err
			}
			r := &CategoryParameter{CategoryID: cat, TemplateID: w.TemplateID, Required: w.Required}
			r.Init(actor)
			insert = append(insert, r)
		case row.Required != w.Required:
			if err := s.st.LockReferenced(ctx, templateKind, w.TemplateID); err != nil {
				return nil, err
			}
			row.Required = w.Required
			row.Touch(actor)
			if _, err := coll.ReplaceOne(ctx, bson.D{{Key: "_id", Value: row.ID}}, row); err != nil {
				return nil, err
			}
		}
	}
	var drop, lost []bson.ObjectID
	for _, r := range existing {
		if !keep[r.TemplateID] {
			drop = append(drop, r.ID)
			lost = append(lost, r.TemplateID)
		}
	}
	if len(drop) > 0 {
		if _, err := coll.DeleteMany(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: drop}}}}); err != nil {
			return nil, err
		}
	}
	if len(insert) > 0 {
		if _, err := coll.InsertMany(ctx, insert); err != nil {
			return nil, err
		}
	}
	if len(lost) > 0 {
		subtree, err := s.subtree(ctx, cat)
		if err != nil {
			return nil, err
		}
		chains := map[bson.ObjectID][]bson.ObjectID{cat: chainOf(cat, c.AncestorIDs)}
		for _, d := range subtree {
			chains[d.ID] = chainOf(d.ID, d.AncestorIDs)
		}
		if err := s.checkListed(ctx, chains, lost); err != nil {
			return nil, err
		}
	}
	return store.Extra{"parameters": {Before: before, After: after}}, nil
}

// bindingList renders bindings as audit values sorted by templateId.
func bindingList(each func(yield func(bson.ObjectID, bool))) []any {
	type item struct {
		id  string
		req bool
	}
	var items []item
	each(func(id bson.ObjectID, req bool) { items = append(items, item{id.Hex(), req}) })
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = map[string]any{"templateId": it.id, "required": it.req}
	}
	return out
}
