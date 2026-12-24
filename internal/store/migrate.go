package store

import (
	"context"
	"errors"
	"fmt"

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

// Migrate creates every index and rewrites data stored in an older shape. It
// is idempotent: re-running it on a migrated database changes nothing. Only
// `partbook migrate` calls it; the server never creates indexes. Collections
// are created implicitly by the first index.
func Migrate(ctx context.Context, db *mongo.Database) error {
	all := indexes()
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
		if _, err := db.Collection(coll).Indexes().CreateMany(ctx, models); err != nil {
			return fmt.Errorf("create indexes on %s: %w", coll, err)
		}
	}
	if err := dropIndex(ctx, db, AuditEvents, "at_id_desc"); err != nil {
		return err
	}
	return convertAuditChanges(ctx, db)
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
