// Package sourcing implements the operations on companies, manufacturer parts
// and supplier parts: input validation (via internal/domain and
// internal/units), reference checks and writes (via internal/store's audited
// write layer), and the list queries. The HTTP handlers in internal/api only
// decode requests, call a Service method and encode the result or the error.
//
// Like internal/catalog and internal/parts, every Service method takes the
// ctx it should run with and never starts a transaction of its own when ctx
// already carries one, so the batch import can run the same methods
// inside its outer transaction with a store.WithImport context.
//
// References. Every write that creates or changes a reference (partId,
// companyId, manufacturerPartId) calls store.LockReferenced on the target
// inside the transaction, so it conflicts with a concurrent write to that
// target: a company losing a role, a delete, or a part changing
// its unit. A supplier part that sets packUnit also locks its part, because
// the compatibility check reads the part's unit.
package sourcing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
)

// Service is the entry point of the sourcing operations.
type Service struct{ st *store.Store }

// New returns a Service on st.
func New(st *store.Store) *Service { return &Service{st: st} }

var (
	companyKind = store.Kind{
		Collection: store.Companies, ObjectType: store.TypeCompany, Label: "company",
		DuplicateFields: []string{"name", "aliases"},
	}
	manufacturerPartKind = store.Kind{
		Collection: store.ManufacturerParts, ObjectType: store.TypeManufacturerPart, Label: "manufacturer part",
		DuplicateFields: []string{"companyId", "mpn"},
	}
	supplierPartKind = store.Kind{
		Collection: store.SupplierParts, ObjectType: store.TypeSupplierPart, Label: "supplier part",
		DuplicateFields: []string{"companyId", "sku"},
	}
	// partKind is only used to look up and lock the part a manufacturer or supplier part references.
	partKind = store.Kind{Collection: store.Parts, ObjectType: store.TypePart, Label: "part"}
)

// MaxListLimit is the largest page size of the cursor-paginated lists.
const MaxListLimit = pagination.MaxLimit

// Status filter values of the list endpoints (statuses are store.StatusActive
// and store.StatusInactive).
const statusAll = "all"

// partRef is the part of a parts document that sourcing reads.
type partRef struct {
	ID   bson.ObjectID `bson:"_id"`
	Unit *string       `bson:"unit"`
}

// ParseID converts the hex form of an id; ok is false when s is not one.
func ParseID(s string) (bson.ObjectID, bool) {
	id, err := bson.ObjectIDFromHex(s)
	return id, err == nil
}

func isNotFound(err error) bool {
	var e *apierr.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// loadRef loads the document a new reference points at and locks it for the
// transaction. found is false when it does not exist.
func loadRef[T any](ctx context.Context, s *Service, k store.Kind, id bson.ObjectID) (doc T, found bool, err error) {
	doc, err = store.Load[T](ctx, s.st, k, id)
	if err == nil {
		err = s.st.LockReferenced(ctx, k, id)
	}
	if isNotFound(err) {
		var zero T
		return zero, false, nil
	}
	if err != nil {
		var zero T
		return zero, false, err
	}
	return doc, true, nil
}

// updatePartNumber is store.Update of a manufacturer or supplier part that also
// brings the search text of its part up to date.
func updatePartNumber[T store.Doc](ctx context.Context, s *Service, k store.Kind, actor store.Actor, id bson.ObjectID, version int,
	partOf func(T) bson.ObjectID, mutate func(ctx context.Context, doc T) (store.Extra, error)) (T, error) {
	var updated T
	err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
		var err error
		updated, err = store.Update(ctx, s.st, k, actor, id, version, mutate)
		if err != nil || updated.Common().Version == version { // failed, or nothing changed
			return err
		}
		// The text can stay as it is, and then only this write of the part
		// conflicts with another transaction computing it from the old number.
		if err := s.st.LockReferenced(ctx, partKind, partOf(updated)); err != nil {
			return err
		}
		return search.Refresh(ctx, s.st, partOf(updated))
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return updated, nil
}

// deletePartNumber is store.Delete of a manufacturer or supplier part that also
// brings the search text of its part up to date. blocked may be nil.
func deletePartNumber[T store.Doc](ctx context.Context, s *Service, k store.Kind, actor store.Actor, id bson.ObjectID, version int,
	partOf func(T) bson.ObjectID, blocked func(ctx context.Context, doc T) error) error {
	return s.st.WithTransaction(ctx, func(ctx context.Context) error {
		var part bson.ObjectID
		err := store.Delete(ctx, s.st, k, actor, id, version, store.DeleteHooks[T]{
			Blocked: func(ctx context.Context, doc T) error {
				part = partOf(doc)
				if blocked == nil {
					return nil
				}
				return blocked(ctx, doc)
			},
		})
		if err != nil {
			return err
		}
		return search.Refresh(ctx, s.st, part)
	})
}

// loadPart loads and locks the part a manufacturer or supplier part belongs
// to; a missing part is 404 not_found.
func (s *Service) loadPart(ctx context.Context, id bson.ObjectID) (*partRef, error) {
	p, err := store.Load[*partRef](ctx, s.st, partKind, id)
	if err != nil {
		return nil, err
	}
	if err := s.st.LockReferenced(ctx, partKind, id); err != nil {
		return nil, err
	}
	return p, nil
}

// parsePartID parses the {id} of /parts/{id}/...; one that cannot exist is 404.
func parsePartID(raw string) (bson.ObjectID, error) {
	id, ok := ParseID(raw)
	if !ok {
		return id, apierr.NotFound("part not found")
	}
	return id, nil
}

// requiredID parses a required id input into field errors.
func requiredID(f *domain.FieldErrors, field, raw, what string) (bson.ObjectID, bool) {
	if raw == "" {
		f.Add(field, domain.FieldRequired, "the "+what+" is required")
		return bson.ObjectID{}, false
	}
	return optionalID(f, field, raw, what)
}

// optionalID parses an id input into field errors.
func optionalID(f *domain.FieldErrors, field, raw, what string) (bson.ObjectID, bool) {
	id, ok := ParseID(raw)
	if !ok {
		f.Add(field, domain.FieldInvalid, "not a valid "+what+" id")
	}
	return id, ok
}

// CheckCompanyRole requires c (nil when there is none) to have role,
// "manufacturer" or "supplier" (field error companyId).
func CheckCompanyRole(c *Company, role string) error {
	var f domain.FieldErrors
	switch {
	case c == nil:
		f.Add("companyId", domain.FieldNotFound, "no such company")
	case role == roleManufacturer && !c.IsManufacturer, role == roleSupplier && !c.IsSupplier:
		f.Add("companyId", domain.FieldInvalid, "the company is not a "+role)
	}
	return f.Err()
}

const (
	roleManufacturer = "manufacturer"
	roleSupplier     = "supplier"
)

// companyFor loads and locks the company a part references and checks its
// role (CheckCompanyRole).
func (s *Service) companyFor(ctx context.Context, id bson.ObjectID, role string) error {
	c, _, err := loadRef[*Company](ctx, s, companyKind, id)
	if err != nil {
		return err
	}
	return CheckCompanyRole(c, role)
}

// ciCollation makes equality filters and sorts case-insensitive, like the
// unique indexes.
func ciCollation() *options.Collation { return &options.Collation{Locale: "en", Strength: 2} }

// --- list query parsing -----------------------------------------------------

func parseStatus(f *domain.FieldErrors, v url.Values) string {
	if !v.Has("status") {
		return store.StatusActive
	}
	switch s := v.Get("status"); s {
	case store.StatusActive, store.StatusInactive, statusAll:
		return s
	}
	f.Add("status", domain.FieldInvalid, "must be one of active, inactive, all")
	return store.StatusActive
}

func parseIDParam(f *domain.FieldErrors, v url.Values, key string) *bson.ObjectID {
	if !v.Has(key) {
		return nil
	}
	id, ok := ParseID(v.Get(key))
	if !ok {
		f.Add(key, domain.FieldInvalid, "not a valid id")
		return nil
	}
	return &id
}

func parseBoolParam(f *domain.FieldErrors, v url.Values, key string) *bool {
	if !v.Has(key) {
		return nil
	}
	switch v.Get(key) {
	case "true":
		t := true
		return &t
	case "false":
		t := false
		return &t
	}
	f.Add(key, domain.FieldInvalid, "must be true or false")
	return nil
}

// statusFilter adds the status condition of a list filter.
func statusFilter(f bson.D, status string) bson.D {
	if status == statusAll {
		return f
	}
	return append(f, bson.E{Key: "status", Value: status})
}

// --- keyset pagination ------------------------------------------------------

// pageKey is the sort key of one list item: a case-folded string (Missing
// sorts after every value) and the id as the tie breaker.
type pageKey struct {
	Missing bool   `json:"m,omitempty"`
	Key     string `json:"k"`
	ID      string `json:"id"`
}

func (a pageKey) compare(b pageKey) int {
	if a.Missing != b.Missing {
		if a.Missing {
			return 1
		}
		return -1
	}
	if c := strings.Compare(a.Key, b.Key); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

// paginate sorts items by key and returns the page after cursor (empty for
// the first page) with at most limit items, and the cursor of the next page
// (nil at the end). Like the part list it is keyset based: the cursor holds
// the key and id of the last item, so it stays valid when other items are
// added or removed. The data sets are small, so the
// filtered documents are sorted in memory.
func paginate[T any](items []T, key func(T) pageKey, limit int, cursor string) ([]T, *string, error) {
	var after *pageKey
	if cursor != "" {
		var k pageKey
		if err := pagination.DecodeCursor(cursor, &k); err != nil {
			return nil, nil, err
		}
		if k.ID == "" {
			return nil, nil, apierr.InvalidRequest("invalid cursor", apierr.FieldError{Field: "cursor", Code: "invalid", Message: "malformed cursor"})
		}
		after = &k
	}
	type keyed struct {
		item T
		k    pageKey
	}
	ks := make([]keyed, len(items))
	for i, it := range items {
		ks[i] = keyed{it, key(it)}
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].k.compare(ks[j].k) < 0 })
	start := 0
	if after != nil {
		start = sort.Search(len(ks), func(i int) bool { return ks[i].k.compare(*after) > 0 })
	}
	end := min(start+limit, len(ks))
	page := make([]T, 0, end-start)
	for _, it := range ks[start:end] {
		page = append(page, it.item)
	}
	if end >= len(ks) || end == start {
		return page, nil, nil
	}
	next, err := pagination.EncodeCursor(ks[end-1].k)
	if err != nil {
		return nil, nil, err
	}
	return page, &next, nil
}
