package external

import (
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// stored is every document of the source, by id.
type stored struct {
	categories map[bson.ObjectID]*catalog.Category
	templates  map[bson.ObjectID]*catalog.ParameterTemplate
	companies  map[bson.ObjectID]*sourcing.Company
	parts      map[bson.ObjectID]*parts.Part
	mps        map[bson.ObjectID]*sourcing.ManufacturerPart
	sps        map[bson.ObjectID]*sourcing.SupplierPart
	rows       map[bson.ObjectID][]catalog.CategoryParameter // by category
	keys       map[string]storedKey
}

type storedKey struct {
	kind string
	id   bson.ObjectID
}

// kindNames are the collections and labels of the kinds of records.
var kindNames = map[string]store.Kind{
	imports.KindCategories: catalog.CategoryKind, imports.KindTemplates: catalog.TemplateKind,
	imports.KindCompanies: sourcing.CompanyKind, imports.KindParts: parts.PartKind,
	imports.KindMPs: sourcing.ManufacturerPartKind, imports.KindSPs: sourcing.SupplierPartKind,
}

// put adds an adopted document to those of the source.
func (s *stored) put(doc store.Doc) {
	id := doc.Common().ID
	switch d := doc.(type) {
	case *catalog.Category:
		s.categories[id] = d
	case *catalog.ParameterTemplate:
		s.templates[id] = d
	case *sourcing.Company:
		s.companies[id] = d
	case *parts.Part:
		s.parts[id] = d
	case *sourcing.ManufacturerPart:
		s.mps[id] = d
	case *sourcing.SupplierPart:
		s.sps[id] = d
	}
}

// lookup returns the document of id, nil when there is none.
func lookup[T any](m map[bson.ObjectID]*T, id bson.ObjectID) *T { return m[id] }

func loadKind[T any, P interface {
	*T
	store.Doc
}](ctx context.Context, r *run, collection, kind string) (map[bson.ObjectID]*T, error) {
	cur, err := r.st.DB.Collection(collection).Find(ctx, bson.D{{Key: "managedBy.source", Value: r.source}})
	if err != nil {
		return nil, err
	}
	var docs []*T
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]*T, len(docs))
	for _, d := range docs {
		m := P(d).Common()
		out[m.ID] = d
		r.stored.keys[m.ManagedBy.Key] = storedKey{kind, m.ID}
		r.names[m.ID] = m.ManagedBy.Key
	}
	return out, nil
}

func (r *run) load(ctx context.Context, state State) error {
	s := &r.stored
	s.keys = map[string]storedKey{}
	var err error
	if s.categories, err = loadKind[catalog.Category](ctx, r, store.Categories, imports.KindCategories); err != nil {
		return err
	}
	if s.templates, err = loadKind[catalog.ParameterTemplate](ctx, r, store.ParameterTemplates, imports.KindTemplates); err != nil {
		return err
	}
	if s.companies, err = loadKind[sourcing.Company](ctx, r, store.Companies, imports.KindCompanies); err != nil {
		return err
	}
	if s.parts, err = loadKind[parts.Part](ctx, r, store.Parts, imports.KindParts); err != nil {
		return err
	}
	if s.mps, err = loadKind[sourcing.ManufacturerPart](ctx, r, store.ManufacturerParts, imports.KindMPs); err != nil {
		return err
	}
	if s.sps, err = loadKind[sourcing.SupplierPart](ctx, r, store.SupplierParts, imports.KindSPs); err != nil {
		return err
	}
	if err := r.loadCandidates(ctx, state); err != nil {
		return err
	}
	ids := make([]bson.ObjectID, 0, len(s.categories))
	for id := range s.categories {
		ids = append(ids, id)
	}
	for id := range r.candidates[imports.KindCategories] {
		if s.categories[id] == nil {
			ids = append(ids, id)
		}
	}
	rows, err := findIn[catalog.CategoryParameter](ctx, r.st, store.CategoryParameters, "categoryId", ids, nil, nil)
	if err != nil {
		return err
	}
	s.rows = map[bson.ObjectID][]catalog.CategoryParameter{}
	for _, row := range rows {
		s.rows[row.CategoryID] = append(s.rows[row.CategoryID], row)
	}
	return nil
}

// loadCandidates reads the documents the state may adopt, whoever manages
// them.
func (r *run) loadCandidates(ctx context.Context, state State) error {
	ids := map[string][]bson.ObjectID{}
	want := func(kind, key string, a *Adopt) {
		if _, known := r.stored.keys[key]; known || a == nil {
			return
		}
		if id, err := bson.ObjectIDFromHex(a.ID); err == nil {
			ids[kind] = append(ids[kind], id)
		}
	}
	for _, c := range state.Categories {
		want(imports.KindCategories, c.Key, c.Adopt)
	}
	for _, t := range state.ParameterTemplates {
		want(imports.KindTemplates, t.Key, t.Adopt)
	}
	for _, c := range state.Companies {
		want(imports.KindCompanies, c.Key, c.Adopt)
	}
	for _, p := range state.Parts {
		want(imports.KindParts, p.Key, p.Adopt)
		for _, m := range p.ManufacturerParts {
			want(imports.KindMPs, m.Key, m.Adopt)
		}
		for _, s := range p.SupplierParts {
			want(imports.KindSPs, s.Key, s.Adopt)
		}
	}
	if err := loadByID[catalog.Category](ctx, r, imports.KindCategories, ids); err != nil {
		return err
	}
	if err := loadByID[catalog.ParameterTemplate](ctx, r, imports.KindTemplates, ids); err != nil {
		return err
	}
	if err := loadByID[sourcing.Company](ctx, r, imports.KindCompanies, ids); err != nil {
		return err
	}
	if err := loadByID[parts.Part](ctx, r, imports.KindParts, ids); err != nil {
		return err
	}
	if err := loadByID[sourcing.ManufacturerPart](ctx, r, imports.KindMPs, ids); err != nil {
		return err
	}
	return loadByID[sourcing.SupplierPart](ctx, r, imports.KindSPs, ids)
}

func loadByID[T any, P interface {
	*T
	store.Doc
}](ctx context.Context, r *run, kind string, ids map[string][]bson.ObjectID) error {
	docs, err := findIn[T](ctx, r.st, kindNames[kind].Collection, "_id", ids[kind], nil, nil)
	if err != nil {
		return err
	}
	out := make(map[bson.ObjectID]store.Doc, len(docs))
	for i := range docs {
		d := P(&docs[i])
		out[d.Common().ID] = d
	}
	r.candidates[kind] = out
	return nil
}

// inChunk is how many values one $in query holds.
const inChunk = 10000

// collated compares like the case-insensitive unique indexes.
func collated(o *options.FindOptionsBuilder) {
	o.SetCollation(&options.Collation{Locale: "en", Strength: 2})
}

// findIn returns the documents whose field is one of values and that match
// filter, in as few queries as the number of values allows. fields limits what
// is read (nil: everything). A document can be returned twice when field is an
// array.
func findIn[T, V any](ctx context.Context, st *store.Store, collection, field string, values []V, filter bson.D,
	fields []string, opts ...func(*options.FindOptionsBuilder)) ([]T, error) {
	var out []T
	for chunk := range slices.Chunk(values, inChunk) {
		o := options.Find()
		if fields != nil {
			projection := bson.D{}
			for _, f := range fields {
				projection = append(projection, bson.E{Key: f, Value: 1})
			}
			o.SetProjection(projection)
		}
		for _, set := range opts {
			set(o)
		}
		query := append(bson.D{{Key: field, Value: bson.D{{Key: "$in", Value: chunk}}}}, filter...)
		cur, err := st.DB.Collection(collection).Find(ctx, query, o)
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
