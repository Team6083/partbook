package parts

import (
	"context"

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
		out[i] = c.read()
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
		out[i] = Candidate{Part: p, Eff: eff, Missing: missing, Images: effectiveImages(p, env), Links: effectiveLinks(p, env)}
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
// parameters, images and links of their template parts.
func (s *Service) loadEnv(ctx context.Context, ps []*Part) (*Env, error) {
	db := s.st.DB
	env := &Env{
		Category:      map[bson.ObjectID][]CategoryTemplate{},
		TemplateParts: map[bson.ObjectID][]Parameter{}, VariantParameters: map[bson.ObjectID][]bson.ObjectID{},
		TemplateImages: map[bson.ObjectID][]Image{}, TemplateLinks: map[bson.ObjectID][]Link{},
	}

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
			options.Find().SetProjection(bson.D{{Key: "parameters", Value: 1}, {Key: "variantParameters", Value: 1}, {Key: "images", Value: 1}, {Key: "links", Value: 1}}))
		if err != nil {
			return nil, err
		}
		var tps []Part
		if err := cur.All(ctx, &tps); err != nil {
			return nil, err
		}
		for _, tp := range tps {
			env.TemplateParts[tp.ID] = tp.Parameters
			env.VariantParameters[tp.ID] = tp.VariantParameters
			env.TemplateImages[tp.ID] = tp.Images
			env.TemplateLinks[tp.ID] = tp.Links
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
