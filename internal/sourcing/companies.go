package sourcing

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/store"
)

// Company is a document of the companies collection.
type Company struct {
	store.Meta     `bson:",inline"`
	Name           string  `bson:"name"`
	Website        *string `bson:"website"` // https URL; nil when not given
	Description    string  `bson:"description"`
	IsManufacturer bool    `bson:"isManufacturer"`
	IsSupplier     bool    `bson:"isSupplier"`
}

// CompanyView is the API representation of a company.
type CompanyView struct {
	store.MetaView
	Name           string  `json:"name"`
	Website        *string `json:"website"`
	Description    string  `json:"description"`
	IsManufacturer bool    `json:"isManufacturer"`
	IsSupplier     bool    `json:"isSupplier"`
}

// View returns the API representation.
func (c *Company) View() CompanyView {
	return CompanyView{
		MetaView: c.Meta.View(), Name: c.Name, Website: c.Website, Description: c.Description,
		IsManufacturer: c.IsManufacturer, IsSupplier: c.IsSupplier,
	}
}

// AuditView implements store.Doc.
func (c *Company) AuditView() any { return c.View() }

// CompanyCreate is the input of CreateCompany (POST /companies). At least one
// of isManufacturer and isSupplier must be true.
type CompanyCreate struct {
	Name           string  `json:"name"`
	Website        *string `json:"website"`
	Description    string  `json:"description"`
	IsManufacturer bool    `json:"isManufacturer"`
	IsSupplier     bool    `json:"isSupplier"`
}

// CompanyPatch is the input of UpdateCompany (PATCH /companies/{id}). Only
// fields that are present change; null clears website and description and is
// a 400 for the other fields.
type CompanyPatch struct {
	Version        *int                      `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Name           optional.Optional[string] `json:"name"`
	Website        optional.Optional[string] `json:"website"`
	Description    optional.Optional[string] `json:"description"`
	IsManufacturer optional.Optional[bool]   `json:"isManufacturer"`
	IsSupplier     optional.Optional[bool]   `json:"isSupplier"`
}

// CompanyPage is one page of a company list.
type CompanyPage struct {
	Items      []CompanyView `json:"items"`
	NextCursor *string       `json:"nextCursor"`
}

func checkRoles(f *domain.FieldErrors, manufacturer, supplier bool) {
	if !manufacturer && !supplier {
		msg := "at least one of isManufacturer and isSupplier must be true"
		f.Add("isManufacturer", domain.FieldInvalid, msg)
		f.Add("isSupplier", domain.FieldInvalid, msg)
	}
}

// CreateCompany validates and stores a new company with its audit event.
func (s *Service) CreateCompany(ctx context.Context, actor store.Actor, in CompanyCreate) (*Company, error) {
	var f domain.FieldErrors
	domain.Name(&f, "name", in.Name, domain.MaxNameLen)
	if in.Website != nil {
		domain.URL(&f, "website", *in.Website, false)
	}
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	checkRoles(&f, in.IsManufacturer, in.IsSupplier)
	if err := f.Err(); err != nil {
		return nil, err
	}
	c := &Company{
		Name: in.Name, Website: in.Website, Description: in.Description,
		IsManufacturer: in.IsManufacturer, IsSupplier: in.IsSupplier,
	}
	if err := s.st.Insert(ctx, companyKind, actor, c); err != nil {
		return nil, err
	}
	return c, nil
}

// GetCompany returns one company; an id that is not valid hex is a 404.
func (s *Service) GetCompany(ctx context.Context, id string) (*Company, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("company not found")
	}
	return store.Load[*Company](ctx, s.st, companyKind, oid)
}

// UpdateCompany applies a patch to the company id read at version.
//
// Removing a role (isManufacturer or isSupplier set to false) while the
// company still has manufacturer or supplier parts, active or inactive, is
// 409 in_use with details.affectedManufacturerParts / affectedSupplierParts.
// The write replaces the company document, so it conflicts with a concurrent
// part creation that locked the company (store.LockReferenced) and one of the
// two sees the other's result.
func (s *Service) UpdateCompany(ctx context.Context, actor store.Actor, id string, version int, in CompanyPatch) (*Company, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("company not found")
	}
	var f domain.FieldErrors
	notNull := func(field string, set, null bool) {
		if set && null {
			f.Add(field, domain.FieldRequired, "must not be null")
		}
	}
	notNull("name", in.Name.Set, in.Name.Null)
	if in.Name.HasValue() {
		domain.Name(&f, "name", in.Name.Value, domain.MaxNameLen)
	}
	if in.Website.HasValue() {
		domain.URL(&f, "website", in.Website.Value, false)
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	notNull("isManufacturer", in.IsManufacturer.Set, in.IsManufacturer.Null)
	notNull("isSupplier", in.IsSupplier.Set, in.IsSupplier.Null)
	if err := f.Err(); err != nil {
		return nil, err
	}
	return store.Update(ctx, s.st, companyKind, actor, oid, version,
		func(ctx context.Context, c *Company) (map[string]store.Change, error) {
			old := *c
			if in.Name.HasValue() {
				c.Name = in.Name.Value
			}
			if in.Website.Set {
				c.Website = nullable(in.Website)
			}
			if in.Description.Set {
				c.Description = in.Description.Value // "" when null
			}
			if in.IsManufacturer.HasValue() {
				c.IsManufacturer = in.IsManufacturer.Value
			}
			if in.IsSupplier.HasValue() {
				c.IsSupplier = in.IsSupplier.Value
			}
			var rf domain.FieldErrors
			checkRoles(&rf, c.IsManufacturer, c.IsSupplier)
			if err := rf.Err(); err != nil {
				return nil, err
			}
			return nil, s.checkRoleRemoval(ctx, &old, c)
		})
}

// checkRoleRemoval refuses to drop a role the company still has parts for.
func (s *Service) checkRoleRemoval(ctx context.Context, old, c *Company) error {
	var e *apierr.Error
	count := func(coll, detail, what string) error {
		n, err := s.st.DB.Collection(coll).CountDocuments(ctx, bson.D{{Key: "companyId", Value: c.ID}})
		if err != nil {
			return err
		}
		if n > 0 {
			if e == nil {
				e = apierr.InUse("the company still has " + what + "; they must be deleted first")
			}
			e = e.WithDetails(detail, int(n))
		}
		return nil
	}
	if old.IsManufacturer && !c.IsManufacturer {
		if err := count(store.ManufacturerParts, "affectedManufacturerParts", "manufacturer parts"); err != nil {
			return err
		}
	}
	if old.IsSupplier && !c.IsSupplier {
		if err := count(store.SupplierParts, "affectedSupplierParts", "supplier parts"); err != nil {
			return err
		}
	}
	if e != nil {
		return e
	}
	return nil
}

// ListCompanies implements GET /companies: filters q (case-insensitive
// substring of the name), isManufacturer and isSupplier, sorted by name
// (case-insensitive) then id, in cursor pages (limit default 50, maximum 200).
func (s *Service) ListCompanies(ctx context.Context, v url.Values) (*CompanyPage, error) {
	var f domain.FieldErrors
	manufacturer := parseBoolParam(&f, v, "isManufacturer")
	supplier := parseBoolParam(&f, v, "isSupplier")
	if err := f.Err(); err != nil {
		return nil, err
	}
	limit, err := pagination.ParseLimit(v, MaxListLimit)
	if err != nil {
		return nil, err
	}
	filter := bson.D{}
	if q := v.Get("q"); q != "" {
		filter = append(filter, bson.E{Key: "name", Value: bson.D{{Key: "$regex", Value: regexp.QuoteMeta(q)}, {Key: "$options", Value: "i"}}})
	}
	if manufacturer != nil {
		filter = append(filter, bson.E{Key: "isManufacturer", Value: *manufacturer})
	}
	if supplier != nil {
		filter = append(filter, bson.E{Key: "isSupplier", Value: *supplier})
	}
	cur, err := s.st.DB.Collection(store.Companies).Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var found []*Company
	if err := cur.All(ctx, &found); err != nil {
		return nil, err
	}
	page, next, err := paginate(found, func(c *Company) pageKey {
		return pageKey{Key: strings.ToLower(c.Name), ID: c.ID.Hex()}
	}, limit, v.Get("cursor"))
	if err != nil {
		return nil, err
	}
	out := &CompanyPage{Items: make([]CompanyView, len(page)), NextCursor: next}
	for i, c := range page {
		out.Items[i] = c.View()
	}
	return out, nil
}

// DeleteCompany deletes the company id read at version (admin)
// with store.Delete. A company that still has manufacturer parts or supplier
// parts, active or inactive, is 409 in_use with details.manufacturerPartCount
// and details.supplierPartCount.
func (s *Service) DeleteCompany(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("company not found")
	}
	return store.Delete(ctx, s.st, companyKind, actor, oid, version, store.DeleteHooks[*Company]{
		InUse: func(ctx context.Context, c *Company) error {
			mps, err := s.st.DB.Collection(store.ManufacturerParts).CountDocuments(ctx, bson.D{{Key: "companyId", Value: c.ID}})
			if err != nil {
				return err
			}
			sps, err := s.st.DB.Collection(store.SupplierParts).CountDocuments(ctx, bson.D{{Key: "companyId", Value: c.ID}})
			if err != nil {
				return err
			}
			if mps == 0 && sps == 0 {
				return nil
			}
			return apierr.InUse("the company still has manufacturer parts or supplier parts").
				WithDetails("manufacturerPartCount", mps).WithDetails("supplierPartCount", sps)
		},
	})
}
