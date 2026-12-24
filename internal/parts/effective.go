package parts

import (
	"sort"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// CategoryTemplate is one entry of a category's effective parameter templates
// (after catalog inheritance), in catalog order.
type CategoryTemplate struct {
	ID       bson.ObjectID
	Required bool
}

// Env is everything the effective-parameter computation needs besides the
// part itself. It is loaded once per request (see loadEnv) so that lists need
// no per-part queries.
type Env struct {
	// Category maps a category id to its effective templates in catalog order.
	Category map[bson.ObjectID][]CategoryTemplate
	// TemplateParts maps the id of a template part to its own parameters;
	// variants inherit from it (one level).
	TemplateParts map[bson.ObjectID][]Parameter
}

// Effective computes the effective and the missing parameters of p.
//
// A template has an effective value when p holds an own value for it, or,
// when p is a variant, when its template part holds an own value (source
// "template"); the own value wins. Entries come first for the category's
// effective templates in catalog order, then for all other templates with a
// value (values outside the category's set are allowed and stay after a
// category change; they are never required) ordered by templateId.
// Missing lists the required category templates without an effective value,
// in catalog order. It is empty for a template part, which may leave required
// values to its variants; a variant that neither sets nor inherits one lists
// it. Missing values never block writes (see policy.go).
func Effective(p *Part, env *Env) (eff []EffectiveParameter, missing []MissingParameter) {
	own := make(map[bson.ObjectID]Parameter, len(p.Parameters))
	for _, q := range p.Parameters {
		own[q.TemplateID] = q
	}
	inherited := map[bson.ObjectID]Parameter{}
	if p.VariantOfID != nil {
		for _, q := range env.TemplateParts[*p.VariantOfID] {
			inherited[q.TemplateID] = q
		}
	}
	lookup := func(id bson.ObjectID) (Parameter, string, bool) {
		if q, ok := own[id]; ok {
			return q, SourceOwn, true
		}
		if q, ok := inherited[id]; ok {
			return q, SourceTemplate, true
		}
		return Parameter{}, "", false
	}

	eff = []EffectiveParameter{}
	missing = []MissingParameter{}
	inCategory := map[bson.ObjectID]bool{}
	for _, ct := range env.Category[p.CategoryID] {
		inCategory[ct.ID] = true
		q, src, ok := lookup(ct.ID)
		if !ok {
			if ct.Required && !p.IsTemplate {
				missing = append(missing, MissingParameter{TemplateID: ct.ID.Hex()})
			}
			continue
		}
		eff = append(eff, EffectiveParameter{TemplateID: ct.ID.Hex(), Value: q.Value, Unit: q.Unit, Source: src, Required: ct.Required})
	}
	var rest []bson.ObjectID
	for id := range own {
		if !inCategory[id] {
			rest = append(rest, id)
		}
	}
	for id := range inherited {
		if _, dup := own[id]; !dup && !inCategory[id] {
			rest = append(rest, id)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Hex() < rest[j].Hex() })
	for _, id := range rest {
		q, src, _ := lookup(id)
		eff = append(eff, EffectiveParameter{TemplateID: id.Hex(), Value: q.Value, Unit: q.Unit, Source: src})
	}
	return eff, missing
}
