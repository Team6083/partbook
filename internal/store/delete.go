package store

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
)

// DeleteHooks are the entity specific parts of Delete. Both run inside the
// delete transaction with its ctx; either may be nil.
type DeleteHooks[T Doc] struct {
	// InUse refuses the delete (409 in_use) when something still references
	// doc. It runs first, so nothing has been changed when it refuses.
	InUse func(ctx context.Context, doc T) error
	// Cascade deletes the documents that go with doc (use DeleteCascade so
	// each gets its own audit event) and may return extra audit changes for
	// doc's own event that are not part of its view (such as binding rows).
	Cascade func(ctx context.Context, doc T) (extra map[string]Change, err error)
}

// Delete is the shared implementation of the admin deletes (spec 4.4). In one
// transaction it loads the document (404 not_found), checks the version the
// caller read (409 version_conflict, details.version = current), runs
// h.InUse and h.Cascade, deletes the document with filter {_id, version} and
// writes the audit event: action "delete" (a WithAudit override still
// applies), changes = every field of the API view as {before: value, after:
// null} plus the extra changes of h.Cascade.
//
// Concurrency: the delete is a write to the document, and every write that
// creates a reference to it calls LockReferenced on it, so a delete racing
// with a new reference conflicts; one of the two then sees the other's
// committed result (the new reference is refused as 404/field error, or the
// delete finds it and answers 409 in_use).
func Delete[T Doc](ctx context.Context, s *Store, k Kind, actor Actor, id bson.ObjectID, version int, h DeleteHooks[T]) error {
	return s.WithTransaction(ctx, func(ctx context.Context) error {
		doc, err := Load[T](ctx, s, k, id)
		if err != nil {
			return err
		}
		if cur := doc.Common().Version; cur != version {
			return apierr.VersionConflict(cur)
		}
		if h.InUse != nil {
			if err := h.InUse(ctx, doc); err != nil {
				return err
			}
		}
		var extra map[string]Change
		if h.Cascade != nil {
			if extra, err = h.Cascade(ctx, doc); err != nil {
				return err
			}
		}
		changes, err := Diff(doc.AuditView(), nil)
		if err != nil {
			return err
		}
		for f, c := range extra {
			changes[f] = c
		}
		if err := deleteVersioned[T](ctx, s, k, id, version); err != nil {
			return err
		}
		return s.RecordAudit(ctx, actor, ActionDelete, k.ObjectType, id, changes)
	})
}

// deleteVersioned deletes the document if it still has the version the caller
// read, else it reports 409 version_conflict (or 404 when it is gone).
func deleteVersioned[T Doc](ctx context.Context, s *Store, k Kind, id bson.ObjectID, version int) error {
	res, err := s.DB.Collection(k.Collection).DeleteOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "version", Value: version}})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		cur, lerr := Load[T](ctx, s, k, id)
		if lerr != nil {
			return lerr
		}
		return apierr.VersionConflict(cur.Common().Version)
	}
	return nil
}

// DeleteCascade deletes every document of kind k matching filter, each with
// its own "delete" audit event holding its full pre-delete view, and returns
// how many it deleted. It is meant for Delete's Cascade hook (the documents
// that go with their owner) and must run inside a transaction. The owner is
// locked by the caller's own delete, so no version check is made here.
func DeleteCascade[T Doc](ctx context.Context, s *Store, k Kind, actor Actor, filter bson.D) (int, error) {
	cur, err := s.DB.Collection(k.Collection).Find(ctx, filter)
	if err != nil {
		return 0, err
	}
	var docs []T
	if err := cur.All(ctx, &docs); err != nil {
		return 0, err
	}
	for _, doc := range docs {
		id := doc.Common().ID
		changes, err := Diff(doc.AuditView(), nil)
		if err != nil {
			return 0, err
		}
		if _, err := s.DB.Collection(k.Collection).DeleteOne(ctx, bson.D{{Key: "_id", Value: id}}); err != nil {
			return 0, err
		}
		if err := s.RecordAudit(ctx, actor, ActionDelete, k.ObjectType, id, changes); err != nil {
			return 0, err
		}
	}
	return len(docs), nil
}
