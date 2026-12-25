package catalog

// A template part lists, in variantParameters, the parameter templates its
// variants fill in. They must stay effective in its category.

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/store"
)

// BoundTemplates returns the templates that any category of chain binds, which
// are the effective templates of the last one.
func BoundTemplates(ctx context.Context, st *store.Store, chain []bson.ObjectID) (map[bson.ObjectID]bool, error) {
	cur, err := st.DB.Collection(store.CategoryParameters).Find(ctx, bson.D{{Key: "categoryId", Value: bson.D{{Key: "$in", Value: chain}}}},
		options.Find().SetProjection(bson.D{{Key: "templateId", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []CategoryParameter
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]bool, len(rows))
	for _, r := range rows {
		out[r.TemplateID] = true
	}
	return out, nil
}

// checkListed refuses (409 blocked_by_dependency, naming the template parts) a
// change that left a listed template without a binding. It runs after the
// change was written. chains holds the categories the change can affect, each
// with its chain from the root; lost limits the check to those templates (nil:
// all).
//
// The categories of the chains are locked: another transaction must not drop
// the binding that is relied on here.
func (s *Service) checkListed(ctx context.Context, chains map[bson.ObjectID][]bson.ObjectID, lost []bson.ObjectID) error {
	ids := make([]bson.ObjectID, 0, len(chains))
	for id := range chains {
		ids = append(ids, id)
	}
	listing := bson.E{Key: "variantParameters.0", Value: bson.D{{Key: "$exists", Value: true}}}
	if lost != nil {
		listing = bson.E{Key: "variantParameters", Value: bson.D{{Key: "$in", Value: lost}}}
	}
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx,
		bson.D{{Key: "categoryId", Value: bson.D{{Key: "$in", Value: ids}}}, {Key: "isTemplate", Value: true}, listing},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "categoryId", Value: 1}, {Key: "variantParameters", Value: 1}}))
	if err != nil {
		return err
	}
	var docs []struct {
		store.BlockerDoc  `bson:",inline"`
		CategoryID        bson.ObjectID   `bson:"categoryId"`
		VariantParameters []bson.ObjectID `bson:"variantParameters"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return err
	}
	bound := map[bson.ObjectID]map[bson.ObjectID]bool{}
	locked := map[bson.ObjectID]bool{}
	affected := store.NewBlocker(store.TypePart)
	for _, p := range docs {
		b, ok := bound[p.CategoryID]
		if !ok {
			for _, id := range chains[p.CategoryID] {
				if locked[id] {
					continue
				}
				if err := s.st.LockReferenced(ctx, categoryKind, id); err != nil {
					return err
				}
				locked[id] = true
			}
			if b, err = BoundTemplates(ctx, s.st, chains[p.CategoryID]); err != nil {
				return err
			}
			bound[p.CategoryID] = b
		}
		for _, t := range p.VariantParameters {
			if !b[t] {
				affected.Add(p.BlockerDoc)
				break
			}
		}
	}
	return affected.Err("template parts list parameter templates in variantParameters that their category would lose")
}

// chainOf is the ids from the root down to a category.
func chainOf(id bson.ObjectID, ancestors []bson.ObjectID) []bson.ObjectID {
	return append(append([]bson.ObjectID{}, ancestors...), id)
}
