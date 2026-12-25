package store

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
)

// DeleteHooks are the entity specific parts of Delete. Both run inside the
// delete transaction with its ctx; either may be nil.
type DeleteHooks[T Doc] struct {
	// Blocked refuses the delete (409 blocked_by_dependency, see
	// CheckDependencies) when something still references doc. It runs first,
	// so nothing has been changed when it refuses.
	Blocked func(ctx context.Context, doc T) error
	// Cascade deletes the documents that go with doc (use DeleteCascade so
	// each gets its own audit event) and may return extra audited fields for
	// doc's own event that are not part of its view (such as binding rows).
	Cascade func(ctx context.Context, doc T) (extra Extra, err error)
}

// Delete is the shared implementation of the admin deletes. In one
// transaction it loads the document (404 not_found), checks the version the
// caller read (412 version_conflict, details.version = current), refuses a
// managed document unless it is inactive (409 managed_externally), runs
// h.Blocked and h.Cascade, deletes the document with filter {_id, version} and
// writes the audit event: action "delete" (a WithAudit override still
// applies), changes = every leaf of the API view (see DiffDelete) and of the
// extra fields of h.Cascade, with to null.
//
// Concurrency: the delete is a write to the document, and every write that
// creates a reference to it calls LockReferenced on it, so a delete racing
// with a new reference conflicts; one of the two then sees the other's
// committed result (the new reference is refused as 404/field error, or the
// delete finds it and answers 409 blocked_by_dependency).
func Delete[T Doc](ctx context.Context, s *Store, k Kind, actor Actor, id bson.ObjectID, version int, h DeleteHooks[T]) error {
	return s.WithTransaction(ctx, func(ctx context.Context) error {
		doc, err := Load[T](ctx, s, k, id)
		if err != nil {
			return err
		}
		if cur := doc.Common().Version; cur != version {
			return apierr.VersionConflict(cur)
		}
		if err := guardManagedDelete(k, doc); err != nil {
			return err
		}
		if h.Blocked != nil {
			if err := h.Blocked(ctx, doc); err != nil {
				return err
			}
		}
		var extra Extra
		if h.Cascade != nil {
			if extra, err = h.Cascade(ctx, doc); err != nil {
				return err
			}
		}
		before, err := Snapshot(doc.AuditView())
		if err != nil {
			return err
		}
		for f, t := range extra {
			before[f] = t.Before
		}
		changes := DiffDelete(before)
		if err := deleteVersioned[T](ctx, s, k, id, version); err != nil {
			return err
		}
		return s.RecordAudit(ctx, actor, ActionDelete, k.ObjectType, id, changes)
	})
}

// deleteVersioned deletes the document if it still has the version the caller
// read, else it reports 412 version_conflict (or 404 when it is gone).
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
// locked by the caller's own delete, so no version check is made here. An
// active managed document among them fails the call with 409
// managed_externally, which must abort the transaction.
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
		if err := guardManagedDelete(k, doc); err != nil {
			return 0, err
		}
		id := doc.Common().ID
		before, err := Snapshot(doc.AuditView())
		if err != nil {
			return 0, err
		}
		changes := DiffDelete(before)
		if _, err := s.DB.Collection(k.Collection).DeleteOne(ctx, bson.D{{Key: "_id", Value: id}}); err != nil {
			return 0, err
		}
		if err := s.RecordAudit(ctx, actor, ActionDelete, k.ObjectType, id, changes); err != nil {
			return 0, err
		}
	}
	return len(docs), nil
}
