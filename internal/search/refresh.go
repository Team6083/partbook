package search

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/store"
)

const (
	// chunkSize is how many parts are recomputed, or ids queried, at a time.
	chunkSize = 1000
	// rebuildBatch is how many parts one transaction of Rebuild takes.
	rebuildBatch = 500
)

// Collector gathers what the writes of a batch change, so that each text is
// computed once, at the end. See Collect.
type Collector struct{ parts, companies []bson.ObjectID }

type collectorKey struct{}

// Collect returns a ctx in which Refresh and RefreshCompanies only take note,
// and the Collector to Flush before the commit. Call it inside the transaction
// callback, which the driver may run again. Without a Flush (a preview)
// nothing is computed.
func Collect(ctx context.Context) (context.Context, *Collector) {
	c := &Collector{}
	return context.WithValue(ctx, collectorKey{}, c), c
}

// Refresh brings the search text of the parts and of their variants up to
// date. Call it after the write that changed them, with the ctx of its
// transaction.
func Refresh(ctx context.Context, st *store.Store, parts ...bson.ObjectID) error {
	if c, ok := ctx.Value(collectorKey{}).(*Collector); ok {
		c.parts = append(c.parts, parts...)
		return nil
	}
	return (&Collector{parts: parts}).Flush(ctx, st)
}

// RefreshCompanies is Refresh for every part with a manufacturer or supplier
// part, of any status, of one of the companies.
func RefreshCompanies(ctx context.Context, st *store.Store, companies ...bson.ObjectID) error {
	if c, ok := ctx.Value(collectorKey{}).(*Collector); ok {
		c.companies = append(c.companies, companies...)
		return nil
	}
	return (&Collector{companies: companies}).Flush(ctx, st)
}

// Flush computes what c gathered, in the transaction of ctx.
//
// Only texts that differ are written, without a change of version, updatedAt or
// audit events, and also on parts that an external source manages. A
// transaction that computes a text from data another one is changing conflicts
// with it through the write of the part. So the parts given to Refresh are
// written even when their text stays as it is, as when one of two numbers of a
// company goes.
func (c *Collector) Flush(ctx context.Context, st *store.Store) error {
	if mongo.SessionFromContext(ctx) == nil {
		return errors.New("search: a refresh needs a transaction")
	}
	ids := slices.Clone(c.parts)
	for _, coll := range []string{store.ManufacturerParts, store.SupplierParts} {
		found, err := find[partNumber](ctx, st, coll, "companyId", unique(c.companies), bson.D{{Key: "partId", Value: 1}})
		if err != nil {
			return err
		}
		for _, n := range found {
			ids = append(ids, n.PartID)
		}
	}
	ids = unique(ids)
	direct := unique(c.parts)
	variants, err := find[partDoc](ctx, st, store.Parts, "variantOfId", ids, bson.D{{Key: "_id", Value: 1}})
	if err != nil {
		return err
	}
	for _, v := range variants {
		ids = append(ids, v.ID)
	}
	for chunk := range slices.Chunk(unique(ids), chunkSize) {
		res, err := recompute(ctx, st, chunk, false)
		if err != nil {
			return err
		}
		// A truncated text can hide a change of what it was made from.
		lock := res.truncated
		for _, id := range res.same {
			if _, ok := slices.BinarySearchFunc(direct, id, compareIDs); ok {
				lock = append(lock, id)
			}
		}
		if err := st.LockAll(ctx, store.Parts, unique(lock)); err != nil {
			return err
		}
	}
	return nil
}

// Rebuild computes the text of every part, for data that was written without
// it or by an earlier version, and returns how many it changed and the parts
// whose text is truncated (see MaxText). Each batch has its own transaction, so
// servers can run meanwhile, and a second run changes nothing.
func Rebuild(ctx context.Context, st *store.Store) (changed int, truncated []bson.ObjectID, err error) {
	var last bson.ObjectID
	for {
		cur, err := st.DB.Collection(store.Parts).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$gt", Value: last}}}},
			options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(rebuildBatch).
				SetProjection(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return changed, truncated, err
		}
		var docs []partDoc
		if err := cur.All(ctx, &docs); err != nil {
			return changed, truncated, err
		}
		if len(docs) == 0 {
			return changed, truncated, nil
		}
		ids := make([]bson.ObjectID, len(docs))
		for i, d := range docs {
			ids[i] = d.ID
		}
		var res result
		err = st.WithTransaction(ctx, func(ctx context.Context) error {
			var err error
			res, err = recompute(ctx, st, ids, true)
			return err
		})
		if err != nil {
			return changed, truncated, err
		}
		changed += res.changed
		truncated = append(truncated, res.truncated...)
		last = ids[len(ids)-1]
	}
}

// result is what recompute did: how many texts it wrote, the parts whose text
// was right already, and those (of either) whose text is truncated.
type result struct {
	changed         int
	same, truncated []bson.ObjectID
}

// recompute writes the texts of the parts that differ.
//
// lockSources also writes to every document that a written text was made from.
// Rebuild needs it: the text it finds may be any stale one, so a server that
// changes such a document can find the part's text right already and not write
// the part.
func recompute(ctx context.Context, st *store.Store, ids []bson.ObjectID, lockSources bool) (result, error) {
	var res result
	docs, err := find[partDoc](ctx, st, store.Parts, "_id", ids, nil)
	if err != nil {
		return result{}, err
	}
	var templateIDs []bson.ObjectID
	for _, p := range docs {
		if p.VariantOfID != nil {
			templateIDs = append(templateIDs, *p.VariantOfID)
		}
	}
	templates, err := find[partDoc](ctx, st, store.Parts, "_id", unique(templateIDs), bson.D{{Key: "parameters", Value: 1}})
	if err != nil {
		return result{}, err
	}
	inherited := map[bson.ObjectID][]value{}
	for _, t := range templates {
		inherited[t.ID] = t.Parameters
	}
	numbers := map[bson.ObjectID][]partNumber{} // by part: mpns, then skus, by id
	var companyIDs []bson.ObjectID
	for _, coll := range []string{store.ManufacturerParts, store.SupplierParts} {
		found, err := find[partNumber](ctx, st, coll, "partId", ids, nil)
		if err != nil {
			return result{}, err
		}
		for _, n := range found {
			numbers[n.PartID] = append(numbers[n.PartID], n)
			companyIDs = append(companyIDs, n.CompanyID)
		}
	}
	found, err := find[company](ctx, st, store.Companies, "_id", unique(companyIDs), nil)
	if err != nil {
		return result{}, err
	}
	companies := map[bson.ObjectID]company{}
	for _, c := range found {
		companies[c.ID] = c
	}

	var models []mongo.WriteModel
	var written []bson.ObjectID // by model
	// What the written texts were made from, for lockSources.
	var usedTemplates, usedNumbers, usedCompanies []bson.ObjectID
	for _, p := range docs {
		var from []value
		if p.VariantOfID != nil {
			from = inherited[*p.VariantOfID]
		}
		t, truncated := text(p, from, numbers[p.ID], companies)
		if truncated {
			res.truncated = append(res.truncated, p.ID)
		}
		if t == p.SearchText {
			res.same = append(res.same, p.ID)
			continue
		}
		written = append(written, p.ID)
		models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.D{{Key: "_id", Value: p.ID}}).
			SetUpdate(bson.D{{Key: "$set", Value: bson.D{{Key: "searchText", Value: t}}}}))
		if p.VariantOfID != nil {
			usedTemplates = append(usedTemplates, *p.VariantOfID)
		}
		for _, n := range numbers[p.ID] {
			usedNumbers = append(usedNumbers, n.ID)
			usedCompanies = append(usedCompanies, n.CompanyID)
		}
	}
	res.changed = len(models)
	if len(models) == 0 {
		return res, nil
	}
	if _, err := st.DB.Collection(store.Parts).BulkWrite(ctx, models); err != nil {
		return result{}, namePart(err, written)
	}
	if !lockSources {
		return res, nil
	}
	// The ids of the numbers are not told apart: each is only in one of the
	// two collections.
	for _, source := range []struct {
		collection string
		ids        []bson.ObjectID
	}{
		{store.Parts, usedTemplates}, {store.ManufacturerParts, usedNumbers},
		{store.SupplierParts, usedNumbers}, {store.Companies, usedCompanies},
	} {
		if err := st.LockAll(ctx, source.collection, unique(source.ids)); err != nil {
			return result{}, err
		}
	}
	return res, nil
}

// namePart adds to the error of a bulk write which part could not be written.
// written are the parts by the index of their write.
func namePart(err error, written []bson.ObjectID) error {
	var bulk mongo.BulkWriteException
	if errors.As(err, &bulk) && len(bulk.WriteErrors) > 0 {
		if i := bulk.WriteErrors[0].Index; i >= 0 && i < len(written) {
			return fmt.Errorf("write the search text of part %s: %w", written[i].Hex(), err)
		}
	}
	return err
}

// find returns the documents of coll whose field is one of ids, by id.
// projection may be nil.
func find[T any](ctx context.Context, st *store.Store, coll, field string, ids []bson.ObjectID, projection bson.D) ([]T, error) {
	var out []T
	for chunk := range slices.Chunk(ids, chunkSize) {
		opts := options.Find().SetSort(bson.D{{Key: "_id", Value: 1}})
		if projection != nil {
			opts.SetProjection(projection)
		}
		cur, err := st.DB.Collection(coll).Find(ctx, bson.D{{Key: field, Value: bson.D{{Key: "$in", Value: chunk}}}}, opts)
		if err != nil {
			return nil, err
		}
		var docs []T
		if err := cur.All(ctx, &docs); err != nil {
			return nil, err
		}
		out = append(out, docs...)
	}
	return out, nil
}

// unique returns the ids once each, ordered.
func unique(ids []bson.ObjectID) []bson.ObjectID {
	out := slices.Clone(ids)
	slices.SortFunc(out, compareIDs)
	return slices.Compact(out)
}

func compareIDs(a, b bson.ObjectID) int { return slices.Compare(a[:], b[:]) }
