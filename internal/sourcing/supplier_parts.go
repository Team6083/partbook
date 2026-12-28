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
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/units"
)

// DefaultPackQuantity is the packQuantity of a supplier part created without
// one.
const DefaultPackQuantity = "1"

// SupplierPart is a document of the supplierParts collection. The field names
// partId and packUnit are read by the part unit change check in
// internal/parts.
type SupplierPart struct {
	store.Meta         `bson:",inline"`
	PartID             bson.ObjectID  `bson:"partId"` // immutable
	CompanyID          bson.ObjectID  `bson:"companyId"`
	ManufacturerPartID *bson.ObjectID `bson:"manufacturerPartId"`
	SKU                *string        `bson:"sku"`
	URL                *string        `bson:"url"`
	GTIN               *string        `bson:"gtin"`         // as given; nil in documents written before it existed
	PackQuantity       string         `bson:"packQuantity"` // as given, number grammar, > 0
	PackUnit           *string        `bson:"packUnit"`     // canonical symbol; nil follows the part's unit
	Status             string         `bson:"status"`       // changed only by SetSupplierPartStatus
	Description        string         `bson:"description"`
}

// SupplierPartView is the API representation of a supplier part.
type SupplierPartView struct {
	store.MetaView
	PartID             string  `json:"partId"`
	CompanyID          string  `json:"companyId"`
	ManufacturerPartID *string `json:"manufacturerPartId"`
	SKU                *string `json:"sku"`
	URL                *string `json:"url"`
	GTIN               *string `json:"gtin"`
	PackQuantity       string  `json:"packQuantity"`
	PackUnit           *string `json:"packUnit"`
	Status             string  `json:"status"`
	Description        string  `json:"description"`
}

// View returns the API representation.
func (p *SupplierPart) View() SupplierPartView {
	v := SupplierPartView{
		MetaView: p.Meta.View(), PartID: p.PartID.Hex(), CompanyID: p.CompanyID.Hex(), SKU: p.SKU, URL: p.URL,
		GTIN: p.GTIN, PackQuantity: p.PackQuantity, PackUnit: p.PackUnit, Status: p.Status, Description: p.Description,
	}
	if p.ManufacturerPartID != nil {
		s := p.ManufacturerPartID.Hex()
		v.ManufacturerPartID = &s
	}
	return v
}

// AuditView implements store.Doc.
func (p *SupplierPart) AuditView() any { return p.View() }

// CurrentStatus and AssignStatus implement store.StatusDoc.
func (p *SupplierPart) CurrentStatus() string { return p.Status }
func (p *SupplierPart) AssignStatus(s string) { p.Status = s }

// SupplierPartCreate is the input of CreateSupplierPart (POST
// /parts/{id}/supplier-parts). The part comes from the path; the status of a
// new supplier part is always active. At least one of sku and url is required.
type SupplierPartCreate struct {
	CompanyID          string  `json:"companyId"`
	ManufacturerPartID *string `json:"manufacturerPartId"`
	SKU                *string `json:"sku"`
	URL                *string `json:"url"`
	GTIN               *string `json:"gtin"`
	PackQuantity       *string `json:"packQuantity"`
	PackUnit           *string `json:"packUnit"`
	Description        string  `json:"description"`
}

// SupplierPartPatch is the input of UpdateSupplierPart. partId and status
// cannot be sent. null clears manufacturerPartId, sku, url, gtin, packUnit and
// description and is a 400 for companyId and packQuantity.
type SupplierPartPatch struct {
	Version            *int                      `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	CompanyID          optional.Optional[string] `json:"companyId"`
	ManufacturerPartID optional.Optional[string] `json:"manufacturerPartId"`
	SKU                optional.Optional[string] `json:"sku"`
	URL                optional.Optional[string] `json:"url"`
	GTIN               optional.Optional[string] `json:"gtin"`
	PackQuantity       optional.Optional[string] `json:"packQuantity"`
	PackUnit           optional.Optional[string] `json:"packUnit"`
	Description        optional.Optional[string] `json:"description"`
}

// SupplierPartPage is one page of GET /supplier-parts.
type SupplierPartPage struct {
	Items      []SupplierPartItem `json:"items"`
	NextCursor *string            `json:"nextCursor"`
}

// SupplierPartItem is an item of GET /supplier-parts.
type SupplierPartItem struct {
	SupplierPartView
	Part *PartSummary `json:"part,omitempty"` // only with include=part
}

func checkPackQuantity(f *domain.FieldErrors, v string) {
	r, err := units.ParseNumber(v)
	switch {
	case err != nil:
		f.Add("packQuantity", domain.FieldInvalid, "must be a decimal, fraction or mixed number such as 12.5, 1/2 or 1 1/4")
	case !units.IsPositive(r):
		f.Add("packQuantity", domain.FieldOutOfRange, "must be greater than 0")
	}
}

// checkSKUOrURL requires at least one of sku and url.
func checkSKUOrURL(f *domain.FieldErrors, sku, u *string) {
	if sku == nil && u == nil {
		msg := "at least one of sku and url is required"
		f.Add("sku", domain.FieldRequired, msg)
		f.Add("url", domain.FieldRequired, msg)
	}
}

// normalizePackUnit returns the canonical symbol of a packUnit input. An empty
// string is a field error (use null); an unknown unit is 400 unknown_unit,
// returned after the field errors.
func normalizePackUnit(f *domain.FieldErrors, raw string) (canon *string, unitErr error) {
	if raw == "" {
		f.Add("packUnit", domain.FieldInvalid, "must not be empty; use null to follow the part's unit")
		return nil, nil
	}
	c, err := units.Normalize(raw)
	if err != nil {
		return nil, domain.MapUnitsError(err)
	}
	return &c, nil
}

// CheckPackUnitFits requires packUnit to be compatible with the
// part's unit, and a part without a unit allows none (400 incompatible_unit).
func CheckPackUnitFits(partUnit *string, packUnit string) error {
	if partUnit == nil {
		return apierr.IncompatibleUnit("the part has no unit, so packUnit must be null")
	}
	if !units.Compatible(*partUnit, packUnit) {
		return apierr.IncompatibleUnit("packUnit " + packUnit + " is not compatible with the unit " + *partUnit + " of the part")
	}
	return nil
}

// CheckManufacturerPartOf requires mp (nil when there is none) to be a
// manufacturer part of the part partID (field error manufacturerPartId).
func CheckManufacturerPartOf(mp *ManufacturerPart, partID bson.ObjectID) error {
	var f domain.FieldErrors
	switch {
	case mp == nil:
		f.Add("manufacturerPartId", domain.FieldNotFound, "no such manufacturer part")
	case mp.PartID != partID:
		f.Add("manufacturerPartId", domain.FieldInvalid, "the manufacturer part belongs to another part")
	}
	return f.Err()
}

// manufacturerPartFor loads and locks the manufacturer part a supplier part
// points at; it must exist and belong to the same part (400 field error
// manufacturerPartId). It may be inactive.
func (s *Service) manufacturerPartFor(ctx context.Context, id, partID bson.ObjectID) error {
	mp, _, err := loadRef[*ManufacturerPart](ctx, s, manufacturerPartKind, id)
	if err != nil {
		return err
	}
	return CheckManufacturerPartOf(mp, partID)
}

// BuildSupplierPart validates in and returns the supplier part of the part pid
// that it describes. It reads and writes nothing. It is returned even with an
// error, so that a caller can go on checking it.
func BuildSupplierPart(pid bson.ObjectID, in SupplierPartCreate) (*SupplierPart, error) {
	var f domain.FieldErrors
	cid, _ := requiredID(&f, "companyId", in.CompanyID, "company")
	var mpid *bson.ObjectID
	if in.ManufacturerPartID != nil {
		if id, ok := optionalID(&f, "manufacturerPartId", *in.ManufacturerPartID, "manufacturer part"); ok {
			mpid = &id
		}
	}
	if in.SKU != nil {
		domain.Name(&f, "sku", *in.SKU, domain.MaxNameLen)
	}
	if in.URL != nil {
		domain.URL(&f, "url", *in.URL, true)
	}
	if in.GTIN != nil {
		domain.GTIN(&f, "gtin", *in.GTIN)
	}
	checkSKUOrURL(&f, in.SKU, in.URL)
	pack := DefaultPackQuantity
	if in.PackQuantity != nil {
		pack = *in.PackQuantity
	}
	checkPackQuantity(&f, pack)
	var packUnit *string
	var unitErr error
	if in.PackUnit != nil {
		packUnit, unitErr = normalizePackUnit(&f, *in.PackUnit)
	}
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	p := &SupplierPart{
		PartID: pid, CompanyID: cid, ManufacturerPartID: mpid, SKU: in.SKU, URL: in.URL,
		GTIN: in.GTIN, PackQuantity: pack, PackUnit: packUnit, Status: store.StatusActive, Description: in.Description,
	}
	if err := f.Err(); err != nil {
		return p, err
	}
	return p, unitErr
}

// CreateSupplierPart creates a supplier part of the part partID.
//
// The part must exist (404). The company must exist and be a supplier, and a
// manufacturerPartId must name an existing manufacturer part of the same part
// (400 field errors); all three are locked (store.LockReferenced). packUnit
// must be null or a known unit (400 unknown_unit) compatible with the part's
// unit (400 incompatible_unit; a part without unit allows none). An active
// supplier part of the same company with the same sku (case-insensitive) is
// 409 duplicate; parts without sku never collide.
func (s *Service) CreateSupplierPart(ctx context.Context, actor store.Actor, partID string, in SupplierPartCreate) (*SupplierPart, error) {
	pid, err := parsePartID(partID)
	if err != nil {
		return nil, err
	}
	p, err := BuildSupplierPart(pid, in)
	if err != nil {
		return nil, err
	}
	cid, mpid, packUnit := p.CompanyID, p.ManufacturerPartID, p.PackUnit
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		part, err := s.loadPart(ctx, pid)
		if err != nil {
			return err
		}
		if err := s.companyFor(ctx, cid, roleSupplier); err != nil {
			return err
		}
		if mpid != nil {
			if err := s.manufacturerPartFor(ctx, *mpid, pid); err != nil {
				return err
			}
		}
		if packUnit != nil {
			if err := CheckPackUnitFits(part.Unit, *packUnit); err != nil {
				return err
			}
		}
		if err := s.st.Insert(ctx, supplierPartKind, actor, p); err != nil {
			return err
		}
		return search.Refresh(ctx, s.st, pid)
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// GetSupplierPart returns one supplier part; an id that is not valid hex is a
// 404.
func (s *Service) GetSupplierPart(ctx context.Context, id string) (*SupplierPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("supplier part not found")
	}
	return store.Load[*SupplierPart](ctx, s.st, supplierPartKind, oid)
}

// UpdateSupplierPart applies a patch to the supplier part id read at version
// and checks the final state: at least one of sku and url remains (400); a
// changed companyId must be a supplier and a changed manufacturerPartId must
// belong to the same part (400 field errors; both locked); a changed packUnit
// must fit the part's unit (400 incompatible_unit; the part is locked because
// its unit was read). Uniqueness (companyId, sku) among active supplier parts
// is enforced by the index (409 duplicate).
func (s *Service) UpdateSupplierPart(ctx context.Context, actor store.Actor, id string, version int, in SupplierPartPatch) (*SupplierPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("supplier part not found")
	}
	var f domain.FieldErrors
	var newCompany, newMP *bson.ObjectID
	if in.CompanyID.Set && in.CompanyID.Null {
		f.Add("companyId", domain.FieldRequired, "must not be null")
	}
	if in.CompanyID.HasValue() {
		if cid, ok := optionalID(&f, "companyId", in.CompanyID.Value, "company"); ok {
			newCompany = &cid
		}
	}
	if in.ManufacturerPartID.HasValue() {
		if mid, ok := optionalID(&f, "manufacturerPartId", in.ManufacturerPartID.Value, "manufacturer part"); ok {
			newMP = &mid
		}
	}
	if in.SKU.HasValue() {
		domain.Name(&f, "sku", in.SKU.Value, domain.MaxNameLen)
	}
	if in.URL.HasValue() {
		domain.URL(&f, "url", in.URL.Value, true)
	}
	if in.GTIN.HasValue() {
		domain.GTIN(&f, "gtin", in.GTIN.Value)
	}
	if in.PackQuantity.Set && in.PackQuantity.Null {
		f.Add("packQuantity", domain.FieldRequired, "must not be null")
	}
	if in.PackQuantity.HasValue() {
		checkPackQuantity(&f, in.PackQuantity.Value)
	}
	var newUnit *string
	var unitErr error
	if in.PackUnit.HasValue() {
		newUnit, unitErr = normalizePackUnit(&f, in.PackUnit.Value)
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	if unitErr != nil {
		return nil, unitErr
	}
	partOf := func(p *SupplierPart) bson.ObjectID { return p.PartID }
	return updatePartNumber(ctx, s, supplierPartKind, actor, oid, version, partOf,
		func(ctx context.Context, p *SupplierPart) (store.Extra, error) {
			old := *p
			if in.SKU.Set {
				p.SKU = nullable(in.SKU)
			}
			if in.URL.Set {
				p.URL = nullable(in.URL)
			}
			if in.GTIN.Set {
				p.GTIN = nullable(in.GTIN)
			}
			if in.PackQuantity.HasValue() {
				p.PackQuantity = in.PackQuantity.Value
			}
			if in.PackUnit.Set {
				p.PackUnit = newUnit // nil when null
			}
			if in.Description.Set {
				p.Description = in.Description.Value // "" when null
			}
			if in.ManufacturerPartID.Set {
				p.ManufacturerPartID = newMP // nil when null
			}
			if newCompany != nil {
				p.CompanyID = *newCompany
			}
			var rf domain.FieldErrors
			checkSKUOrURL(&rf, p.SKU, p.URL)
			if err := rf.Err(); err != nil {
				return nil, err
			}
			if p.CompanyID != old.CompanyID {
				if err := s.companyFor(ctx, p.CompanyID, roleSupplier); err != nil {
					return nil, err
				}
			}
			if p.ManufacturerPartID != nil && (old.ManufacturerPartID == nil || *p.ManufacturerPartID != *old.ManufacturerPartID) {
				if err := s.manufacturerPartFor(ctx, *p.ManufacturerPartID, p.PartID); err != nil {
					return nil, err
				}
			}
			if p.PackUnit != nil && (old.PackUnit == nil || *p.PackUnit != *old.PackUnit) {
				part, err := s.loadPart(ctx, p.PartID)
				if err != nil {
					return nil, err
				}
				if err := CheckPackUnitFits(part.Unit, *p.PackUnit); err != nil {
					return nil, err
				}
			}
			return nil, nil
		})
}

// SetSupplierPartStatus implements deactivate and activate (to is
// store.StatusInactive or store.StatusActive) with store.SetStatus.
// Activating while another active supplier part of the same company has the
// same sku (case-insensitive) is 409 duplicate.
func (s *Service) SetSupplierPartStatus(ctx context.Context, actor store.Actor, id string, version int, to string) (*SupplierPart, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("supplier part not found")
	}
	return store.SetStatus[*SupplierPart](ctx, s.st, supplierPartKind, actor, oid, version, to)
}

// ListPartSupplierParts implements GET /parts/{id}/supplier-parts: the part's
// supplier parts (status filter default active), sorted like GET
// /supplier-parts (sku case-insensitive with null skus last, then id),
// without pagination. The part must exist (404).
func (s *Service) ListPartSupplierParts(ctx context.Context, partID string, v url.Values) ([]*SupplierPart, error) {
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
	found, err := s.findSupplierParts(ctx, statusFilter(bson.D{{Key: "partId", Value: pid}}, status))
	if err != nil {
		return nil, err
	}
	sorted, _, err := paginate(found, supplierPartKey, len(found)+1, "")
	if err != nil {
		return nil, err
	}
	return sorted, nil
}

func (s *Service) findSupplierParts(ctx context.Context, filter bson.D) ([]*SupplierPart, error) {
	cur, err := s.st.DB.Collection(store.SupplierParts).Find(ctx, filter, options.Find().SetCollation(ciCollation()))
	if err != nil {
		return nil, err
	}
	out := []*SupplierPart{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// supplierPartKey sorts by sku (case-folded), parts without sku last, then id.
func supplierPartKey(p *SupplierPart) pageKey {
	k := pageKey{ID: p.ID.Hex()}
	if p.SKU == nil {
		k.Missing = true
	} else {
		k.Key = strings.ToLower(*p.SKU)
	}
	return k
}

// ListSupplierParts implements GET /supplier-parts: filters companyId, sku
// (case-insensitive exact), gtin (the whole number, in any of its lengths) and
// status (default active), sorted by sku (case-insensitive, supplier parts
// without sku last) then id, in cursor pages (limit default 50, maximum 200).
// include=part adds the part of each item.
func (s *Service) ListSupplierParts(ctx context.Context, v url.Values) (*SupplierPartPage, error) {
	var f domain.FieldErrors
	company := parseIDParam(&f, v, "companyId")
	status := parseStatus(&f, v)
	withPart := domain.Include(&f, v.Get("include"), "part")
	sku := v.Get("sku")
	domain.QueryText(&f, "sku", sku, domain.MaxNameLen)
	gtin := v.Get("gtin")
	if gtin != "" {
		domain.GTIN(&f, "gtin", gtin)
	}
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
	if sku != "" {
		filter = append(filter, bson.E{Key: "sku", Value: sku})
	}
	if gtin != "" {
		filter = append(filter, bson.E{Key: "gtin", Value: bson.D{{Key: "$in", Value: domain.GTINSpellings(gtin)}}})
	}
	found, err := s.findSupplierParts(ctx, filter)
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(found, supplierPartKey, limit, v.Get("cursor"))
	if err != nil {
		return nil, err
	}
	var ps map[bson.ObjectID]*PartSummary
	if withPart {
		ids := make([]bson.ObjectID, len(page))
		for i, p := range page {
			ids[i] = p.PartID
		}
		if ps, err = s.partSummaries(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := &SupplierPartPage{Items: make([]SupplierPartItem, 0, len(page)), NextCursor: next}
	for _, p := range page {
		it := SupplierPartItem{SupplierPartView: p.View()}
		if withPart {
			if it.Part = ps[p.PartID]; it.Part == nil {
				continue // the part, and with it p, was deleted since the first query
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// DeleteSupplierPart deletes the supplier part id read at version (admin)
// with store.Delete. Nothing references a supplier part, so there
// are no dependency checks.
func (s *Service) DeleteSupplierPart(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("supplier part not found")
	}
	partOf := func(p *SupplierPart) bson.ObjectID { return p.PartID }
	return deletePartNumber(ctx, s, supplierPartKind, actor, oid, version, partOf, nil)
}
