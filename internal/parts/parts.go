// Package parts implements the operations on parts: creation and updates,
// parameter values, the template/variant rules, the read model with effective
// and missing parameters, and the search/filter/sort engine behind
// GET /parts. The HTTP handlers in internal/api only decode requests, call a
// Service method and encode the result or the error.
//
// Like internal/catalog, every Service method takes the ctx it should run
// with and never starts a transaction of its own when ctx already carries one,
// so the batch import can run the same methods inside its outer
// transaction with a store.WithImport context.
package parts

import (
	"errors"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// Service is the entry point of the part operations.
type Service struct {
	st *store.Store
	// listBatchSize and paramSortCap are fields so that tests can lower them.
	listBatchSize, paramSortCap int
	// partRead, set by tests only, runs after each part that List reads.
	partRead func()
}

// New returns a Service on st.
func New(st *store.Store) *Service {
	return &Service{st: st, listBatchSize: listBatchSize, paramSortCap: paramSortCap}
}

var (
	partKind = store.Kind{Collection: store.Parts, ObjectType: store.TypePart, Label: "part"}
	// Kinds of the entities a part references; used by store.LockReferenced
	// and for lookups.
	categoryKind = store.Kind{Collection: store.Categories, ObjectType: store.TypeCategory, Label: "category"}
	templateKind = store.Kind{Collection: store.ParameterTemplates, ObjectType: store.TypeParameterTemplate, Label: "parameter template"}
)

const (
	TrackingSerialized = "serialized"
	TrackingQuantity   = "quantity"
	TrackingPackaged   = "packaged"
)

// Part statuses (the shared store.StatusActive and store.StatusInactive).
// Only SetStatus (deactivate/activate) changes the status.
const (
	StatusActive   = store.StatusActive
	StatusInactive = store.StatusInactive
)

func validTrackingMode(s string) bool {
	switch s {
	case TrackingSerialized, TrackingQuantity, TrackingPackaged:
		return true
	}
	return false
}

// Part is a document of the parts collection.
type Part struct {
	store.Meta   `bson:",inline"`
	Name         string         `bson:"name"`
	Description  string         `bson:"description"`
	CategoryID   bson.ObjectID  `bson:"categoryId"`
	Unit         *string        `bson:"unit"` // canonical symbol; nil counts in pieces
	TrackingMode string         `bson:"trackingMode"`
	IsTemplate   bool           `bson:"isTemplate"`
	VariantOfID  *bson.ObjectID `bson:"variantOfId"`
	// VariantParameters are the parameter templates the variants of a template
	// part fill in. Documents written before the field have none.
	VariantParameters []bson.ObjectID `bson:"variantParameters"`
	IsVirtual         bool            `bson:"isVirtual"`
	IsPurchaseable    bool            `bson:"isPurchaseable"`
	IsAssembly        bool            `bson:"isAssembly"`
	// Images are the part's own; read models add those a variant inherits.
	// Documents written before the field have none.
	Images []Image `bson:"images"`
	// Links are the part's own; read models add those of the template part.
	// Documents written before the field have none.
	Links      []Link      `bson:"links"`
	Status     string      `bson:"status"`
	Parameters []Parameter `bson:"parameters"` // own values only, sorted by templateId
	// SearchText is what q searches, kept by package search. It is here so
	// that a write, which replaces the whole document, keeps it. Never in the
	// API (not in PartView).
	SearchText string `bson:"searchText"`
}

// Parameter is one own parameter value of a part.
type Parameter struct {
	TemplateID bson.ObjectID `bson:"templateId"`
	Value      string        `bson:"value"`
	Unit       *string       `bson:"unit"` // canonical symbol
}

// ParameterView is the API form of an own parameter value.
type ParameterView struct {
	TemplateID string  `json:"templateId"`
	Value      string  `json:"value"`
	Unit       *string `json:"unit"`
}

// PartView is the stored part as the API shows it (the audit view).
type PartView struct {
	store.MetaView
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	CategoryID   string  `json:"categoryId"`
	Unit         *string `json:"unit"`
	TrackingMode string  `json:"trackingMode"`
	IsTemplate   bool    `json:"isTemplate"`
	VariantOfID  *string `json:"variantOfId"`
	// VariantParameters is never null.
	VariantParameters []string `json:"variantParameters"`
	IsVirtual         bool     `json:"isVirtual"`
	IsPurchaseable    bool     `json:"isPurchaseable"`
	IsAssembly        bool     `json:"isAssembly"`
	// Images is never null.
	Images []Image `json:"images"`
	// Links is never null.
	Links      []Link          `json:"links"`
	Status     string          `json:"status"`
	Parameters []ParameterView `json:"parameters"`
}

// View returns the stored fields in API form.
func (p *Part) View() PartView {
	v := PartView{
		MetaView: p.Meta.View(), Name: p.Name, Description: p.Description, CategoryID: p.CategoryID.Hex(),
		Unit: p.Unit, TrackingMode: p.TrackingMode, IsTemplate: p.IsTemplate,
		IsVirtual: p.IsVirtual, IsPurchaseable: p.IsPurchaseable, IsAssembly: p.IsAssembly, Status: p.Status,
		Images:            copyImages(p.Images),
		Links:             copyLinks(p.Links),
		Parameters:        make([]ParameterView, len(p.Parameters)),
		VariantParameters: make([]string, len(p.VariantParameters)),
	}
	for i, id := range p.VariantParameters {
		v.VariantParameters[i] = id.Hex()
	}
	if p.VariantOfID != nil {
		s := p.VariantOfID.Hex()
		v.VariantOfID = &s
	}
	for i, q := range p.Parameters {
		v.Parameters[i] = ParameterView{TemplateID: q.TemplateID.Hex(), Value: q.Value, Unit: q.Unit}
	}
	return v
}

// CurrentStatus and AssignStatus implement store.StatusDoc.
func (p *Part) CurrentStatus() string { return p.Status }
func (p *Part) AssignStatus(s string) { p.Status = s }

// AuditView implements store.Doc: the stored fields only, never the computed
// effective and missing parameters.
func (p *Part) AuditView() any { return p.View() }

// EffectiveParameter is one entry of the effective parameter list of a part.
type EffectiveParameter struct {
	TemplateID string  `json:"templateId"`
	Value      string  `json:"value"`
	Unit       *string `json:"unit"`
	// Source is "own" (the part's own value) or "template" (inherited from
	// its template part).
	Source string `json:"source"`
	// Required comes from the category's effective templates; templates
	// outside that set are never required.
	Required bool `json:"required"`
}

// Sources of an effective value.
const (
	SourceOwn      = "own"
	SourceTemplate = "template"
)

// MissingParameter names a required template without an effective value (see
// Effective).
type MissingParameter struct {
	TemplateID string `json:"templateId"`
}

// PartRead is the read model of a part: every stored field plus the computed
// effectiveParameters, missingParameters, effectiveImages and effectiveLinks.
type PartRead struct {
	PartView
	EffectiveParameters []EffectiveParameter `json:"effectiveParameters"`
	MissingParameters   []MissingParameter   `json:"missingParameters"`
	EffectiveImages     []EffectiveImage     `json:"effectiveImages"`
	EffectiveLinks      []EffectiveLink      `json:"effectiveLinks"`
}

// Page is one page of a part list.
type Page struct {
	Items      []PartListItem `json:"items"`
	NextCursor *string        `json:"nextCursor"`
}

// PartListItem is an item of a part list.
type PartListItem struct {
	PartRead
	// ManufacturerParts is nil, and left out, without include=manufacturerParts.
	ManufacturerParts []sourcing.ManufacturerPartSummary `json:"manufacturerParts,omitzero"`
	// VariantCounts is set on template parts with groupVariants=true only.
	VariantCounts *VariantCounts `json:"variantCounts,omitzero"`
}

// VariantCounts counts the variants of a template part in a grouped list.
type VariantCounts struct {
	Total    int `json:"total"`    // under the status filter
	Matching int `json:"matching"` // under all filters
}

// isNotFound reports whether err is a 404 API error.
func isNotFound(err error) bool {
	var e *apierr.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func sameID(a, b *bson.ObjectID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
