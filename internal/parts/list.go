package parts

import (
	"context"
	"fmt"
	"net/url"
	"regexp"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

const (
	// listBatchSize is how many parts are read at a time when the filters
	// need their effective parameters.
	listBatchSize = 500
	// paramSortCap is the most parts a param sort, which holds them all in
	// memory, accepts.
	paramSortCap = 20000
)

// List implements GET /parts: a MongoDB prefilter on plain fields (the search
// text for q, category subtree, status, flags,
// trackingMode, variantOf), the param and missingParameters filters on the
// effective parameters, the sort and the keyset page. MongoDB sorts and pages
// by relevance, name and updatedAt (see listSorted); a param sort happens in memory (see
// listByParam). include=manufacturerParts adds those of the parts of the page.
// groupVariants=true leaves variants without rows of their own (see
// groupVariants) and adds variantCounts to the template parts.
func (s *Service) List(ctx context.Context, vals url.Values) (*Page, error) {
	raw, err := ParseListQuery(vals)
	if err != nil {
		return nil, err
	}
	return s.run(ctx, raw)
}

// Variants implements GET /parts/{id}/variants: the parts whose variantOfId is
// id, ordered by name then id, status filter (default active), include and
// paging as in List.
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
	if q.GroupVariants {
		if filter, err = s.groupVariants(ctx, q, filter); err != nil {
			return nil, err
		}
	}
	var page []Candidate
	var next *string
	if q.Sorter.kind == sortParam {
		page, next, err = s.listByParam(ctx, q, filter)
	} else {
		page, next, err = s.listSorted(ctx, q, filter)
	}
	if err != nil {
		return nil, err
	}
	var mps map[bson.ObjectID][]sourcing.ManufacturerPartSummary
	if raw.IncludeManufacturerParts {
		ids := make([]bson.ObjectID, len(page))
		for i, c := range page {
			ids[i] = c.Part.ID
		}
		if mps, err = sourcing.ActiveManufacturerParts(ctx, s.st, ids); err != nil {
			return nil, err
		}
	}
	var counts map[bson.ObjectID]*VariantCounts
	if q.GroupVariants {
		if counts, err = s.variantCounts(ctx, q, page); err != nil {
			return nil, err
		}
	}
	out := &Page{Items: make([]PartListItem, len(page)), NextCursor: next}
	for i, c := range page {
		out.Items[i] = PartListItem{
			PartRead:          c.read(),
			ManufacturerParts: mps[c.Part.ID],
			VariantCounts:     counts[c.Part.ID],
		}
	}
	return out, nil
}

// listSorted pages a sort that MongoDB does. It looks for one match more than
// the page holds, to know whether there is a next page. Without filters on
// effective parameters that is a query with a limit; with them it reads the
// sorted parts in batches until enough match.
//
// The cursor reads no snapshot, so a part renamed (or updated) between two
// batches can move ahead and come again; it is listed once, and the page may
// then be shorter than the limit although a next page exists. One that moves
// from ahead to behind the position read is missed, as between two pages.
func (s *Service) listSorted(ctx context.Context, q *Query, filter bson.D) ([]Candidate, *string, error) {
	var after bson.D
	if q.Cursor != "" {
		var err error
		if after, err = q.Sorter.after(q.Cursor); err != nil {
			return nil, nil, err
		}
	}
	batch := s.listBatchSize
	if !q.NeedsEffective() {
		batch = q.Limit + 1
	}
	cur, err := s.sorted(ctx, q, filter, after, batch)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = cur.Close(ctx) }()

	var found []*Part
	listed := map[bson.ObjectID]bool{}
	add := func(p *Part) {
		if !listed[p.ID] {
			listed[p.ID] = true
			found = append(found, p)
		}
	}
	more := false
	for len(found) <= q.Limit {
		ps, err := s.nextParts(ctx, cur, batch)
		if err != nil {
			return nil, nil, err
		}
		if len(ps) == 0 {
			break
		}
		if !q.NeedsEffective() {
			for _, p := range ps {
				add(p)
			}
			// By the rows read, not by those listed: skipping a repeated one
			// must not end the paging.
			more = len(ps) == batch
			break
		}
		cands, err := s.candidates(ctx, ps)
		if err != nil {
			return nil, nil, err
		}
		for _, c := range cands {
			if q.matchRow(c) {
				add(c.Part)
			}
		}
	}
	var next *string
	if more || len(found) > q.Limit {
		found = found[:min(len(found), q.Limit)]
		c, err := q.Sorter.cursorAt(found[len(found)-1])
		if err != nil {
			return nil, nil, err
		}
		next = &c
	}
	page, err := s.candidates(ctx, found)
	return page, next, err
}

// sorted returns a cursor on the parts that filter keeps, in the order of the
// sort, from after on (nil from the start). Without filters on effective
// parameters it ends after batch parts.
func (s *Service) sorted(ctx context.Context, q *Query, filter, after bson.D, batch int) (*mongo.Cursor, error) {
	coll := s.st.DB.Collection(store.Parts)
	if q.Sorter.kind == sortRelevance {
		// The level is computed, so it takes an aggregation.
		pipeline := mongo.Pipeline{{{Key: "$match", Value: filter}}, q.Sorter.levelStage()}
		if after != nil {
			pipeline = append(pipeline, bson.D{{Key: "$match", Value: after}})
		}
		pipeline = append(pipeline, bson.D{{Key: "$sort", Value: q.Sorter.order()}})
		opts := options.Aggregate().SetCollation(store.CICollation()).SetBatchSize(int32(batch))
		if q.NeedsEffective() {
			opts.SetAllowDiskUse(true)
		} else {
			pipeline = append(pipeline, bson.D{{Key: "$limit", Value: batch}})
		}
		return coll.Aggregate(ctx, pipeline, opts)
	}
	if after != nil {
		filter = bson.D{{Key: "$and", Value: bson.A{filter, after}}}
	}
	opts := options.Find().SetSort(q.Sorter.order())
	if q.Sorter.kind == sortName {
		opts.SetCollation(store.CICollation())
	}
	if q.NeedsEffective() {
		// No limit, so a sort without an index may outgrow its memory.
		opts.SetBatchSize(int32(batch)).SetAllowDiskUse(true)
	} else {
		opts.SetLimit(int64(batch))
	}
	return coll.Find(ctx, filter, opts)
}

// nextParts reads up to n parts from cur; none means the end.
func (s *Service) nextParts(ctx context.Context, cur *mongo.Cursor, n int) ([]*Part, error) {
	var ps []*Part
	for len(ps) < n && cur.Next(ctx) {
		p := &Part{}
		if err := cur.Decode(p); err != nil {
			return nil, err
		}
		ps = append(ps, p)
		if s.partRead != nil {
			s.partRead()
		}
	}
	return ps, cur.Err()
}

// listByParam pages a param sort: it loads what filtering and sorting need of
// every part the prefilter keeps, selects the page in memory (see
// Query.Select) and then loads the parts of the page.
func (s *Service) listByParam(ctx context.Context, q *Query, filter bson.D) ([]Candidate, *string, error) {
	ps, err := s.findParts(ctx, filter, options.Find().
		SetProjection(matchFields()).
		SetLimit(int64(s.paramSortCap)+1))
	if err != nil {
		return nil, nil, err
	}
	if len(ps) > s.paramSortCap {
		return nil, nil, apierr.InvalidRequest("too many parts to sort by a parameter", apierr.FieldError{
			Field: "sort", Code: domain.FieldOutOfRange,
			Message: fmt.Sprintf("more than %d parts match; narrow the search (for example with categoryId) to sort by a parameter", s.paramSortCap),
		})
	}
	cands, err := s.candidates(ctx, ps)
	if err != nil {
		return nil, nil, err
	}
	selected, next, err := q.Select(cands, q.Limit, q.Cursor)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]bson.ObjectID, len(selected))
	for i, c := range selected {
		ids[i] = c.Part.ID
	}
	full, err := s.findParts(ctx, bson.D{{Key: "_id", Value: idsIn(ids)}}, options.Find())
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[bson.ObjectID]*Part, len(full))
	for _, p := range full {
		byID[p.ID] = p
	}
	ordered := make([]*Part, 0, len(ids))
	for _, id := range ids {
		if p := byID[id]; p != nil { // else deleted since the first query
			ordered = append(ordered, p)
		}
	}
	page, err := s.candidates(ctx, ordered)
	return page, next, err
}

// matchFields projects what candidates and matching need of a part: the fields
// Effective reads.
func matchFields() bson.D {
	return bson.D{{Key: "categoryId", Value: 1}, {Key: "isTemplate", Value: 1}, {Key: "variantOfId", Value: 1}, {Key: "parameters", Value: 1},
		{Key: "variantParameters", Value: 1}}
}

func (s *Service) findParts(ctx context.Context, filter bson.D, opts *options.FindOptionsBuilder) ([]*Part, error) {
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	var ps []*Part
	if err := cur.All(ctx, &ps); err != nil {
		return nil, err
	}
	return ps, nil
}

// searchFilter matches the parts whose search text (see package search)
// contains every word, anywhere. A q that is as a whole a GTIN also matches the
// parts with a supplier part, of any status, with that barcode, in any of its
// lengths; never a part of a gtin.
func (s *Service) searchFilter(ctx context.Context, q string, words []string) (bson.E, error) {
	all := make(bson.A, len(words))
	for i, w := range words {
		all[i] = bson.D{{Key: "searchText", Value: bson.D{{Key: "$regex", Value: regexp.QuoteMeta(w)}}}}
	}
	text := bson.E{Key: "$and", Value: all}
	gtins := domain.GTINSpellings(q)
	if gtins == nil {
		return text, nil
	}
	ids := []bson.ObjectID{}
	res := s.st.DB.Collection(store.SupplierParts).Distinct(ctx, "partId",
		bson.D{{Key: "gtin", Value: bson.D{{Key: "$in", Value: gtins}}}})
	// Decode of a failed result reports a decoding error, not the cause.
	err := res.Err()
	if err == nil {
		err = res.Decode(&ids)
	}
	if err != nil {
		return bson.E{}, fmt.Errorf("search %s: %w", store.SupplierParts, err)
	}
	return bson.E{Key: "$or", Value: bson.A{
		bson.D{text},
		bson.D{{Key: "_id", Value: idsIn(ids)}},
	}}, nil
}

// prefilter builds the MongoDB filter for the plain-field conditions.
func (s *Service) prefilter(ctx context.Context, r *RawQuery) (bson.D, error) {
	f := bson.D{}
	if len(r.words) > 0 {
		e, err := s.searchFilter(ctx, r.Q, r.words)
		if err != nil {
			return nil, err
		}
		f = append(f, e)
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
