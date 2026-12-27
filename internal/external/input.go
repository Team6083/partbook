package external

// State is the complete desired state of one external source. Every reference
// is the key of a record in the same State. An omitted field has its default
// or is empty; it does not mean "leave unchanged".
type State struct {
	Categories         []Category          `json:"categories" yaml:"categories,omitempty"`
	ParameterTemplates []ParameterTemplate `json:"parameterTemplates" yaml:"parameterTemplates,omitempty"`
	Companies          []Company           `json:"companies" yaml:"companies,omitempty"`
	Parts              []Part              `json:"parts" yaml:"parts,omitempty"`
}

// Count is the number of records of all types, nested ones included.
func (s *State) Count() int {
	n := len(s.Categories) + len(s.ParameterTemplates) + len(s.Companies) + len(s.Parts)
	for _, p := range s.Parts {
		n += len(p.ManufacturerParts) + len(p.SupplierParts)
	}
	return n
}

// Adopt names an existing object that the record takes over instead of
// creating one: its id, and the version it had when the record was written.
// Once the source manages the object, naming its id has no effect.
type Adopt struct {
	ID      string `json:"id" yaml:"id,omitempty"`
	Version int    `json:"version" yaml:"version,omitempty"`
}

// Category is one category with its own parameter bindings.
type Category struct {
	Key         string              `json:"key" yaml:"key,omitempty"`
	Adopt       *Adopt              `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Path        string              `json:"path" yaml:"-"`
	Name        string              `json:"name" yaml:"name,omitempty"`
	Description string              `json:"description" yaml:"description,omitempty"`
	Parent      *string             `json:"parent" yaml:"parent,omitempty"`
	Parameters  []CategoryParameter `json:"parameters" yaml:"parameters,omitempty"`
}

// CategoryParameter binds a parameter template to a category.
type CategoryParameter struct {
	Template string `json:"template" yaml:"template,omitempty"`
	Required *bool  `json:"required" yaml:"required,omitempty"`
}

// ParameterTemplate is one parameter template.
type ParameterTemplate struct {
	Key         string   `json:"key" yaml:"key,omitempty"`
	Adopt       *Adopt   `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Path        string   `json:"path" yaml:"-"`
	Name        string   `json:"name" yaml:"name,omitempty"`
	Description string   `json:"description" yaml:"description,omitempty"`
	Type        string   `json:"type" yaml:"type,omitempty"`
	Unit        *string  `json:"unit" yaml:"unit,omitempty"`
	Choices     []string `json:"choices" yaml:"choices,omitempty"`
}

// Company is one company.
type Company struct {
	Key             string   `json:"key" yaml:"key,omitempty"`
	Adopt           *Adopt   `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Path            string   `json:"path" yaml:"-"`
	Name            string   `json:"name" yaml:"name,omitempty"`
	Website         *string  `json:"website" yaml:"website,omitempty"`
	Description     string   `json:"description" yaml:"description,omitempty"`
	IsManufacturer  bool     `json:"isManufacturer" yaml:"isManufacturer,omitempty"`
	IsSupplier      bool     `json:"isSupplier" yaml:"isSupplier,omitempty"`
	Aliases         []string `json:"aliases" yaml:"aliases,omitempty"`
	DefaultCurrency *string  `json:"defaultCurrency" yaml:"defaultCurrency,omitempty"`
}

// Part is one part with its parameter values, manufacturer parts and supplier
// parts. The absent flags and trackingMode take the defaults of a new part.
type Part struct {
	Key          string  `json:"key" yaml:"key,omitempty"`
	Adopt        *Adopt  `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Path         string  `json:"path" yaml:"-"`
	Name         string  `json:"name" yaml:"name,omitempty"`
	Description  string  `json:"description" yaml:"description,omitempty"`
	Category     string  `json:"category" yaml:"category,omitempty"`
	Unit         *string `json:"unit" yaml:"unit,omitempty"`
	TrackingMode *string `json:"trackingMode" yaml:"trackingMode,omitempty"`
	IsTemplate   *bool   `json:"isTemplate" yaml:"isTemplate,omitempty"`
	VariantOf    *string `json:"variantOf" yaml:"variantOf,omitempty"`
	// VariantParameters are parameter template keys. Left out when empty:
	// servers without the field reject it.
	VariantParameters []string `json:"variantParameters,omitempty" yaml:"variantParameters,omitempty"`
	IsVirtual         *bool    `json:"isVirtual" yaml:"isVirtual,omitempty"`
	IsPurchaseable    *bool    `json:"isPurchaseable" yaml:"isPurchaseable,omitempty"`
	IsAssembly        *bool    `json:"isAssembly" yaml:"isAssembly,omitempty"`
	// Images are left out when empty: servers without the field reject it.
	Images            []Image            `json:"images,omitempty" yaml:"images,omitempty"`
	Parameters        []ParameterValue   `json:"parameters" yaml:"parameters,omitempty"`
	ManufacturerParts []ManufacturerPart `json:"manufacturerParts,omitempty" yaml:"manufacturerParts,omitempty"`
	SupplierParts     []SupplierPart     `json:"supplierParts,omitempty" yaml:"supplierParts,omitempty"`
}

// Image is an image of a part. A file may give the path of an image in its
// repository instead of the URL; partbook-sync makes the URL of it, and the
// state has URLs only.
type Image struct {
	Path string  `json:"-" yaml:"path,omitempty"`
	URL  string  `json:"url" yaml:"url,omitempty"`
	Alt  *string `json:"alt" yaml:"alt,omitempty"`
}

// ParameterValue is a part's own value for a parameter template.
type ParameterValue struct {
	Template string  `json:"template" yaml:"template,omitempty"`
	Value    string  `json:"value" yaml:"value,omitempty"`
	Unit     *string `json:"unit" yaml:"unit,omitempty"`
}

// ManufacturerPart is a manufacturer part of the part it is nested in, whose
// path it takes.
type ManufacturerPart struct {
	Key         string  `json:"key" yaml:"key,omitempty"`
	Adopt       *Adopt  `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Company     string  `json:"company" yaml:"company,omitempty"`
	MPN         string  `json:"mpn" yaml:"mpn,omitempty"`
	URL         *string `json:"url" yaml:"url,omitempty"`
	Description string  `json:"description" yaml:"description,omitempty"`
}

// SupplierPart is a supplier part of the part it is nested in, whose path it
// takes. ManufacturerPart is a manufacturer part of the same part.
type SupplierPart struct {
	Key              string  `json:"key" yaml:"key,omitempty"`
	Adopt            *Adopt  `json:"adopt,omitempty" yaml:"adopt,omitempty"`
	Company          string  `json:"company" yaml:"company,omitempty"`
	ManufacturerPart *string `json:"manufacturerPart" yaml:"manufacturerPart,omitempty"`
	SKU              *string `json:"sku" yaml:"sku,omitempty"`
	URL              *string `json:"url" yaml:"url,omitempty"`
	GTIN             *string `json:"gtin,omitempty" yaml:"gtin,omitempty"` // left out when nil: servers without the field reject it
	PackQuantity     *string `json:"packQuantity" yaml:"packQuantity,omitempty"`
	PackUnit         *string `json:"packUnit" yaml:"packUnit,omitempty"`
	Description      string  `json:"description" yaml:"description,omitempty"`
}
