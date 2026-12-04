// Package audit implements reading the audit log (GET /audit-events). Events
// are written by internal/store together with the change they describe; this
// package only lists them.
package audit

import (
	"context"
	"net/url"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/store"
)

// MaxListLimit is the largest page size of GET /audit-events.
const MaxListLimit = pagination.MaxLimit

// ObjectTypes are the valid objectType filter values (spec section 3).
var ObjectTypes = []string{
	store.TypeCategory, store.TypeParameterTemplate, store.TypePart,
	store.TypeCompany, store.TypeManufacturerPart, store.TypeSupplierPart,
}

// Service is the entry point of the audit log reads.
type Service struct{ st *store.Store }

// New returns a Service on st.
func New(st *store.Store) *Service { return &Service{st: st} }

// EventView is the API representation of an audit event. Changes holds the
// changed fields as {before, after}; values are free-form JSON.
type EventView struct {
	ID         string                  `json:"id"`
	Actor      store.Actor             `json:"actor"`
	Action     string                  `json:"action"`
	ObjectType string                  `json:"objectType"`
	ObjectID   string                  `json:"objectId"`
	At         string                  `json:"at"`
	Changes    map[string]store.Change `json:"changes"`
	ImportID   *string                 `json:"importId"`
}

// Page is one page of audit events, newest first.
type Page struct {
	Items      []EventView `json:"items"`
	NextCursor *string     `json:"nextCursor"`
}

// cursor is the keyset position: the (at, _id) of the last event of a page.
type cursor struct {
	At int64  `json:"at"` // Unix milliseconds
	ID string `json:"id"`
}

// List implements GET /audit-events. Filters: objectType (one of
// ObjectTypes), objectId (only together with objectType), actor (the token
// sub of actor.id) and importId; a filter that is present but empty or
// invalid is 400. Events are ordered by at descending, then _id descending,
// in cursor pages (limit default 50, maximum 200).
//
// The log only grows, so paging is done by MongoDB: the sort and a keyset
// condition on (at, _id) are part of the query and the indexes of the
// auditEvents collection end in _id, so no page needs an in-memory sort.
func (s *Service) List(ctx context.Context, v url.Values) (*Page, error) {
	var f domain.FieldErrors
	filter := bson.D{}
	str := func(key string) (string, bool) {
		if !v.Has(key) {
			return "", false
		}
		if v.Get(key) == "" {
			f.Add(key, domain.FieldInvalid, "must not be empty")
			return "", false
		}
		return v.Get(key), true
	}
	objectType, hasType := str("objectType")
	if hasType {
		valid := false
		for _, t := range ObjectTypes {
			valid = valid || t == objectType
		}
		if !valid {
			f.Add("objectType", domain.FieldInvalid, "must be one of category, parameter_template, part, company, manufacturer_part, supplier_part")
		}
		filter = append(filter, bson.E{Key: "objectType", Value: objectType})
	}
	if objectID, ok := str("objectId"); ok {
		if !hasType {
			f.Add("objectId", domain.FieldInvalid, "objectId needs objectType")
		}
		filter = append(filter, bson.E{Key: "objectId", Value: objectID})
	}
	if actor, ok := str("actor"); ok {
		filter = append(filter, bson.E{Key: "actor.id", Value: actor})
	}
	if importID, ok := str("importId"); ok {
		filter = append(filter, bson.E{Key: "importId", Value: importID})
	}
	limit, limitErr := pagination.ParseLimit(v, MaxListLimit)
	var cur cursor
	cursorErr := pagination.DecodeCursor(v.Get("cursor"), &cur)
	if cursorErr == nil && v.Get("cursor") != "" {
		if _, err := bson.ObjectIDFromHex(cur.ID); err != nil {
			cursorErr = apierr.InvalidRequest("invalid cursor", apierr.FieldError{Field: "cursor", Code: "invalid", Message: "malformed cursor"})
		}
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	if limitErr != nil {
		return nil, limitErr
	}
	if cursorErr != nil {
		return nil, cursorErr
	}
	if v.Get("cursor") != "" {
		id, _ := bson.ObjectIDFromHex(cur.ID)
		at := time.UnixMilli(cur.At).UTC()
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "at", Value: bson.D{{Key: "$lt", Value: at}}}},
			bson.D{{Key: "at", Value: at}, {Key: "_id", Value: bson.D{{Key: "$lt", Value: id}}}},
		}})
	}

	found, err := s.st.DB.Collection(store.AuditEvents).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(limit)+1))
	if err != nil {
		return nil, err
	}
	var evs []store.AuditEvent
	if err := found.All(ctx, &evs); err != nil {
		return nil, err
	}
	page := &Page{Items: make([]EventView, 0, min(len(evs), limit))}
	if len(evs) > limit {
		evs = evs[:limit]
		last := evs[limit-1]
		next, err := pagination.EncodeCursor(cursor{At: last.At.UnixMilli(), ID: last.ID.Hex()})
		if err != nil {
			return nil, err
		}
		page.NextCursor = &next
	}
	for _, ev := range evs {
		page.Items = append(page.Items, view(ev))
	}
	return page, nil
}

func view(ev store.AuditEvent) EventView {
	changes := make(map[string]store.Change, len(ev.Changes))
	for k, c := range ev.Changes {
		changes[k] = store.Change{Before: jsonValue(c.Before), After: jsonValue(c.After)}
	}
	return EventView{
		ID: ev.ID.Hex(), Actor: ev.Actor, Action: ev.Action, ObjectType: ev.ObjectType, ObjectID: ev.ObjectID,
		At: store.FormatTime(ev.At), Changes: changes, ImportID: ev.ImportID,
	}
}

// jsonValue turns a value decoded from BSON into one that marshals as the
// JSON it was stored from: documents (bson.D) become maps, arrays (bson.A)
// slices.
func jsonValue(v any) any {
	switch x := v.(type) {
	case bson.D:
		m := make(map[string]any, len(x))
		for _, e := range x {
			m[e.Key] = jsonValue(e.Value)
		}
		return m
	case bson.A:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonValue(e)
		}
		return out
	}
	return v
}
