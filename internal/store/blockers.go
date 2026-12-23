package store

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
)

// BlockerSampleSize is how many blocking objects of each type a 409
// blocked_by_dependency names.
const BlockerSampleSize = 5

// objectCollections maps an audit object type to its collection.
var objectCollections = map[string]string{
	TypeCategory: Categories, TypeParameterTemplate: ParameterTemplates, TypePart: Parts,
	TypeCompany: Companies, TypeManufacturerPart: ManufacturerParts, TypeSupplierPart: SupplierParts,
}

// BlockerDoc holds the fields of a blocking document that its label comes
// from. Decode (and project) it when the blocking documents are picked in Go.
type BlockerDoc struct {
	ID   bson.ObjectID `bson:"_id"`
	Name string        `bson:"name"`
	MPN  string        `bson:"mpn"`
	SKU  *string       `bson:"sku"`
	URL  *string       `bson:"url"`
}

// label is what a person knows the object by: the mpn of a manufacturer
// part, the sku (else url) of a supplier part, the name of everything else.
func (d BlockerDoc) label(objectType string) string {
	switch objectType {
	case TypeManufacturerPart:
		return d.MPN
	case TypeSupplierPart:
		if d.SKU != nil {
			return *d.SKU
		}
		if d.URL != nil {
			return *d.URL
		}
		return ""
	}
	return d.Name
}

// Blocker collects the blocking objects of one type that are picked in Go.
// Add them in _id order so that the sample is deterministic.
type Blocker struct{ b apierr.Blocker }

// NewBlocker starts an empty Blocker for objectType.
func NewBlocker(objectType string) *Blocker {
	return &Blocker{apierr.Blocker{ObjectType: objectType, Sample: []apierr.BlockerSample{}}}
}

// Add counts d and keeps it in the sample while there is room.
func (b *Blocker) Add(d BlockerDoc) {
	b.b.Count++
	if len(b.b.Sample) < BlockerSampleSize {
		b.b.Sample = append(b.b.Sample, apierr.BlockerSample{ID: d.ID.Hex(), Label: d.label(b.b.ObjectType)})
	}
}

// Result returns what was collected; ok is false when nothing was added.
func (b *Blocker) Result() (blocker apierr.Blocker, ok bool) { return b.b, b.b.Count > 0 }

// Err returns nil when nothing was added, else 409 blocked_by_dependency.
func (b *Blocker) Err(message string) error {
	if b.b.Count == 0 {
		return nil
	}
	return apierr.BlockedByDependency(message, []apierr.Blocker{b.b})
}

// Dependency selects the objects of one type that would block an operation.
type Dependency struct {
	ObjectType string
	Filter     bson.D
}

// CheckDependencies returns 409 blocked_by_dependency listing, per dependency
// that matches anything, the number of matches and the first ones by _id; nil
// when none matches. It reads with ctx, so inside the caller's transaction.
func (s *Store) CheckDependencies(ctx context.Context, message string, deps ...Dependency) error {
	var blockers []apierr.Blocker
	for _, dep := range deps {
		coll := s.DB.Collection(objectCollections[dep.ObjectType])
		n, err := coll.CountDocuments(ctx, dep.Filter)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		cur, err := coll.Find(ctx, dep.Filter, options.Find().
			SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(BlockerSampleSize).
			SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "mpn", Value: 1}, {Key: "sku", Value: 1}, {Key: "url", Value: 1}}))
		if err != nil {
			return err
		}
		var docs []BlockerDoc
		if err := cur.All(ctx, &docs); err != nil {
			return err
		}
		b := NewBlocker(dep.ObjectType)
		for _, d := range docs {
			b.Add(d)
		}
		b.b.Count = int(n)
		blockers = append(blockers, b.b)
	}
	if len(blockers) == 0 {
		return nil
	}
	return apierr.BlockedByDependency(message, blockers)
}
