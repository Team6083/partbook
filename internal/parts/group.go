package parts

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/store"
)

// A grouped list (groupVariants=true) has no rows for variants: a row is a part
// that is no variant and matches, or a template part with a matching variant.

// groupVariants counts the variants that match q and prefilter into
// q.matchingVariants and returns the MongoDB filter of the rows.
func (s *Service) groupVariants(ctx context.Context, q *Query, prefilter bson.D) (bson.D, error) {
	variants := bson.D{{Key: "$and", Value: bson.A{
		prefilter,
		bson.D{{Key: "variantOfId", Value: bson.D{{Key: "$ne", Value: nil}}}},
	}}}
	var err error
	if q.filtersEffective() {
		q.matchingVariants, err = s.countMatching(ctx, q, variants)
	} else {
		q.matchingVariants, err = s.countByTemplate(ctx, variants)
	}
	if err != nil {
		return nil, err
	}
	ids := make([]bson.ObjectID, 0, len(q.matchingVariants)) // $in rejects null
	for id := range q.matchingVariants {
		ids = append(ids, id)
	}
	return bson.D{
		{Key: "variantOfId", Value: nil},
		{Key: "$or", Value: bson.A{prefilter, bson.D{{Key: "_id", Value: idsIn(ids)}}}},
	}, nil
}

// countByTemplate counts the variants that filter keeps per template part, in
// MongoDB.
func (s *Service) countByTemplate(ctx context.Context, filter bson.D) (map[bson.ObjectID]int, error) {
	cur, err := s.st.DB.Collection(store.Parts).Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: filter}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$variantOfId"}, {Key: "n", Value: bson.D{{Key: "$sum", Value: 1}}}}}},
	})
	if err != nil {
		return nil, err
	}
	var groups []struct {
		ID bson.ObjectID `bson:"_id"`
		N  int           `bson:"n"`
	}
	if err := cur.All(ctx, &groups); err != nil {
		return nil, err
	}
	n := make(map[bson.ObjectID]int, len(groups))
	for _, g := range groups {
		n[g.ID] = g.N
	}
	return n, nil
}

// countMatching is countByTemplate for filters on effective parameters: it
// reads the variants that filter keeps in batches and counts those that match.
func (s *Service) countMatching(ctx context.Context, q *Query, filter bson.D) (map[bson.ObjectID]int, error) {
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx, filter,
		options.Find().SetProjection(matchFields()).SetBatchSize(int32(s.listBatchSize)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(ctx) }()

	n := map[bson.ObjectID]int{}
	for {
		ps, err := s.nextParts(ctx, cur, s.listBatchSize)
		if err != nil {
			return nil, err
		}
		if len(ps) == 0 {
			return n, nil
		}
		cands, err := s.candidates(ctx, ps)
		if err != nil {
			return nil, err
		}
		for _, c := range cands {
			if q.match(c) {
				n[*c.Part.VariantOfID]++
			}
		}
	}
}

// variantCounts returns the counts of the template parts of a page of a grouped
// list, by part id.
func (s *Service) variantCounts(ctx context.Context, q *Query, page []Candidate) (map[bson.ObjectID]*VariantCounts, error) {
	out := map[bson.ObjectID]*VariantCounts{}
	var ids []bson.ObjectID
	for _, c := range page {
		if c.Part.IsTemplate {
			ids = append(ids, c.Part.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	filter := bson.D{{Key: "variantOfId", Value: idsIn(ids)}}
	if q.Status != StatusAll {
		filter = append(filter, bson.E{Key: "status", Value: q.Status})
	}
	total, err := s.countByTemplate(ctx, filter)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = &VariantCounts{Total: total[id], Matching: q.matchingVariants[id]}
	}
	return out, nil
}
