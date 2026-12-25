package store

// Writes of an external source's apply. Every other write of this package
// refuses a document that a source manages (guardManaged, guardManagedDelete);
// WriteManaged is the only way around that guard, and it in turn refuses
// documents the given source does not own, except one that nobody manages in a
// write that is marked as taking it over.

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ManagedWrite is one document change of a source's apply.
type ManagedWrite struct {
	Kind Kind
	// Action is the natural action: create, update, deactivate, activate or
	// delete.
	Action string
	Before Doc // the stored document; nil for create
	// Adopt marks the source taking over a document: Before is managed by
	// nobody, After by the source.
	Adopt bool
	// After is the new state; nil for delete. WriteManaged sets its common
	// fields except ID and ManagedBy.
	After Doc
	// Extra holds audited fields that are not part of the view.
	Extra Extra
	// Park, when set, is $set on the stored document before any replace to get
	// its unique values out of the way of other documents of the same write
	// (two names that are swapped). The replace then overwrites it.
	Park bson.D
}

// WriteManaged writes each changed document of a source once: version +1,
// updatedAt/updatedBy, filter {_id, version}, and one audit event. It must run
// inside a transaction.
//
// Unique indexes are checked on every write, so deletes and deactivations go
// first, then the parking, the replaces and the inserts. A duplicate key that
// still happens (a concurrent writer) is 409 duplicate.
func (s *Store) WriteManaged(ctx context.Context, actor Actor, source string, writes []ManagedWrite) error {
	if mongo.SessionFromContext(ctx) == nil {
		return errors.New("store: WriteManaged needs a transaction")
	}
	var audits []audit
	var deletes, deactivations, parks, replaces, inserts batches
	for _, w := range writes {
		owned := []Doc{w.Before, w.After}
		if w.Adopt {
			if w.Before == nil || w.After == nil || w.Before.Common().ManagedBy != nil {
				return fmt.Errorf("store: %s: only a document that nobody manages can be adopted", w.Kind.Label)
			}
			owned = owned[1:]
		}
		for _, d := range owned {
			if d == nil {
				continue
			}
			if by := d.Common().ManagedBy; by == nil || by.Source != source {
				return fmt.Errorf("store: %s %s is not managed by source %q", w.Kind.Label, d.Common().ID.Hex(), source)
			}
		}
		var before, after map[string]any
		var id bson.ObjectID
		var err error
		if w.Before != nil {
			id = w.Before.Common().ID
			if before, err = Snapshot(w.Before.AuditView()); err != nil {
				return err
			}
		}
		var filter bson.D
		if w.Before != nil {
			filter = bson.D{{Key: "_id", Value: id}, {Key: "version", Value: w.Before.Common().Version}}
		}
		switch {
		case w.After == nil:
			deletes.add(w.Kind, mongo.NewDeleteOneModel().SetFilter(filter))
		case w.Before == nil:
			w.After.Common().Init(actor)
			id = w.After.Common().ID
			inserts.add(w.Kind, mongo.NewInsertOneModel().SetDocument(w.After))
		default:
			m, old := w.After.Common(), w.Before.Common()
			m.ID, m.Version, m.CreatedAt, m.CreatedBy = old.ID, old.Version, old.CreatedAt, old.CreatedBy
			m.Touch(actor)
			model := mongo.NewReplaceOneModel().SetFilter(filter).SetReplacement(w.After)
			if w.Action == ActionDeactivate {
				deactivations.add(w.Kind, model)
				break
			}
			if w.Park != nil {
				parks.add(w.Kind, mongo.NewUpdateOneModel().SetFilter(filter).
					SetUpdate(bson.D{{Key: "$set", Value: w.Park}}))
			}
			replaces.add(w.Kind, model)
		}
		if w.After != nil {
			if after, err = Snapshot(w.After.AuditView()); err != nil {
				return err
			}
		}
		for f, t := range w.Extra {
			if before != nil && t.Before != nil {
				before[f] = t.Before
			}
			if after != nil && t.After != nil {
				after[f] = t.After
			}
		}
		var changes []Change
		if w.After == nil {
			changes = DiffDelete(before)
		} else {
			changes = DiffSnapshots(before, after)
		}
		audits = append(audits, audit{w.Action, w.Kind.ObjectType, id, changes})
	}
	for _, b := range []*batches{&deletes, &deactivations, &parks, &replaces, &inserts} {
		for i, k := range b.kinds {
			models := b.models[i]
			res, err := s.DB.Collection(k.Collection).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true))
			if err != nil {
				return MapDuplicate(err, k)
			}
			if n := res.MatchedCount + res.DeletedCount + res.InsertedCount; n != int64(len(models)) {
				return fmt.Errorf("store: %s write applied to %d of %d documents", k.Label, n, len(models))
			}
		}
	}
	if len(audits) == 0 {
		return nil
	}
	slices.SortFunc(audits, func(a, b audit) int {
		return cmp.Or(strings.Compare(a.objectType, b.objectType), bytes.Compare(a.id[:], b.id[:]))
	})
	// The events are inserted in the order of the audit indexes that lead with
	// objectType and objectId. MongoDB slows down by orders of magnitude when
	// a large transaction inserts between keys that it has not committed yet
	// (20,000 parts took over 90 s instead of 4 s).
	events := make([]any, len(audits))
	for i, a := range audits {
		events[i] = newAuditEvent(ctx, actor, a.action, a.objectType, a.id, a.changes)
	}
	_, err := s.DB.Collection(AuditEvents).InsertMany(ctx, events)
	return err
}

// audit is an event of WriteManaged before it is built.
type audit struct {
	action, objectType string
	id                 bson.ObjectID
	changes            []Change
}

// batches groups write models by collection, in first-use order.
type batches struct {
	kinds  []Kind
	models [][]mongo.WriteModel
}

func (b *batches) add(k Kind, m mongo.WriteModel) {
	i := slices.IndexFunc(b.kinds, func(x Kind) bool { return x.Collection == k.Collection })
	if i < 0 {
		i = len(b.kinds)
		b.kinds, b.models = append(b.kinds, k), append(b.models, nil)
	}
	b.models[i] = append(b.models[i], m)
}

// SetAncestorIDs rewrites the ancestorIds of categories. It is derived data:
// no version bump and no audit event, also for managed categories.
func (s *Store) SetAncestorIDs(ctx context.Context, ancestors map[bson.ObjectID][]bson.ObjectID) error {
	if len(ancestors) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, 0, len(ancestors))
	for id, anc := range ancestors {
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "_id", Value: id}}).
			SetUpdate(bson.D{{Key: "$set", Value: bson.D{{Key: "ancestorIds", Value: anc}}}}))
	}
	_, err := s.DB.Collection(Categories).BulkWrite(ctx, models)
	return err
}

// firstSourceVersion is the version of a source before anything changed it. It
// must not be 0: that is httpx.NoMatchVersion, the version of an If-Match that
// never matches.
const firstSourceVersion = 1

// sourceRecord is a document of the externalSources collection.
type sourceRecord struct {
	Name    string `bson:"_id"`
	Version int    `bson:"version"`
}

// SourceVersion returns the version of a source: 1, plus one for every apply
// that changed something.
func (s *Store) SourceVersion(ctx context.Context, name string) (int, error) {
	var r sourceRecord
	err := s.DB.Collection(ExternalSources).FindOne(ctx, bson.D{{Key: "_id", Value: name}}).Decode(&r)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return firstSourceVersion, nil
	}
	return r.Version, err
}

// LockSource is SourceVersion that also writes the source's record (creating
// it), so that of two transactions applying one source, one gets a write
// conflict, is retried and sees the other's result. Must run inside a
// transaction. The first two applies of a new source can instead fail with a
// duplicate-key error, which the caller retries.
func (s *Store) LockSource(ctx context.Context, name string) (int, error) {
	var r sourceRecord
	err := s.DB.Collection(ExternalSources).FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: name}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "lock", Value: 1}}},
			{Key: "$setOnInsert", Value: bson.D{{Key: "version", Value: firstSourceVersion}}},
		},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&r)
	return r.Version, err
}

// SetSourceVersion stores the version of a source locked with LockSource.
func (s *Store) SetSourceVersion(ctx context.Context, name string, version int) error {
	_, err := s.DB.Collection(ExternalSources).UpdateOne(ctx, bson.D{{Key: "_id", Value: name}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "version", Value: version}}}})
	return err
}
