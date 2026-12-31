package store

// The shared write layer. Every entity (category, template, later part,
// company, ...) is written through Insert and Update (and RecordAudit for
// operations that do something else, such as the later deletes), which give
// all of them the same behaviour:
//
//   - common fields: _id (ObjectID), version (1, +1 per change), createdAt /
//     updatedAt (UTC, millisecond precision), createdBy / updatedBy {id, name};
//   - optimistic concurrency: a write only applies to the version the caller
//     read (filter {_id, version}); otherwise 404 not_found or 409
//     version_conflict with details.version;
//   - one MongoDB transaction per write that contains the document change and
//     its audit event, so neither exists without the other;
//   - duplicate-key errors (11000) become 409 duplicate naming the fields.
//
// Using it from the batch import. Every operation takes a ctx and
// runs its reads and writes with it, and WithTransaction does not nest. So
// the import opens one outer transaction with Store.WithTransaction, derives
// ctx2 := store.WithImport(ctx, importID) inside it, and calls the same
// operations (catalog.CreateCategory, ...) with ctx2. They then run inside the
// outer transaction, see its uncommitted writes (a category created earlier
// in the batch can be the parent of the next one), write audit events with
// action "import" and the importId, and commit or roll back together.

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/auth"
)

const (
	ActionCreate     = "create"
	ActionUpdate     = "update"
	ActionDeactivate = "deactivate"
	ActionActivate   = "activate"
	ActionDelete     = "delete"
	ActionImport     = "import"
)

const (
	TypeCategory          = "category"
	TypeParameterTemplate = "parameter_template"
	TypePart              = "part"
	TypeCompany           = "company"
	TypeManufacturerPart  = "manufacturer_part"
	TypeSupplierPart      = "supplier_part"
)

// timeFormat is RFC 3339 in UTC with milliseconds.
const timeFormat = "2006-01-02T15:04:05.000Z"

// Now returns the current time in UTC truncated to the millisecond, which is
// the precision MongoDB stores; use it for every timestamp.
func Now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// FormatTime renders t as RFC 3339 UTC with milliseconds.
func FormatTime(t time.Time) string { return t.UTC().Format(timeFormat) }

// Actor is who made a change: the sub and display name of the token.
type Actor struct {
	ID   string `bson:"id" json:"id"`
	Name string `bson:"name" json:"name"`
}

// ActorFrom returns the actor for a principal.
func ActorFrom(p *auth.Principal) Actor { return Actor{ID: p.Sub, Name: p.Name} }

// Meta holds the common fields of every document. Embed it in an entity
// with `bson:",inline"`.
type Meta struct {
	ID        bson.ObjectID `bson:"_id"`
	Version   int           `bson:"version"`
	CreatedAt time.Time     `bson:"createdAt"`
	UpdatedAt time.Time     `bson:"updatedAt"`
	CreatedBy Actor         `bson:"createdBy"`
	UpdatedBy Actor         `bson:"updatedBy"`
	// ManagedBy is nil (and absent in the database) when partbook manages the
	// object.
	ManagedBy *ManagedBy `bson:"managedBy,omitempty"`
}

// ManagedBy names the external source that owns an object. Such an object is
// changed at its source, so the writes of this package refuse it.
type ManagedBy struct {
	Source string `bson:"source" json:"source"` // name of the source
	Key    string `bson:"key" json:"key"`       // immutable key of the record
	Path   string `bson:"path" json:"path"`     // file path within the source
}

// Common returns the receiver; it makes any struct embedding Meta satisfy Doc.
func (m *Meta) Common() *Meta { return m }

// Init sets the common fields of a new document: a new _id when zero,
// version 1, both timestamps now, both actors. Insert calls it; code that
// writes rows without audit events of their own (such as the binding rows)
// calls it directly.
func (m *Meta) Init(actor Actor) {
	now := Now()
	if m.ID.IsZero() {
		m.ID = bson.NewObjectID()
	}
	m.Version = 1
	m.CreatedAt, m.UpdatedAt = now, now
	m.CreatedBy, m.UpdatedBy = actor, actor
}

// Touch records a change: version +1, updatedAt now, updatedBy actor.
func (m *Meta) Touch(actor Actor) {
	m.Version++
	m.UpdatedAt = Now()
	m.UpdatedBy = actor
}

// MetaView is the JSON form of Meta; embed it first in an entity's API view.
type MetaView struct {
	ID        string `json:"id"`
	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	CreatedBy Actor  `json:"createdBy"`
	UpdatedBy Actor  `json:"updatedBy"`
	// ManagedBy is null when partbook manages the object. It is audited like
	// an ordinary field, not treated as bookkeeping.
	ManagedBy *ManagedBy `json:"managedBy"`
}

// View returns the JSON form of m.
func (m *Meta) View() MetaView {
	return MetaView{
		ID: m.ID.Hex(), Version: m.Version,
		CreatedAt: FormatTime(m.CreatedAt), UpdatedAt: FormatTime(m.UpdatedAt),
		CreatedBy: m.CreatedBy, UpdatedBy: m.UpdatedBy,
		ManagedBy: m.ManagedBy,
	}
}

// Doc is an entity the write layer can store: a pointer to a struct that
// embeds Meta and can render its API representation.
type Doc interface {
	Common() *Meta
	// AuditView returns the API representation (a JSON-marshalable value);
	// audit changes are the diff of this before and after a write.
	AuditView() any
}

// Kind describes one entity for the write layer.
type Kind struct {
	Collection string // MongoDB collection
	ObjectType string // audit objectType
	Label      string // for messages, e.g. "category"
	// DuplicateFields names the fields of the unique index(es) that can
	// reject a write; they are listed in the 409 duplicate details.
	DuplicateFields []string
}

// AuditOptions override how audit events are written. See WithAudit.
type AuditOptions struct {
	// Action replaces the natural action (create, update, ...) when not empty.
	Action string
	// ImportID is stored as importId when not empty.
	ImportID string
}

type auditKey struct{}

// WithAudit returns a ctx whose audit events use o.
func WithAudit(ctx context.Context, o AuditOptions) context.Context {
	return context.WithValue(ctx, auditKey{}, o)
}

// WithImport returns a ctx whose audit events get action "import" and the
// given importId.
func WithImport(ctx context.Context, importID string) context.Context {
	return WithAudit(ctx, AuditOptions{Action: ActionImport, ImportID: importID})
}

// AuditEvent is a document of the auditEvents collection.
type AuditEvent struct {
	ID         bson.ObjectID `bson:"_id"`
	Actor      Actor         `bson:"actor"`
	Action     string        `bson:"action"`
	ObjectType string        `bson:"objectType"`
	ObjectID   string        `bson:"objectId"`
	At         time.Time     `bson:"at"`
	Changes    Changes       `bson:"changes"`
	ImportID   *string       `bson:"importId"`
}

// RecordAudit inserts an audit event using ctx (so inside the current
// transaction). action is the natural action; a WithAudit/WithImport override
// in ctx replaces it. changes may be empty.
func (s *Store) RecordAudit(ctx context.Context, actor Actor, action, objectType string, objectID bson.ObjectID, changes []Change) error {
	_, err := s.DB.Collection(AuditEvents).InsertOne(ctx, newAuditEvent(ctx, actor, action, objectType, objectID, changes))
	return err
}

// newAuditEvent builds the event of RecordAudit.
func newAuditEvent(ctx context.Context, actor Actor, action, objectType string, objectID bson.ObjectID, changes []Change) AuditEvent {
	ev := AuditEvent{
		ID: bson.NewObjectID(), Actor: actor, Action: action, ObjectType: objectType,
		ObjectID: objectID.Hex(), At: Now(), Changes: changes,
	}
	if ev.Changes == nil {
		ev.Changes = Changes{}
	}
	if o, ok := ctx.Value(auditKey{}).(AuditOptions); ok {
		if o.Action != "" {
			ev.Action = o.Action
		}
		if o.ImportID != "" {
			id := o.ImportID
			ev.ImportID = &id
		}
	}
	return ev
}

// MapDuplicate turns a duplicate-key error into DuplicateError(k); other
// errors pass through.
func MapDuplicate(err error, k Kind) error {
	if err == nil || !mongo.IsDuplicateKeyError(err) {
		return err
	}
	return DuplicateError(k)
}

// DuplicateError is 409 duplicate with details.fields naming
// k.DuplicateFields.
func DuplicateError(k Kind) *apierr.Error {
	fields := make([]apierr.FieldError, len(k.DuplicateFields))
	for i, f := range k.DuplicateFields {
		fields[i] = apierr.FieldError{Field: f, Code: "duplicate", Message: "conflicts with an existing " + k.Label}
	}
	e := apierr.Duplicate("a " + k.Label + " with the same unique values already exists")
	if len(fields) > 0 {
		e = e.WithDetails("fields", fields)
	}
	return e
}

// guardManaged refuses (409 managed_externally) a write to a document that an
// external source manages.
func guardManaged(k Kind, doc Doc) error {
	if by := doc.Common().ManagedBy; by != nil {
		return apierr.ManagedExternally(k.Label, by)
	}
	return nil
}

// guardManagedDelete is guardManaged for deletes. An inactive managed document
// may be deleted: its source has already dropped it. Documents without a
// status can never be.
func guardManagedDelete(k Kind, doc Doc) error {
	if s, ok := doc.(StatusDoc); ok && s.CurrentStatus() == StatusInactive {
		return nil
	}
	return guardManaged(k, doc)
}

// Insert stores a new document and its create audit event in one
// transaction (or in the caller's, see the package notes). It fills the
// common fields of doc: a new _id when zero, version 1, timestamps and actor.
func (s *Store) Insert(ctx context.Context, k Kind, actor Actor, doc Doc) error {
	return s.WithTransaction(ctx, func(ctx context.Context) error {
		m := doc.Common()
		m.Init(actor)
		if _, err := s.DB.Collection(k.Collection).InsertOne(ctx, doc); err != nil {
			return MapDuplicate(err, k)
		}
		changes, err := Diff(nil, doc.AuditView())
		if err != nil {
			return err
		}
		return s.RecordAudit(ctx, actor, ActionCreate, k.ObjectType, m.ID, changes)
	})
}

// Load reads the document with the given id into a new T and returns 404
// not_found when there is none. Use it inside operations so lookups run with
// the operation's ctx.
func Load[T any](ctx context.Context, s *Store, k Kind, id bson.ObjectID) (T, error) {
	var doc T
	err := s.DB.Collection(k.Collection).FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		var zero T
		return zero, apierr.NotFound(k.Label + " not found")
	}
	return doc, err
}

// Update applies a change to the document id, which the caller read at
// `version` (from the If-Match header, see
// httpx.IfMatch).
//
// In one transaction it loads the document (404 not_found), checks the
// version (412 version_conflict, details.version = current), refuses a
// managed document (409 managed_externally), calls mutate to
// change it in place, and, when the API representation changed, bumps
// version, sets updatedAt/updatedBy, replaces the document with filter
// {_id, version} and writes the audit event. mutate runs with the
// transaction's ctx and may do related writes (subtree rewrites, binding rows)
// that then commit or roll back with the document; it can return extra audited
// fields that are not part of the document's view (such as the bindings).
//
// When nothing changed (neither the view nor an extra field) nothing is written:
// no version bump, no audit event, and the current document is returned.
func Update[T Doc](ctx context.Context, s *Store, k Kind, actor Actor, id bson.ObjectID, version int,
	mutate func(ctx context.Context, doc T) (extra Extra, err error)) (T, error) {
	var result T
	err := s.WithTransaction(ctx, func(ctx context.Context) error {
		doc, err := Load[T](ctx, s, k, id)
		if err != nil {
			return err
		}
		m := doc.Common()
		if m.Version != version {
			return apierr.VersionConflict(m.Version)
		}
		if err := guardManaged(k, doc); err != nil {
			return err
		}
		before, err := Snapshot(doc.AuditView())
		if err != nil {
			return err
		}
		extra, err := mutate(ctx, doc)
		if err != nil {
			return err
		}
		after, err := Snapshot(doc.AuditView())
		if err != nil {
			return err
		}
		for f, t := range extra {
			before[f], after[f] = t.Before, t.After
		}
		changes := DiffSnapshots(before, after)
		if len(changes) == 0 {
			result = doc
			return nil
		}
		m.Touch(actor)
		if err := replaceVersioned(ctx, s, k, doc, version); err != nil {
			return err
		}
		if err := s.RecordAudit(ctx, actor, ActionUpdate, k.ObjectType, id, changes); err != nil {
			return err
		}
		result = doc
		return nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

// replaceVersioned replaces doc (already touched: its version is the new one)
// if the stored document still has the version the caller read, else it
// reports 412 version_conflict (or 404 when the document is gone). Duplicate
// keys become 409 duplicate.
func replaceVersioned[T Doc](ctx context.Context, s *Store, k Kind, doc T, readVersion int) error {
	id := doc.Common().ID
	res, err := s.DB.Collection(k.Collection).ReplaceOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "version", Value: readVersion}}, doc)
	if err != nil {
		return MapDuplicate(err, k)
	}
	if res.MatchedCount == 0 {
		// Changed since we read it (or deleted): report which.
		cur, lerr := Load[T](ctx, s, k, id)
		if lerr != nil {
			return lerr
		}
		return apierr.VersionConflict(cur.Common().Version)
	}
	return nil
}

// Statuses of the entities that can be deactivated.
const (
	StatusActive   = "active"
	StatusInactive = "inactive"
)

// StatusDoc is a Doc with an active/inactive status, which SetStatus changes.
type StatusDoc interface {
	Doc
	CurrentStatus() string
	AssignStatus(status string)
}

// SetStatus is the shared implementation of the deactivate and activate
// endpoints. In one transaction it loads the document (404),
// checks the version the caller read (412 version_conflict), refuses a
// managed document (409 managed_externally) and a
// change to the status the document already has (409 invalid_transition),
// sets the status, bumps version and updatedAt/updatedBy, replaces the
// document with filter {_id, version} and writes the audit event with action
// "deactivate" or "activate" (the batch import's WithImport override still
// applies) and the change of "status".
//
// Activating can make a partial unique index see the document again (for
// example (companyId, mpn) among active manufacturer parts); a collision is
// reported by the replace as 409 duplicate, naming k.DuplicateFields.
// to is StatusActive or StatusInactive.
func SetStatus[T StatusDoc](ctx context.Context, s *Store, k Kind, actor Actor, id bson.ObjectID, version int, to string) (T, error) {
	var result T
	err := s.WithTransaction(ctx, func(ctx context.Context) error {
		doc, err := Load[T](ctx, s, k, id)
		if err != nil {
			return err
		}
		m := doc.Common()
		if m.Version != version {
			return apierr.VersionConflict(m.Version)
		}
		if err := guardManaged(k, doc); err != nil {
			return err
		}
		from := doc.CurrentStatus()
		if from == to {
			return apierr.InvalidTransition("the " + k.Label + " is already " + to)
		}
		doc.AssignStatus(to)
		m.Touch(actor)
		if err := replaceVersioned(ctx, s, k, doc, version); err != nil {
			return err
		}
		action := ActionDeactivate
		if to == StatusActive {
			action = ActionActivate
		}
		changes := []Change{{Field: "status", From: from, To: to}}
		if err := s.RecordAudit(ctx, actor, action, k.ObjectType, id, changes); err != nil {
			return err
		}
		result = doc
		return nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

// refLockField is a counter that LockReferenced increments. It is not part
// of any entity struct (decoding ignores it; Update's replace drops it).
const refLockField = "refLock"

type noRefLocksKey struct{}

// WithoutRefLocks returns a ctx in which LockReferenced writes nothing. Only
// for a transaction that is certain to be aborted (a preview): a commit made
// without the locks could leave dangling references.
func WithoutRefLocks(ctx context.Context) context.Context {
	return context.WithValue(ctx, noRefLocksKey{}, true)
}

// LockAll writes to the documents of collection that exist among ids, as
// LockReferenced does to one, so that the current transaction conflicts with
// any other that writes them.
func (s *Store) LockAll(ctx context.Context, collection string, ids []bson.ObjectID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.DB.Collection(collection).UpdateMany(ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: refLockField, Value: 1}}}})
	return err
}

// LockReferenced makes the current transaction write to the document that a
// new reference points at (a parent category, a part's category, a variant's
// template part, ...). MongoDB detects write conflicts only between writes,
// so without this two transactions can each pass their checks on a snapshot
// and together break an invariant: a delete of the target racing with a new
// reference to it, or two category moves creating a cycle. With it, one of
// them fails with a write conflict, the driver retries it, and the retry
// sees the other's committed result. Returns 404 not_found when the document
// does not exist. Must run inside a transaction. With WithoutRefLocks in ctx
// it only checks that the document exists.
func (s *Store) LockReferenced(ctx context.Context, k Kind, id bson.ObjectID) error {
	if ctx.Value(noRefLocksKey{}) != nil {
		err := s.DB.Collection(k.Collection).FindOne(ctx, bson.D{{Key: "_id", Value: id}},
			options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return apierr.NotFound(k.Label + " not found")
		}
		return err
	}
	res, err := s.DB.Collection(k.Collection).UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: refLockField, Value: 1}}}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return apierr.NotFound(k.Label + " not found")
	}
	return nil
}
