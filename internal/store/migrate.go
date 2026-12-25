package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// CICollation makes an index (and unique constraint) case-insensitive; a query
// must use it too to be answered by such an index.
func CICollation() *options.Collation {
	return &options.Collation{Locale: "en", Strength: 2}
}

func idx(name string, keys bson.D) mongo.IndexModel {
	return mongo.IndexModel{Keys: keys, Options: options.Index().SetName(name)}
}

// uniqueCI is a unique, case-insensitive index.
func uniqueCI(name string, keys bson.D) mongo.IndexModel {
	return mongo.IndexModel{Keys: keys, Options: options.Index().SetName(name).SetUnique(true).SetCollation(CICollation())}
}

func stringOnly(field string) bson.D {
	return bson.D{{Key: field, Value: bson.D{{Key: "$type", Value: "string"}}}}
}

// activeOnly limits a partial index to documents with status "active".
func activeOnly() bson.D {
	return bson.D{{Key: "status", Value: "active"}}
}

// managedByKey makes (source, key) unique among the documents an external
// source manages, case-sensitively. Partial, so the others are not covered.
func managedByKey() mongo.IndexModel {
	return mongo.IndexModel{
		Keys: bson.D{{Key: "managedBy.source", Value: 1}, {Key: "managedBy.key", Value: 1}},
		Options: options.Index().SetName("managedBy_source_key_unique").SetUnique(true).
			SetPartialFilterExpression(stringOnly("managedBy.source")),
	}
}

// indexes returns the indexes of every collection.
func indexes() map[string][]mongo.IndexModel {
	return map[string][]mongo.IndexModel{
		Categories: {
			uniqueCI("parentId_name_ci_unique", bson.D{{Key: "parentId", Value: 1}, {Key: "name", Value: 1}}),
			idx("ancestorIds", bson.D{{Key: "ancestorIds", Value: 1}}),
			managedByKey(),
		},
		ParameterTemplates: {
			uniqueCI("name_ci_unique", bson.D{{Key: "name", Value: 1}}),
			managedByKey(),
		},
		CategoryParameters: {
			{Keys: bson.D{{Key: "categoryId", Value: 1}, {Key: "templateId", Value: 1}},
				Options: options.Index().SetName("categoryId_templateId_unique").SetUnique(true)},
			// Finds the categories using a template (dependency checks).
			idx("templateId", bson.D{{Key: "templateId", Value: 1}}),
		},
		Parts: {
			idx("categoryId", bson.D{{Key: "categoryId", Value: 1}}),
			idx("variantOfId", bson.D{{Key: "variantOfId", Value: 1}}),
			idx("parameters.templateId", bson.D{{Key: "parameters.templateId", Value: 1}}),
			idx("status", bson.D{{Key: "status", Value: 1}}),
			// GET /parts orders by (name, _id), case-insensitively, with a
			// keyset cursor on the same pair; the first index serves the
			// status filter, the second status=all. Nothing indexes
			// updatedAt: sorting by it with a limit needs bounded memory, and
			// a descending index slows large transactions (see AuditEvents).
			{Keys: bson.D{{Key: "status", Value: 1}, {Key: "name", Value: 1}, {Key: "_id", Value: 1}},
				Options: options.Index().SetName("status_name_id_ci").SetCollation(CICollation())},
			{Keys: bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}},
				Options: options.Index().SetName("name_id_ci").SetCollation(CICollation())},
			managedByKey(),
		},
		Companies: {
			uniqueCI("name_ci_unique", bson.D{{Key: "name", Value: 1}}),
			// nameKeys holds the name and every alias, so this multikey index
			// makes them unique across all companies, with the same collation
			// as name_ci_unique. Companies must have nameKeys before it is
			// created (see backfillCompanies).
			uniqueCI("nameKeys_ci_unique", bson.D{{Key: "nameKeys", Value: 1}}),
			managedByKey(),
		},
		ManufacturerParts: {
			// Unique only among active manufacturer parts, so a future part
			// revision can reuse the mpn once the old one is deactivated.
			{Keys: bson.D{{Key: "companyId", Value: 1}, {Key: "mpn", Value: 1}},
				Options: options.Index().SetName("companyId_mpn_ci_active_unique").SetUnique(true).
					SetCollation(CICollation()).SetPartialFilterExpression(activeOnly())},
			idx("partId", bson.D{{Key: "partId", Value: 1}}),
			managedByKey(),
		},
		SupplierParts: {
			// Unique only among active supplier parts that have a sku (see the
			// manufacturerParts index above).
			{Keys: bson.D{{Key: "companyId", Value: 1}, {Key: "sku", Value: 1}},
				Options: options.Index().SetName("companyId_sku_ci_active_unique").SetUnique(true).
					SetCollation(CICollation()).SetPartialFilterExpression(append(stringOnly("sku"), activeOnly()...))},
			idx("partId", bson.D{{Key: "partId", Value: 1}}),
			// In-use checks for companies and manufacturer parts.
			idx("companyId", bson.D{{Key: "companyId", Value: 1}}),
			idx("manufacturerPartId", bson.D{{Key: "manufacturerPartId", Value: 1}}),
			managedByKey(),
		},
		AuditEvents: {
			idx("objectType_objectId_at", bson.D{{Key: "objectType", Value: 1}, {Key: "objectId", Value: 1}, {Key: "at", Value: 1}}),
			// GET /audit-events lists newest first, ordered by
			// (at, _id) with a keyset cursor on the same pair, so every filter
			// combination has an index that ends in at, _id (read backwards)
			// and MongoDB never sorts in memory. All of them are ascending: a
			// large transaction that keeps inserting before uncommitted keys,
			// as a descending index on at makes it, slows down by orders of
			// magnitude and can exceed its lifetime.
			idx("at_id", bson.D{{Key: "at", Value: 1}, {Key: "_id", Value: 1}}),
			idx("objectType_at_id", bson.D{{Key: "objectType", Value: 1}, {Key: "at", Value: 1}, {Key: "_id", Value: 1}}),
			idx("objectType_objectId_at_id", bson.D{{Key: "objectType", Value: 1}, {Key: "objectId", Value: 1}, {Key: "at", Value: 1}, {Key: "_id", Value: 1}}),
			{Keys: bson.D{{Key: "importId", Value: 1}, {Key: "at", Value: 1}, {Key: "_id", Value: 1}},
				Options: options.Index().SetName("importId_at_id").SetPartialFilterExpression(stringOnly("importId"))},
			idx("actor.id_at_id", bson.D{{Key: "actor.id", Value: 1}, {Key: "at", Value: 1}, {Key: "_id", Value: 1}}),
		},
	}
}

// retiredIndexes are the indexes that earlier versions created and no version
// needs any more; Migrate drops them. Apart from these and the ones of
// indexes(), it never touches an index.
var retiredIndexes = map[string][]string{
	ManufacturerParts: {"companyId_mpn_ci_unique"},
	SupplierParts:     {"companyId_sku_ci_unique"},
	AuditEvents:       {"at_desc", "at_id_desc", "importId_at", "actor.id_at"},
}

// Migrate creates every index and rewrites data stored in an older shape. It
// is idempotent: re-running it on a migrated database changes nothing. Only
// `partbook migrate` calls it; the server never creates indexes. Collections
// are created implicitly by the first index.
//
// An index that has a wanted name but another definition is dropped and
// created again, except a unique one that has to stay unique: MongoDB cannot
// swap it in one step, so writes made in between (by a server of the previous
// version, say) would not be checked, and if they duplicated a value the index
// could not be created any more. Migrate then fails before changing anything
// and leaves it to the operator, who can stop the servers first.
//
// Several runs at the same time are safe (see dropStale).
func Migrate(ctx context.Context, db *mongo.Database) error {
	all := indexes()
	stale, retired, err := oldIndexes(ctx, db, all)
	if err != nil {
		return err
	}
	for _, coll := range Collections {
		models := all[coll]
		if coll == ExternalSources {
			// Looked up by _id only; created so that the first apply does not
			// have to create it inside its transaction.
			if err := createCollection(ctx, db, coll); err != nil {
				return err
			}
			continue
		}
		if len(models) == 0 {
			return fmt.Errorf("no index definitions for collection %q", coll)
		}
		if coll == Companies {
			if err := backfillCompanies(ctx, db); err != nil {
				return err
			}
		}
		if len(stale[coll]) > 0 {
			if err := dropStale(ctx, db, coll, models); err != nil {
				return err
			}
		}
		if _, err := db.Collection(coll).Indexes().CreateMany(ctx, models); err != nil {
			return fmt.Errorf("create indexes on %s: %w", coll, err)
		}
	}
	// After the new indexes exist, so that nothing is uncovered in between.
	for _, coll := range Collections {
		for _, name := range retired[coll] {
			if err := dropIndex(ctx, db, coll, name); err != nil {
				return err
			}
		}
	}
	return convertAuditChanges(ctx, db)
}

// migrationLock is a collection with one document, which dropStale writes to
// exclude other runs. It holds no data, so it is not one of Collections.
const migrationLock = "migrationLock"

// dropStaleTimeout is below the 60 seconds after which MongoDB by default
// aborts a transaction, and with it releases the lock of dropStale.
const dropStaleTimeout = 45 * time.Second

// dropStale drops the indexes of a collection that have a wanted name but
// another definition. Another run of Migrate may have replaced them since the
// caller looked, and dropping its new index would leave a unique one missing
// while servers write. So it looks again, and lets no other run in between
// looking and dropping: the open transaction holds a write to one document,
// which makes the same write of another run fail and be retried. If this
// process dies, MongoDB ends the transaction. The indexes themselves are read
// and dropped outside it, as a transaction cannot drop any.
func dropStale(ctx context.Context, db *mongo.Database, coll string, models []mongo.IndexModel) error {
	if err := createCollection(ctx, db, migrationLock); err != nil {
		return err
	}
	st := &Store{Client: db.Client(), DB: db}
	return st.WithTransaction(ctx, func(tx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, dropStaleTimeout) // not of the transaction
		defer cancel()
		if _, err := db.Collection(migrationLock).UpdateOne(tx, bson.D{{Key: "_id", Value: "indexes"}},
			bson.D{{Key: "$inc", Value: bson.D{{Key: "runs", Value: 1}}}}, options.UpdateOne().SetUpsert(true)); err != nil {
			return fmt.Errorf("lock the indexes: %w", err)
		}
		stale, _, err := oldIndexes(ctx, db, map[string][]mongo.IndexModel{coll: models})
		if err != nil {
			return err
		}
		for _, name := range stale[coll] {
			slog.Info("rebuilding an index whose definition changed", "collection", coll, "index", name)
			if err := dropIndex(ctx, db, coll, name); err != nil {
				return err
			}
		}
		return nil
	})
}

// indexNotFound is the server error code of dropping a missing index.
const indexNotFound = 27

// dropIndex removes an index that an earlier version created, if it is there.
func dropIndex(ctx context.Context, db *mongo.Database, coll, name string) error {
	err := db.Collection(coll).Indexes().DropOne(ctx, name)
	var se mongo.ServerError
	if err != nil && (!errors.As(err, &se) || !se.HasErrorCode(indexNotFound)) {
		return fmt.Errorf("drop index %s on %s: %w", name, coll, err)
	}
	return nil
}

// namespaceExists is the server error code of creating an existing collection.
const namespaceExists = 48

func createCollection(ctx context.Context, db *mongo.Database, name string) error {
	err := db.CreateCollection(ctx, name)
	var se mongo.ServerError
	if err != nil && (!errors.As(err, &se) || !se.HasErrorCode(namespaceExists)) {
		return fmt.Errorf("create collection %s: %w", name, err)
	}
	return nil
}

// auditBatchSize is how many audit events convertAuditChanges loads at once.
const auditBatchSize = 500

// convertAuditChanges rewrites the changes of audit events that hold the
// document {field: {before, after}} into the array of {field, from, to} (see
// Changes). Nothing else of an event is touched.
func convertAuditChanges(ctx context.Context, db *mongo.Database) error {
	// $type "object" alone also matches an array that contains documents.
	legacy := bson.E{Key: "changes", Value: bson.D{
		{Key: "$type", Value: "object"},
		{Key: "$not", Value: bson.D{{Key: "$type", Value: "array"}}},
	}}
	coll := db.Collection(AuditEvents)
	var last bson.ObjectID
	for {
		cur, err := coll.Find(ctx, bson.D{legacy, {Key: "_id", Value: bson.D{{Key: "$gt", Value: last}}}},
			options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(auditBatchSize).
				SetProjection(bson.D{{Key: "changes", Value: 1}}))
		if err != nil {
			return fmt.Errorf("find old audit events: %w", err)
		}
		var events []struct {
			ID      bson.ObjectID `bson:"_id"`
			Changes Changes       `bson:"changes"`
		}
		if err := cur.All(ctx, &events); err != nil {
			return fmt.Errorf("read old audit events: %w", err)
		}
		if len(events) == 0 {
			return nil
		}
		models := make([]mongo.WriteModel, len(events))
		for i, ev := range events {
			models[i] = mongo.NewUpdateOneModel().
				SetFilter(bson.D{{Key: "_id", Value: ev.ID}, legacy}).
				SetUpdate(bson.D{{Key: "$set", Value: bson.D{{Key: "changes", Value: ev.Changes}}}})
		}
		if _, err := coll.BulkWrite(ctx, models); err != nil {
			return fmt.Errorf("convert old audit events: %w", err)
		}
		last = events[len(events)-1].ID
	}
}

// backfillCompanies gives companies written before aliases existed the new
// fields: aliases [], nameKeys [name], defaultCurrency null. It runs before
// the nameKeys index is created (documents without the field would all index
// as null and collide) and is idempotent. It is a schema migration, so it
// neither bumps version nor writes audit events.
func backfillCompanies(ctx context.Context, db *mongo.Database) error {
	missing := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "aliases", Value: bson.D{{Key: "$exists", Value: false}}}},
		bson.D{{Key: "nameKeys", Value: bson.D{{Key: "$exists", Value: false}}}},
		bson.D{{Key: "defaultCurrency", Value: bson.D{{Key: "$exists", Value: false}}}},
	}}}
	update := mongo.Pipeline{{{Key: "$set", Value: bson.D{
		{Key: "aliases", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$aliases", bson.A{}}}}},
		{Key: "nameKeys", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$nameKeys", bson.D{{Key: "$concatArrays", Value: bson.A{
			bson.A{"$name"}, bson.D{{Key: "$ifNull", Value: bson.A{"$aliases", bson.A{}}}}}}}}}}},
		{Key: "defaultCurrency", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$defaultCurrency", nil}}}},
	}}}}
	if _, err := db.Collection(Companies).UpdateMany(ctx, missing, update); err != nil {
		return fmt.Errorf("backfill companies: %w", err)
	}
	return nil
}

// indexDef is what two definitions of an index are compared by.
type indexDef struct {
	keys      []bson.E // in order, which matters
	unique    bool
	sparse    bool
	expires   any
	partial   any
	collation map[string]any
}

// differences names the parts in which two definitions differ.
func (a indexDef) differences(b indexDef) []string {
	var out []string
	for _, p := range []struct {
		name string
		a, b any
	}{
		{"keys", a.keys, b.keys}, {"unique", a.unique, b.unique}, {"sparse", a.sparse, b.sparse},
		{"expireAfterSeconds", a.expires, b.expires}, {"partial filter", a.partial, b.partial},
		{"collation", a.collation, b.collation},
	} {
		if !reflect.DeepEqual(p.a, p.b) {
			out = append(out, p.name)
		}
	}
	return out
}

// canonical turns a BSON value into one that reflect.DeepEqual compares as
// the server does: numbers by value, and documents regardless of field order.
func canonical(v any) any {
	switch x := v.(type) {
	case bson.D:
		m := make(map[string]any, len(x))
		for _, e := range x {
			m[e.Key] = canonical(e.Value)
		}
		return m
	case bson.A:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = canonical(e)
		}
		return out
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	}
	return v
}

// newIndexDef builds an indexDef from the fields of an index specification.
func newIndexDef(keys bson.D, unique, sparse bool, expires any, partial, collation bson.D) indexDef {
	def := indexDef{unique: unique, sparse: sparse, expires: canonical(expires)}
	for _, k := range keys {
		def.keys = append(def.keys, bson.E{Key: k.Key, Value: canonical(k.Value)})
	}
	if partial != nil {
		def.partial = canonical(partial)
	}
	if collation != nil {
		// The server reports every field of a collation, those left to their
		// defaults included, and the version of its collation library.
		def.collation = map[string]any{
			"caseLevel": false, "caseFirst": "off", "strength": float64(3), "numericOrdering": false,
			"alternate": "non-ignorable", "maxVariable": "punct", "normalization": false, "backwards": false,
		}
		for _, e := range collation {
			if e.Key != "version" {
				def.collation[e.Key] = canonical(e.Value)
			}
		}
	}
	return def
}

// wantedIndex returns the name and definition of an index of indexes().
func wantedIndex(model mongo.IndexModel) (string, indexDef, error) {
	var o options.IndexOptions
	for _, set := range model.Options.List() {
		if err := set(&o); err != nil {
			return "", indexDef{}, err
		}
	}
	keys, ok := model.Keys.(bson.D)
	if o.Name == nil || !ok {
		return "", indexDef{}, errors.New("an index needs a name and bson.D keys")
	}
	var partial, collation bson.D
	if o.PartialFilterExpression != nil {
		if partial, ok = o.PartialFilterExpression.(bson.D); !ok {
			return "", indexDef{}, fmt.Errorf("index %s: the partial filter must be a bson.D", *o.Name)
		}
	}
	if c := o.Collation; c != nil {
		collation = bson.D{{Key: "locale", Value: c.Locale}}
		add := func(set bool, key string, v any) {
			if set {
				collation = append(collation, bson.E{Key: key, Value: v})
			}
		}
		add(c.CaseLevel, "caseLevel", c.CaseLevel)
		add(c.CaseFirst != "", "caseFirst", c.CaseFirst)
		add(c.Strength != 0, "strength", c.Strength)
		add(c.NumericOrdering, "numericOrdering", c.NumericOrdering)
		add(c.Alternate != "", "alternate", c.Alternate)
		add(c.MaxVariable != "", "maxVariable", c.MaxVariable)
		add(c.Normalization, "normalization", c.Normalization)
		add(c.Backwards, "backwards", c.Backwards)
	}
	unique := o.Unique != nil && *o.Unique
	sparse := o.Sparse != nil && *o.Sparse
	var expires any
	if o.ExpireAfterSeconds != nil {
		expires = *o.ExpireAfterSeconds
	}
	return *o.Name, newIndexDef(keys, unique, sparse, expires, partial, collation), nil
}

// existingIndexes returns the indexes of a collection by name; none when the
// collection does not exist.
func existingIndexes(ctx context.Context, db *mongo.Database, coll string) (map[string]indexDef, error) {
	cur, err := db.Collection(coll).Indexes().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list indexes on %s: %w", coll, err)
	}
	var specs []struct {
		Name      string `bson:"name"`
		Keys      bson.D `bson:"key"`
		Unique    bool   `bson:"unique"`
		Sparse    bool   `bson:"sparse"`
		Expires   any    `bson:"expireAfterSeconds"`
		Partial   bson.D `bson:"partialFilterExpression"`
		Collation bson.D `bson:"collation"`
	}
	if err := cur.All(ctx, &specs); err != nil {
		return nil, fmt.Errorf("list indexes on %s: %w", coll, err)
	}
	out := make(map[string]indexDef, len(specs))
	for _, s := range specs {
		out[s.Name] = newIndexDef(s.Keys, s.Unique, s.Sparse, s.Expires, s.Partial, s.Collation)
	}
	return out, nil
}

// oldIndexes returns, by collection, the names of the wanted indexes that
// exist with another definition and can be rebuilt, and of the retired ones
// that exist: dropping an index takes an exclusive lock on the collection even
// when there is no such index. It fails, naming all of them, when some of the
// former are unique and have to stay so (see Migrate).
func oldIndexes(ctx context.Context, db *mongo.Database, all map[string][]mongo.IndexModel) (stale, retired map[string][]string, err error) {
	stale, retired = map[string][]string{}, map[string][]string{}
	var refused []error
	for _, coll := range Collections {
		if len(all[coll]) == 0 {
			continue
		}
		have, err := existingIndexes(ctx, db, coll)
		if err != nil {
			return nil, nil, err
		}
		for _, name := range retiredIndexes[coll] {
			if _, ok := have[name]; ok {
				retired[coll] = append(retired[coll], name)
			}
		}
		for _, model := range all[coll] {
			name, want, err := wantedIndex(model)
			if err != nil {
				return nil, nil, err
			}
			got, ok := have[name]
			if !ok {
				continue
			}
			diff := got.differences(want)
			switch {
			case len(diff) == 0:
			case got.unique && want.unique:
				refused = append(refused, fmt.Errorf("unique index %q on %s exists with another definition (%s differs). "+
					"migrate does not rebuild it, as nothing would enforce uniqueness while it is missing: "+
					"stop every partbook server, run db.getCollection(%q).dropIndex(%q) in mongosh and run migrate again "+
					"(creating it fails if the data has duplicates under the new definition)",
					name, coll, strings.Join(diff, ", "), coll, name))
			default:
				stale[coll] = append(stale[coll], name)
			}
		}
	}
	return stale, retired, errors.Join(refused...)
}
