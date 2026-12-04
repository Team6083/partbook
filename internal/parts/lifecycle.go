package parts

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// SetStatus implements deactivate and activate (to is StatusInactive or
// StatusActive) with store.SetStatus (spec 4.4): the caller sends the version
// it read (409 version_conflict), repeating the current status is 409
// invalid_transition, and one audit event (action deactivate or activate)
// records changes.status. It returns the part's read model.
func (s *Service) SetStatus(ctx context.Context, actor store.Actor, id string, version int, to string) (*PartRead, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	p, err := store.SetStatus[*Part](ctx, s.st, partKind, actor, oid, version, to)
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, p)
}

// Delete deletes the part id read at version (admin, spec 4.4) with
// store.Delete. A template part that still has variants, active or inactive,
// is 409 in_use with details.variantCount. The part's manufacturer parts and
// supplier parts are deleted with it in the same transaction, each with its
// own delete audit event (sourcing.DeletePartChildren).
func (s *Service) Delete(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return apierr.NotFound("part not found")
	}
	return store.Delete(ctx, s.st, partKind, actor, oid, version, store.DeleteHooks[*Part]{
		InUse: func(ctx context.Context, p *Part) error {
			n, err := s.st.DB.Collection(store.Parts).CountDocuments(ctx, bson.D{{Key: "variantOfId", Value: p.ID}})
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			return apierr.InUse("the part still has variants").WithDetails("variantCount", n)
		},
		Cascade: func(ctx context.Context, p *Part) (map[string]store.Change, error) {
			return nil, sourcing.DeletePartChildren(ctx, s.st, actor, p.ID)
		},
	})
}
