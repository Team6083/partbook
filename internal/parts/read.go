package parts

import (
	"context"
	"net/url"
	"regexp"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/store"
)

// Get returns the read model of one part; an id that is not valid hex is a
// 404.
func (s *Service) Get(ctx context.Context, id string) (*PartRead, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	p, err := store.Load[*Part](ctx, s.st, partKind, oid)
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, p)
}

func (s *Service) readOne(ctx context.Context, p *Part) (*PartRead, error) {
	reads, err := s.readModels(ctx, []*Part{p})
	if err != nil {
		return nil, err
	}
	return &reads[0], nil
}

// readModels builds the read model of every part with one batch of queries
// (categories, bindings, template names, template parts), not per part.
func (s *Service) readModels(ctx context.Context, ps []*Part) ([]PartRead, error) {
	cands, err := s.candidates(ctx, ps)
	if err != nil {
		return nil, err
	}
	out := make([]PartRead, len(cands))
	for i, c := range cands {
		out[i] = PartRead{PartView: c.Part.View(), EffectiveParameters: c.Eff, MissingParameters: c.Missing}
	}
	return out, nil
}

func (s *Service) candidates(ctx context.Context, ps []*Part) ([]Candidate, error) {
	env, err := s.loadEnv(ctx, ps)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, len(ps))
	for i, p := range ps {
		eff, missing := Effective(p, env)
		out[i] = Candidate{Part: p, Eff: eff, Missing: missing}
	}
	return out, nil
}

func idsIn(ids []bson.ObjectID) bson.D {
	return bson.D{{Key: "$in", Value: ids}}
}

func uniqueIDs(ids []bson.ObjectID) []bson.ObjectID {
	seen := make(map[bson.ObjectID]bool, len(ids))
	out := ids[:0:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// loadEnv loads, for all parts at once, the effective templates of their
// categories (bindings of each ancestor chain combined by
// domain.EffectiveParameters, ordered as in the catalog) and the own
// parameters of their template parts.
func (s *Service) loadEnv(ctx context.Context, ps []*Part) (*Env, error) {
	db := s.st.DB
	env := &Env{Category: map[bson.ObjectID][]CategoryTemplate{}, TemplateParts: map[bson.ObjectID][]Parameter{}}

	var catIDs, tmplPartIDs []bson.ObjectID
	for _, p := range ps {
		catIDs = append(catIDs, p.CategoryID)
		if p.VariantOfID != nil {
			tmplPartIDs = append(tmplPartIDs, *p.VariantOfID)
		}
	}
	catIDs, tmplPartIDs = uniqueIDs(catIDs), uniqueIDs(tmplPartIDs)

	var cats []catalog.Category
	if len(catIDs) > 0 {
		cur, err := db.Collection(store.Categories).Find(ctx, bson.D{{Key: "_id", Value: idsIn(catIDs)}})
		if err != nil {
			return nil, err
		}
		if err := cur.All(ctx, &cats); err != nil {
			return nil, err
		}
	}
	var chainIDs []bson.ObjectID
	for _, c := range cats {
		chainIDs = append(chainIDs, c.AncestorIDs...)
		chainIDs = append(chainIDs, c.ID)
	}
	chainIDs = uniqueIDs(chainIDs)
	var rows []catalog.CategoryParameter
	if len(chainIDs) > 0 {
		cur, err := db.Collection(store.CategoryParameters).Find(ctx, bson.D{{Key: "categoryId", Value: idsIn(chainIDs)}})
		if err != nil {
			return nil, err
		}
		if err := cur.All(ctx, &rows); err != nil {
			return nil, err
		}
	}
	if len(tmplPartIDs) > 0 {
		cur, err := db.Collection(store.Parts).Find(ctx, bson.D{{Key: "_id", Value: idsIn(tmplPartIDs)}},
			options.Find().SetProjection(bson.D{{Key: "parameters", Value: 1}}))
		if err != nil {
			return nil, err
		}
		var tps []Part
		if err := cur.All(ctx, &tps); err != nil {
			return nil, err
		}
		for _, tp := range tps {
			env.TemplateParts[tp.ID] = tp.Parameters
		}
	}

	byCat := map[bson.ObjectID][]domain.Binding{}
	var tmplIDs []bson.ObjectID
	for _, r := range rows {
		byCat[r.CategoryID] = append(byCat[r.CategoryID], domain.Binding{TemplateID: r.TemplateID.Hex(), Required: r.Required})
		tmplIDs = append(tmplIDs, r.TemplateID)
	}
	names, err := s.templateNames(ctx, uniqueIDs(tmplIDs))
	if err != nil {
		return nil, err
	}
	for _, c := range cats {
		chain := append(append([]bson.ObjectID{}, c.AncestorIDs...), c.ID)
		levels := make([]domain.Level, len(chain))
		for i, id := range chain {
			levels[i] = domain.Level{CategoryID: id.Hex(), Bindings: byCat[id]}
		}
		eff := domain.EffectiveParameters(levels, names)
		cts := make([]CategoryTemplate, 0, len(eff))
		for _, e := range eff {
			id, _ := bson.ObjectIDFromHex(e.TemplateID)
			cts = append(cts, CategoryTemplate{ID: id, Required: e.Required})
		}
		env.Category[c.ID] = cts
	}
	return env, nil
}

func (s *Service) templateNames(ctx context.Context, ids []bson.ObjectID) (map[string]string, error) {
	names := map[string]string{}
	if len(ids) == 0 {
		return names, nil
	}
	cur, err := s.st.DB.Collection(store.ParameterTemplates).Find(ctx, bson.D{{Key: "_id", Value: idsIn(ids)}},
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
	for _, t := range ts {
		names[t.ID.Hex()] = t.Name
	}
	return names, nil
}

// templateInfos loads type and unit of the templates a query refers to.
func (s *Service) templateInfos(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]TemplateInfo, error) {
	out := map[bson.ObjectID]TemplateInfo{}
	if len(ids) == 0 {
		return out, nil
	}
	cur, err := s.st.DB.Collection(store.ParameterTemplates).Find(ctx, bson.D{{Key: "_id", Value: idsIn(uniqueIDs(ids))}})
	if err != nil {
		return nil, err
	}
	var ts []catalog.ParameterTemplate
	if err := cur.All(ctx, &ts); err != nil {
		return nil, err
	}
	for _, t := range ts {
		spec := t.Spec()
		out[t.ID] = TemplateInfo{Type: spec.Type, Unit: spec.Unit}
	}
	return out, nil
}

// List implements GET /parts: a MongoDB prefilter on plain fields (name,
// category subtree, status, flags, trackingMode, variantOf), then, in memory,
// the effective parameters, the param and missingParameters filters, the sort
// and the keyset page (see Query.Select). The data set is small (spec
// section 3), so the in-memory step is deliberate.
func (s *Service) List(ctx context.Context, vals url.Values) (*Page, error) {
	raw, err := ParseListQuery(vals)
	if err != nil {
		return nil, err
	}
	return s.run(ctx, raw)
}

// Variants implements GET /parts/{id}/variants: the parts whose variantOfId is
// id, ordered by name then id, status filter (default active) and paging as
// in List.
func (s *Service) Variants(ctx context.Context, id string, vals url.Values) (*Page, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	if _, err := store.Load[*Part](ctx, s.st, partKind, oid); err != nil {
		return nil, err
	}
	raw, err := ParseVariantsQuery(vals, oid)
	if err != nil {
		return nil, err
	}
	return s.run(ctx, raw)
}

func (s *Service) run(ctx context.Context, raw *RawQuery) (*Page, error) {
	infos, err := s.templateInfos(ctx, raw.TemplateIDs())
	if err != nil {
		return nil, err
	}
	q, err := Resolve(raw, infos)
	if err != nil {
		return nil, err
	}
	filter, err := s.prefilter(ctx, raw)
	if err != nil {
		return nil, err
	}
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var found []*Part
	if err := cur.All(ctx, &found); err != nil {
		return nil, err
	}
	var cands []Candidate
	if q.NeedsEffective() {
		if cands, err = s.candidates(ctx, found); err != nil {
			return nil, err
		}
	} else {
		cands = make([]Candidate, len(found))
		for i, p := range found {
			cands[i] = Candidate{Part: p}
		}
	}
	page, next, err := q.Select(cands, raw.Limit, raw.Cursor)
	if err != nil {
		return nil, err
	}
	if !q.NeedsEffective() {
		ps := make([]*Part, len(page))
		for i, c := range page {
			ps[i] = c.Part
		}
		if page, err = s.candidates(ctx, ps); err != nil {
			return nil, err
		}
	}
	out := &Page{Items: make([]PartRead, len(page)), NextCursor: next}
	for i, c := range page {
		out.Items[i] = PartRead{PartView: c.Part.View(), EffectiveParameters: c.Eff, MissingParameters: c.Missing}
	}
	return out, nil
}

// prefilter builds the MongoDB filter for the plain-field conditions.
func (s *Service) prefilter(ctx context.Context, r *RawQuery) (bson.D, error) {
	f := bson.D{}
	if r.Q != "" {
		f = append(f, bson.E{Key: "name", Value: bson.D{{Key: "$regex", Value: regexp.QuoteMeta(r.Q)}, {Key: "$options", Value: "i"}}})
	}
	if r.CategoryID != nil {
		if !r.IncludeSubcategories {
			f = append(f, bson.E{Key: "categoryId", Value: *r.CategoryID})
		} else {
			cur, err := s.st.DB.Collection(store.Categories).Find(ctx,
				bson.D{{Key: "$or", Value: bson.A{bson.D{{Key: "_id", Value: *r.CategoryID}}, bson.D{{Key: "ancestorIds", Value: *r.CategoryID}}}}},
				options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}))
			if err != nil {
				return nil, err
			}
			var cats []struct {
				ID bson.ObjectID `bson:"_id"`
			}
			if err := cur.All(ctx, &cats); err != nil {
				return nil, err
			}
			ids := make([]bson.ObjectID, len(cats))
			for i, c := range cats {
				ids[i] = c.ID
			}
			f = append(f, bson.E{Key: "categoryId", Value: idsIn(ids)})
		}
	}
	if r.Status != StatusAll {
		f = append(f, bson.E{Key: "status", Value: r.Status})
	}
	for _, c := range []struct {
		key string
		v   *bool
	}{{"isTemplate", r.IsTemplate}, {"isVirtual", r.IsVirtual}, {"isPurchaseable", r.IsPurchaseable}} {
		if c.v != nil {
			f = append(f, bson.E{Key: c.key, Value: *c.v})
		}
	}
	if r.TrackingMode != "" {
		f = append(f, bson.E{Key: "trackingMode", Value: r.TrackingMode})
	}
	if r.VariantOf != nil {
		f = append(f, bson.E{Key: "variantOfId", Value: *r.VariantOf})
	}
	return f, nil
}
