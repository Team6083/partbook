package sourcing

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
)

// Limits of the company fields (the name is longer than other entities' names
// because company names often are).
const (
	MaxCompanyNameLen = 200
	MaxAliasLen       = 100
	MaxAliases        = 20
)

var currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)

// Company is a document of the companies collection.
type Company struct {
	store.Meta     `bson:",inline"`
	Name           string  `bson:"name"`
	Website        *string `bson:"website"` // http or https URL; nil when not given
	Description    string  `bson:"description"`
	IsManufacturer bool    `bson:"isManufacturer"`
	IsSupplier     bool    `bson:"isSupplier"`
	// Aliases are other names of the company; the name and every alias are
	// unique among all companies (case-insensitively).
	Aliases         []string `bson:"aliases"`
	DefaultCurrency *string  `bson:"defaultCurrency"` // ISO 4217 code form; nil when not given
	// NameKeys is server-maintained: the name and every alias. A unique
	// multikey index on it makes them unique across companies. Never in the
	// API (not in CompanyView).
	NameKeys []string `bson:"nameKeys"`
}

// syncKeys normalizes the document before it is written: aliases is never
// nil, and nameKeys is the name followed by the aliases.
func (c *Company) syncKeys() {
	if c.Aliases == nil {
		c.Aliases = []string{}
	}
	c.NameKeys = append([]string{c.Name}, c.Aliases...)
}

// CompanyView is the API representation of a company.
type CompanyView struct {
	store.MetaView
	Name            string   `json:"name"`
	Website         *string  `json:"website"`
	Description     string   `json:"description"`
	IsManufacturer  bool     `json:"isManufacturer"`
	IsSupplier      bool     `json:"isSupplier"`
	Aliases         []string `json:"aliases"`
	DefaultCurrency *string  `json:"defaultCurrency"`
}

// View returns the API representation.
func (c *Company) View() CompanyView {
	aliases := c.Aliases
	if aliases == nil {
		aliases = []string{} // documents from before aliases existed
	}
	return CompanyView{
		MetaView: c.Meta.View(), Name: c.Name, Website: c.Website, Description: c.Description,
		IsManufacturer: c.IsManufacturer, IsSupplier: c.IsSupplier,
		Aliases: aliases, DefaultCurrency: c.DefaultCurrency,
	}
}

// AuditView implements store.Doc.
func (c *Company) AuditView() any { return c.View() }

// CompanyCreate is the input of CreateCompany (POST /companies). At least one
// of isManufacturer and isSupplier must be true.
type CompanyCreate struct {
	Name            string   `json:"name"`
	Website         *string  `json:"website"`
	Description     string   `json:"description"`
	IsManufacturer  bool     `json:"isManufacturer"`
	IsSupplier      bool     `json:"isSupplier"`
	Aliases         []string `json:"aliases"` // absent or null: none
	DefaultCurrency *string  `json:"defaultCurrency"`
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
	// Aliases replaces the whole list; null is a 400. DefaultCurrency null clears it.
	Aliases         optional.Optional[[]string] `json:"aliases"`
	DefaultCurrency optional.Optional[string]   `json:"defaultCurrency"`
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

// checkAliasList validates the aliases on their own: at most MaxAliases, each
// a valid name of at most MaxAliasLen characters, none repeated.
//
// Repeats are found with strings.EqualFold, which approximates the
// case-insensitive collation of the unique index (locale en, strength 2); a
// pair the two disagree on is still caught across companies by the index.
func checkAliasList(f *domain.FieldErrors, aliases []string) {
	if len(aliases) > MaxAliases {
		f.Add("aliases", domain.FieldTooLong, fmt.Sprintf("must have at most %d entries", MaxAliases))
		return // checking the entries of a huge list takes too long
	}
	for i, a := range aliases {
		field := fmt.Sprintf("aliases[%d]", i)
		domain.Name(f, field, a, MaxAliasLen)
		for _, b := range aliases[:i] {
			if strings.EqualFold(a, b) {
				f.Add(field, domain.FieldDuplicate, "must not repeat another alias of the company (ignoring case)")
				break
			}
		}
	}
}

// checkAliasesVsName rejects an alias equal to the company's own name
// (strings.EqualFold, an approximation of the index collation).
func checkAliasesVsName(f *domain.FieldErrors, name string, aliases []string) {
	if len(aliases) > MaxAliases {
		return // checkAliasList reports only that
	}
	for i, a := range aliases {
		if strings.EqualFold(a, name) {
			f.Add(fmt.Sprintf("aliases[%d]", i), domain.FieldDuplicate, "must differ from the company's name (ignoring case)")
		}
	}
}

func checkCurrency(f *domain.FieldErrors, v string) {
	if !currencyRE.MatchString(v) {
		f.Add("defaultCurrency", domain.FieldInvalid, "must be a currency code of 3 uppercase letters, such as TWD or USD")
	}
}

// checkNameKeys reports 409 duplicate when the name or an alias of c is the
// name or an alias of another company (case-insensitively, like the unique
// index nameKeys_ci_unique, which still guards against a concurrent writer).
// details.fields names the colliding field and details.value the value.
func (s *Service) checkNameKeys(ctx context.Context, c *Company) error {
	coll := s.st.DB.Collection(store.Companies)
	for i, key := range c.NameKeys {
		field := "name"
		if i > 0 {
			field = fmt.Sprintf("aliases[%d]", i-1)
		}
		err := coll.FindOne(ctx, bson.D{{Key: "nameKeys", Value: key}, {Key: "_id", Value: bson.D{{Key: "$ne", Value: c.ID}}}},
			options.FindOne().SetCollation(&options.Collation{Locale: "en", Strength: 2}).
				SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return err
		}
		return DuplicateCompanyName(field, key)
	}
	return nil
}

// DuplicateCompanyName is the error for the name or alias key, sent in field,
// that another company already has.
func DuplicateCompanyName(field, key string) *apierr.Error {
	return apierr.Duplicate("another company already has the name or alias "+fmt.Sprintf("%q", key)).
		WithDetails("fields", []apierr.FieldError{{Field: field, Code: domain.FieldDuplicate, Message: "conflicts with the name or an alias of an existing company"}}).
		WithDetails("value", key)
}

// BuildCompany validates in and returns the company it describes. It reads and
// writes nothing. The company is returned even with an error, so that a caller
// can go on checking it.
func BuildCompany(in CompanyCreate) (*Company, error) {
	var f domain.FieldErrors
	domain.Name(&f, "name", in.Name, MaxCompanyNameLen)
	if in.Website != nil {
		domain.URL(&f, "website", *in.Website, true)
	}
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	checkRoles(&f, in.IsManufacturer, in.IsSupplier)
	checkAliasList(&f, in.Aliases)
	checkAliasesVsName(&f, in.Name, in.Aliases)
	if in.DefaultCurrency != nil {
		checkCurrency(&f, *in.DefaultCurrency)
	}
	c := &Company{
		Name: in.Name, Website: in.Website, Description: in.Description,
		IsManufacturer: in.IsManufacturer, IsSupplier: in.IsSupplier,
		Aliases: append([]string{}, in.Aliases...), DefaultCurrency: in.DefaultCurrency,
	}
	c.syncKeys()
	return c, f.Err()
}

// CreateCompany validates and stores a new company with its audit event.
func (s *Service) CreateCompany(ctx context.Context, actor store.Actor, in CompanyCreate) (*Company, error) {
	c, err := BuildCompany(in)
	if err != nil {
		return nil, err
	}
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		c.ID = bson.NewObjectID() // so the check can exclude the company itself
		if err := s.checkNameKeys(ctx, c); err != nil {
			return err
		}
		return s.st.Insert(ctx, companyKind, actor, c)
	})
	if err != nil {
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
// 409 blocked_by_dependency.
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
	notNull("aliases", in.Aliases.Set, in.Aliases.Null)
	if in.Name.HasValue() {
		domain.Name(&f, "name", in.Name.Value, MaxCompanyNameLen)
	}
	if in.Website.HasValue() {
		domain.URL(&f, "website", in.Website.Value, true)
	}
	if in.Aliases.HasValue() {
		checkAliasList(&f, in.Aliases.Value)
	}
	if in.DefaultCurrency.HasValue() {
		checkCurrency(&f, in.DefaultCurrency.Value)
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	notNull("isManufacturer", in.IsManufacturer.Set, in.IsManufacturer.Null)
	notNull("isSupplier", in.IsSupplier.Set, in.IsSupplier.Null)
	if err := f.Err(); err != nil {
		return nil, err
	}
	var renamed bool
	mutate := func(ctx context.Context, c *Company) (store.Extra, error) {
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
		if in.Aliases.HasValue() {
			c.Aliases = append([]string{}, in.Aliases.Value...)
		}
		if in.DefaultCurrency.Set {
			c.DefaultCurrency = nullable(in.DefaultCurrency)
		}
		var rf domain.FieldErrors
		checkRoles(&rf, c.IsManufacturer, c.IsSupplier)
		if in.Name.HasValue() || in.Aliases.HasValue() {
			checkAliasesVsName(&rf, c.Name, c.Aliases)
		}
		if err := rf.Err(); err != nil {
			return nil, err
		}
		c.syncKeys()
		if err := s.checkNameKeys(ctx, c); err != nil {
			return nil, err
		}
		renamed = c.Name != old.Name || !slices.Equal(c.Aliases, old.Aliases)
		return nil, s.checkRoleRemoval(ctx, &old, c)
	}
	var updated *Company
	err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
		renamed = false
		var err error
		updated, err = store.Update(ctx, s.st, companyKind, actor, oid, version, mutate)
		if err != nil || !renamed {
			return err
		}
		// The parts that show the names in their search text.
		return search.RefreshCompanies(ctx, s.st, oid)
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// checkRoleRemoval refuses to drop a role the company still has parts for.
func (s *Service) checkRoleRemoval(ctx context.Context, old, c *Company) error {
	byCompany := bson.D{{Key: "companyId", Value: c.ID}}
	var deps []store.Dependency
	if old.IsManufacturer && !c.IsManufacturer {
		deps = append(deps, store.Dependency{ObjectType: store.TypeManufacturerPart, Filter: byCompany})
	}
	if old.IsSupplier && !c.IsSupplier {
		deps = append(deps, store.Dependency{ObjectType: store.TypeSupplierPart, Filter: byCompany})
	}
	return s.st.CheckDependencies(ctx, "the company still has parts of the role being removed; they must be deleted first", deps...)
}

// ListCompanies implements GET /companies: filters q (case-insensitive
// substring of the name or of any alias), isManufacturer and isSupplier, sorted by name
// (case-insensitive) then id, in cursor pages (limit default 50, maximum 200).
func (s *Service) ListCompanies(ctx context.Context, v url.Values) (*CompanyPage, error) {
	var f domain.FieldErrors
	manufacturer := parseBoolParam(&f, v, "isManufacturer")
	supplier := parseBoolParam(&f, v, "isSupplier")
	q := v.Get("q")
	domain.QueryText(&f, "q", q, MaxCompanyNameLen)
	if err := f.Err(); err != nil {
		return nil, err
	}
	limit, err := pagination.ParseLimit(v, MaxListLimit)
	if err != nil {
		return nil, err
	}
	filter := bson.D{}
	if q != "" {
		re := bson.D{{Key: "$regex", Value: regexp.QuoteMeta(q)}, {Key: "$options", Value: "i"}}
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "name", Value: re}}, bson.D{{Key: "aliases", Value: re}},
		}})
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
// parts, active or inactive, is 409 blocked_by_dependency.
func (s *Service) DeleteCompany(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("company not found")
	}
	return store.Delete(ctx, s.st, companyKind, actor, oid, version, store.DeleteHooks[*Company]{
		Blocked: func(ctx context.Context, c *Company) error {
			byCompany := bson.D{{Key: "companyId", Value: c.ID}}
			return s.st.CheckDependencies(ctx, "the company still has manufacturer parts or supplier parts",
				store.Dependency{ObjectType: store.TypeManufacturerPart, Filter: byCompany},
				store.Dependency{ObjectType: store.TypeSupplierPart, Filter: byCompany})
		},
	})
}
