package sourcing

import (
	"context"
	"net/url"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/store"
)

// ManufacturerPart is a document of the manufacturerParts collection.
type ManufacturerPart struct {
	store.Meta  `bson:",inline"`
	PartID      bson.ObjectID `bson:"partId"` // immutable
	CompanyID   bson.ObjectID `bson:"companyId"`
	MPN         string        `bson:"mpn"`
	URL         *string       `bson:"url"` // http or https URL; nil when not given
	Description string        `bson:"description"`
	Status      string        `bson:"status"` // changed only by SetManufacturerPartStatus
}

// ManufacturerPartView is the API representation of a manufacturer part.
type ManufacturerPartView struct {
	store.MetaView
	PartID      string  `json:"partId"`
	CompanyID   string  `json:"companyId"`
	MPN         string  `json:"mpn"`
	URL         *string `json:"url"`
	Description string  `json:"description"`
	Status      string  `json:"status"`
}

// View returns the API representation.
func (m *ManufacturerPart) View() ManufacturerPartView {
	return ManufacturerPartView{
		MetaView: m.Meta.View(), PartID: m.PartID.Hex(), CompanyID: m.CompanyID.Hex(), MPN: m.MPN,
		URL: m.URL, Description: m.Description, Status: m.Status,
	}
}

// AuditView implements store.Doc.
func (m *ManufacturerPart) AuditView() any { return m.View() }

// CurrentStatus and AssignStatus implement store.StatusDoc.
func (m *ManufacturerPart) CurrentStatus() string { return m.Status }
func (m *ManufacturerPart) AssignStatus(s string) { m.Status = s }

// ManufacturerPartCreate is the input of CreateManufacturerPart (POST
// /parts/{id}/manufacturer-parts). The part comes from the path, the status of
// a new manufacturer part is always active.
type ManufacturerPartCreate struct {
	CompanyID   string  `json:"companyId"`
	MPN         string  `json:"mpn"`
	URL         *string `json:"url"`
	Description string  `json:"description"`
}

// ManufacturerPartPatch is the input of UpdateManufacturerPart. partId and
// status cannot be sent (the strict decoder rejects them). null clears url and
// description and is a 400 for companyId and mpn.
type ManufacturerPartPatch struct {
	Version     *int                      `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	CompanyID   optional.Optional[string] `json:"companyId"`
	MPN         optional.Optional[string] `json:"mpn"`
	URL         optional.Optional[string] `json:"url"`
	Description optional.Optional[string] `json:"description"`
}

// ManufacturerPartPage is one page of GET /manufacturer-parts.
type ManufacturerPartPage struct {
	Items      []ManufacturerPartItem `json:"items"`
	NextCursor *string                `json:"nextCursor"`
}

// ManufacturerPartItem is an item of GET /manufacturer-parts.
type ManufacturerPartItem struct {
	ManufacturerPartView
	Part *PartSummary `json:"part,omitempty"` // only with include=part
}

// BuildManufacturerPart validates in and returns the manufacturer part of the
// part pid that it describes. It reads and writes nothing. It is returned even
// with an error, so that a caller can go on checking it.
func BuildManufacturerPart(pid bson.ObjectID, in ManufacturerPartCreate) (*ManufacturerPart, error) {
	var f domain.FieldErrors
	cid, _ := requiredID(&f, "companyId", in.CompanyID, "company")
	domain.Name(&f, "mpn", in.MPN, domain.MaxNameLen)
	if in.URL != nil {
		domain.URL(&f, "url", *in.URL, true)
	}
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	m := &ManufacturerPart{
		PartID: pid, CompanyID: cid, MPN: in.MPN, URL: in.URL, Description: in.Description, Status: store.StatusActive,
	}
	return m, f.Err()
}

// CreateManufacturerPart creates a manufacturer part of the part partID.
// The part must exist (404); the company must exist and be a manufacturer
// (400 field error companyId). Part and company are locked
// (store.LockReferenced). An active manufacturer part of the same company
// with the same mpn (case-insensitive) is 409 duplicate.
func (s *Service) CreateManufacturerPart(ctx context.Context, actor store.Actor, partID string, in ManufacturerPartCreate) (*ManufacturerPart, error) {
	pid, err := parsePartID(partID)
	if err != nil {
		return nil, err
	}
	m, err := BuildManufacturerPart(pid, in)
	if err != nil {
		return nil, err
	}
	cid := m.CompanyID
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		if _, err := s.loadPart(ctx, pid); err != nil {
			return err
		}
		if err := s.companyFor(ctx, cid, roleManufacturer); err != nil {
			return err
		}
		return s.st.Insert(ctx, manufacturerPartKind, actor, m)
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// GetManufacturerPart returns one manufacturer part; an id that is not valid
// hex is a 404.
func (s *Service) GetManufacturerPart(ctx context.Context, id string) (*ManufacturerPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("manufacturer part not found")
	}
	return store.Load[*ManufacturerPart](ctx, s.st, manufacturerPartKind, oid)
}

// UpdateManufacturerPart applies a patch to the manufacturer part id read at
// version. A changed companyId must name an existing manufacturer (400 field
// error) and is locked; uniqueness (companyId, mpn) among active manufacturer
// parts is enforced by the index (409 duplicate).
func (s *Service) UpdateManufacturerPart(ctx context.Context, actor store.Actor, id string, version int, in ManufacturerPartPatch) (*ManufacturerPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("manufacturer part not found")
	}
	var f domain.FieldErrors
	var newCompany *bson.ObjectID
	if in.CompanyID.Set && in.CompanyID.Null {
		f.Add("companyId", domain.FieldRequired, "must not be null")
	}
	if in.CompanyID.HasValue() {
		if cid, ok := optionalID(&f, "companyId", in.CompanyID.Value, "company"); ok {
			newCompany = &cid
		}
	}
	if in.MPN.Set && in.MPN.Null {
		f.Add("mpn", domain.FieldRequired, "must not be null")
	}
	if in.MPN.HasValue() {
		domain.Name(&f, "mpn", in.MPN.Value, domain.MaxNameLen)
	}
	if in.URL.HasValue() {
		domain.URL(&f, "url", in.URL.Value, true)
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	return store.Update(ctx, s.st, manufacturerPartKind, actor, oid, version,
		func(ctx context.Context, m *ManufacturerPart) (store.Extra, error) {
			if in.MPN.HasValue() {
				m.MPN = in.MPN.Value
			}
			if in.URL.Set {
				m.URL = nullable(in.URL)
			}
			if in.Description.Set {
				m.Description = in.Description.Value // "" when null
			}
			if newCompany != nil && *newCompany != m.CompanyID {
				m.CompanyID = *newCompany
				return nil, s.companyFor(ctx, m.CompanyID, roleManufacturer)
			}
			return nil, nil
		})
}

// SetManufacturerPartStatus implements deactivate and activate (to is
// store.StatusInactive or store.StatusActive) with store.SetStatus.
// Activating while another active manufacturer part of the same company has
// the same mpn (case-insensitive) is 409 duplicate.
func (s *Service) SetManufacturerPartStatus(ctx context.Context, actor store.Actor, id string, version int, to string) (*ManufacturerPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("manufacturer part not found")
	}
	return store.SetStatus[*ManufacturerPart](ctx, s.st, manufacturerPartKind, actor, oid, version, to)
}

// ListPartManufacturerParts implements GET /parts/{id}/manufacturer-parts:
// the part's manufacturer parts (status filter default active), sorted by mpn
// (case-insensitive) then id, without pagination. The part must exist (404).
func (s *Service) ListPartManufacturerParts(ctx context.Context, partID string, v url.Values) ([]*ManufacturerPart, error) {
	pid, err := parsePartID(partID)
	if err != nil {
		return nil, err
	}
	if _, err := store.Load[*partRef](ctx, s.st, partKind, pid); err != nil {
		return nil, err
	}
	var f domain.FieldErrors
	status := parseStatus(&f, v)
	if err := f.Err(); err != nil {
		return nil, err
	}
	cur, err := s.st.DB.Collection(store.ManufacturerParts).Find(ctx,
		statusFilter(bson.D{{Key: "partId", Value: pid}}, status),
		options.Find().SetSort(mpnOrder()).SetCollation(ciCollation()))
	if err != nil {
		return nil, err
	}
	out := []*ManufacturerPart{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// mpnOrder, with ciCollation, is the order of the manufacturer parts of a part.
func mpnOrder() bson.D { return bson.D{{Key: "mpn", Value: 1}, {Key: "_id", Value: 1}} }

// ListManufacturerParts implements GET /manufacturer-parts: filters companyId,
// mpn (case-insensitive exact) and status (default active), sorted by mpn
// (case-insensitive) then id, in cursor pages (limit default 50, maximum 200).
// include=part adds the part of each item.
func (s *Service) ListManufacturerParts(ctx context.Context, v url.Values) (*ManufacturerPartPage, error) {
	var f domain.FieldErrors
	company := parseIDParam(&f, v, "companyId")
	status := parseStatus(&f, v)
	withPart := domain.Include(&f, v.Get("include"), "part")
	if err := f.Err(); err != nil {
		return nil, err
	}
	limit, err := pagination.ParseLimit(v, MaxListLimit)
	if err != nil {
		return nil, err
	}
	filter := statusFilter(bson.D{}, status)
	if company != nil {
		filter = append(filter, bson.E{Key: "companyId", Value: *company})
	}
	if mpn := v.Get("mpn"); mpn != "" {
		filter = append(filter, bson.E{Key: "mpn", Value: mpn})
	}
	cur, err := s.st.DB.Collection(store.ManufacturerParts).Find(ctx, filter, options.Find().SetCollation(ciCollation()))
	if err != nil {
		return nil, err
	}
	var found []*ManufacturerPart
	if err := cur.All(ctx, &found); err != nil {
		return nil, err
	}
	page, next, err := paginate(found, func(m *ManufacturerPart) pageKey {
		return pageKey{Key: strings.ToLower(m.MPN), ID: m.ID.Hex()}
	}, limit, v.Get("cursor"))
	if err != nil {
		return nil, err
	}
	var ps map[bson.ObjectID]*PartSummary
	if withPart {
		ids := make([]bson.ObjectID, len(page))
		for i, m := range page {
			ids[i] = m.PartID
		}
		if ps, err = s.partSummaries(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := &ManufacturerPartPage{Items: make([]ManufacturerPartItem, 0, len(page)), NextCursor: next}
	for _, m := range page {
		it := ManufacturerPartItem{ManufacturerPartView: m.View()}
		if withPart {
			if it.Part = ps[m.PartID]; it.Part == nil {
				continue // the part, and with it m, was deleted since the first query
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// nullable returns a copy of the optional's value, nil when it is null.
func nullable(o optional.Optional[string]) *string {
	if o.Null {
		return nil
	}
	v := o.Value
	return &v
}

// DeleteManufacturerPart deletes the manufacturer part id read at version
// (admin) with store.Delete. A manufacturer part that any supplier
// part (active or inactive) points at is 409 blocked_by_dependency.
func (s *Service) DeleteManufacturerPart(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("manufacturer part not found")
	}
	return store.Delete(ctx, s.st, manufacturerPartKind, actor, oid, version, store.DeleteHooks[*ManufacturerPart]{
		Blocked: func(ctx context.Context, m *ManufacturerPart) error {
			return s.st.CheckDependencies(ctx, "supplier parts still point at the manufacturer part",
				store.Dependency{ObjectType: store.TypeSupplierPart, Filter: bson.D{{Key: "manufacturerPartId", Value: m.ID}}})
		},
	})
}

// DeletePartChildren deletes every supplier part and manufacturer part of the
// part partID (in that order, since supplier parts may point at manufacturer
// parts), one delete audit event each. It is the cascade of deleting a part
// and must run inside that delete's transaction.
func DeletePartChildren(ctx context.Context, st *store.Store, actor store.Actor, partID bson.ObjectID) error {
	filter := bson.D{{Key: "partId", Value: partID}}
	if _, err := store.DeleteCascade[*SupplierPart](ctx, st, supplierPartKind, actor, filter); err != nil {
		return err
	}
	_, err := store.DeleteCascade[*ManufacturerPart](ctx, st, manufacturerPartKind, actor, filter)
	return err
}
