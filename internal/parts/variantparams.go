package parts

// The rules of variantParameters: a template part lists the parameter
// templates that its variants fill in; every other value comes from the
// template part. They are checked when the fields they concern change, so
// that older data that breaks them does not block other writes.

import (
	"context"
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/store"
)

// MaxVariantParameters is the longest variantParameters list.
const MaxVariantParameters = 500

const (
	msgNotTemplate = "only a template part can have variantParameters"
	msgListedValue = "the part lists this parameter template in variantParameters, so it cannot have a value of its own"
	msgNotListed   = "the template part does not list this parameter template in variantParameters; " +
		"a variant can only have values for the listed ones"
)

// parseList parses the entries of variantParameters. Repeated entries are
// errors but stay, so that the positions still match the input.
func parseList(f *domain.FieldErrors, raw []string) []bson.ObjectID {
	out := []bson.ObjectID{}
	if len(raw) > MaxVariantParameters {
		f.Add("variantParameters", domain.FieldTooLong, fmt.Sprintf("must have at most %d entries", MaxVariantParameters))
		return out
	}
	for i, s := range raw {
		field := fmt.Sprintf("variantParameters[%d]", i)
		id, ok := parseObjectID(f, field, s, "template")
		if !ok {
			continue
		}
		if slices.Contains(out, id) {
			f.Add(field, domain.FieldDuplicate, "template listed more than once")
		}
		out = append(out, id)
	}
	return out
}

// checkListed checks that every entry is an effective template of category,
// and locks the categories the effective set comes from, so that a binding
// cannot be removed at the same time.
func (s *Service) checkListed(ctx context.Context, category *catalog.Category, list []bson.ObjectID) error {
	chain := append(append([]bson.ObjectID{}, category.AncestorIDs...), category.ID)
	for _, id := range chain {
		if err := s.st.LockReferenced(ctx, categoryKind, id); err != nil {
			return err
		}
	}
	bound, err := catalog.BoundTemplates(ctx, s.st, chain)
	if err != nil {
		return err
	}
	var unbound []bson.ObjectID
	for _, id := range list {
		if !bound[id] {
			unbound = append(unbound, id)
		}
	}
	if len(unbound) == 0 {
		return nil
	}
	exists, err := s.templateNames(ctx, unbound)
	if err != nil {
		return err
	}
	var f domain.FieldErrors
	for i, id := range list {
		if bound[id] {
			continue
		}
		field := fmt.Sprintf("variantParameters[%d]", i)
		if _, ok := exists[id.Hex()]; !ok {
			f.Add(field, domain.FieldNotFound, "no such parameter template")
		} else {
			f.Add(field, domain.FieldInvalid, "not a parameter template of the part's category")
		}
	}
	return f.Err()
}

// checkListPatch applies the rules to the final state p of a patch of old.
// recheck is set when the category or isTemplate changed.
func (s *Service) checkListPatch(ctx context.Context, p, old *Part, listChanged, recheck bool) error {
	if !listChanged && !recheck {
		return nil
	}
	var f domain.FieldErrors
	if len(p.VariantParameters) > 0 && !p.IsTemplate {
		f.Add("variantParameters", domain.FieldInvalid, msgNotTemplate)
		return f.Err()
	}
	for i, id := range p.VariantParameters {
		added := !slices.Contains(old.VariantParameters, id)
		if added && slices.ContainsFunc(p.Parameters, func(q Parameter) bool { return q.TemplateID == id }) {
			f.Add(fmt.Sprintf("variantParameters[%d]", i), domain.FieldInvalid,
				"the part has its own value for this parameter template; clear the value first")
		}
	}
	if err := f.Err(); err != nil {
		return err
	}
	if len(p.VariantParameters) > 0 {
		category, err := store.Load[*catalog.Category](ctx, s.st, categoryKind, p.CategoryID)
		if err != nil {
			return err
		}
		if err := s.checkListed(ctx, category, p.VariantParameters); err != nil {
			return err
		}
	}
	var removed []bson.ObjectID
	for _, id := range old.VariantParameters {
		if !slices.Contains(p.VariantParameters, id) {
			removed = append(removed, id)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	// A concurrent write of a variant's value locks this part.
	return s.st.CheckDependencies(ctx, "variants have values for parameters removed from variantParameters",
		store.Dependency{ObjectType: store.TypePart, Filter: bson.D{
			{Key: "variantOfId", Value: p.ID}, {Key: "parameters.templateId", Value: idsIn(removed)},
		}})
}

// checkOwnValue checks that p may get the own value v. Writing the value the
// part already has changes nothing and is allowed.
func (s *Service) checkOwnValue(ctx context.Context, p *Part, v Parameter) error {
	same := func(q Parameter) bool {
		return q.TemplateID == v.TemplateID && q.Value == v.Value && sameStr(q.Unit, v.Unit)
	}
	if slices.ContainsFunc(p.Parameters, same) {
		return nil
	}
	var f domain.FieldErrors
	switch {
	case p.IsTemplate:
		if slices.Contains(p.VariantParameters, v.TemplateID) {
			f.Add("templateId", domain.FieldInvalid, msgListedValue)
		}
	case p.VariantOfID != nil:
		// The lock makes a concurrent removal from the list conflict.
		tmpl, _, err := loadRef[*Part](ctx, s, partKind, *p.VariantOfID)
		if err != nil {
			return err
		}
		if tmpl == nil || !slices.Contains(tmpl.VariantParameters, v.TemplateID) {
			f.Add("templateId", domain.FieldInvalid, msgNotListed)
		}
	}
	return f.Err()
}

// UnlistedValues is a variant with own values that its template part does not
// list in variantParameters: data written before the list existed.
type UnlistedValues struct {
	VariantID, VariantName           string
	TemplatePartID, TemplatePartName string
	Parameters                       []NamedTemplate
}

// NamedTemplate is a parameter template with its name.
type NamedTemplate struct{ ID, Name string }

// UnlistedVariantValues returns every such variant, of any status, by id. It
// only reads.
func (s *Service) UnlistedVariantValues(ctx context.Context) ([]UnlistedValues, error) {
	variants, err := s.findParts(ctx, bson.D{
		{Key: "variantOfId", Value: bson.D{{Key: "$ne", Value: nil}}},
		{Key: "parameters.0", Value: bson.D{{Key: "$exists", Value: true}}},
	}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).
		SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "variantOfId", Value: 1}, {Key: "parameters", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var ids []bson.ObjectID
	for _, v := range variants {
		ids = append(ids, *v.VariantOfID)
	}
	tmpls := map[bson.ObjectID]*Part{}
	if len(ids) > 0 {
		found, err := s.findParts(ctx, bson.D{{Key: "_id", Value: idsIn(uniqueIDs(ids))}},
			options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "variantParameters", Value: 1}}))
		if err != nil {
			return nil, err
		}
		for _, t := range found {
			tmpls[t.ID] = t
		}
	}
	var out []UnlistedValues
	var unlisted [][]bson.ObjectID
	var all []bson.ObjectID
	for _, v := range variants {
		t := tmpls[*v.VariantOfID]
		if t == nil {
			t = &Part{}
		}
		var missing []bson.ObjectID
		for _, q := range v.Parameters {
			if !slices.Contains(t.VariantParameters, q.TemplateID) {
				missing = append(missing, q.TemplateID)
			}
		}
		if len(missing) == 0 {
			continue
		}
		out = append(out, UnlistedValues{VariantID: v.ID.Hex(), VariantName: v.Name,
			TemplatePartID: v.VariantOfID.Hex(), TemplatePartName: t.Name})
		unlisted = append(unlisted, missing)
		all = append(all, missing...)
	}
	names := map[string]string{}
	if len(all) > 0 {
		if names, err = s.templateNames(ctx, uniqueIDs(all)); err != nil {
			return nil, err
		}
	}
	for i := range out {
		for _, id := range unlisted[i] {
			out[i].Parameters = append(out[i].Parameters, NamedTemplate{ID: id.Hex(), Name: names[id.Hex()]})
		}
	}
	return out, nil
}
