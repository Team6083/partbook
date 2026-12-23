package external

// State is the complete desired state of one external source. Every reference
// is the key of a record in the same State. An omitted field has its default
// or is empty; it does not mean "leave unchanged".
type State struct {
	Categories         []Category          `json:"categories"`
	ParameterTemplates []ParameterTemplate `json:"parameterTemplates"`
	Companies          []Company           `json:"companies"`
	Parts              []Part              `json:"parts"`
}

// Count is the number of records of all types, nested ones included.
func (s *State) Count() int {
	n := len(s.Categories) + len(s.ParameterTemplates) + len(s.Companies) + len(s.Parts)
	for _, p := range s.Parts {
		n += len(p.ManufacturerParts) + len(p.SupplierParts)
	}
	return n
}

// Category is one category with its own parameter bindings.
type Category struct {
	Key         string              `json:"key"`
	Path        string              `json:"path"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Parent      *string             `json:"parent"`
	Parameters  []CategoryParameter `json:"parameters"`
}

// CategoryParameter binds a parameter template to a category.
type CategoryParameter struct {
	Template string `json:"template"`
	Required *bool  `json:"required"`
}

// ParameterTemplate is one parameter template.
type ParameterTemplate struct {
	Key         string   `json:"key"`
	Path        string   `json:"path"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Unit        *string  `json:"unit"`
	Choices     []string `json:"choices"`
}

// Company is one company.
type Company struct {
	Key             string   `json:"key"`
	Path            string   `json:"path"`
	Name            string   `json:"name"`
	Website         *string  `json:"website"`
	Description     string   `json:"description"`
	IsManufacturer  bool     `json:"isManufacturer"`
	IsSupplier      bool     `json:"isSupplier"`
	Aliases         []string `json:"aliases"`
	DefaultCurrency *string  `json:"defaultCurrency"`
}

// Part is one part with its parameter values, manufacturer parts and supplier
// parts. The absent flags and trackingMode take the defaults of a new part.
type Part struct {
	Key               string             `json:"key"`
	Path              string             `json:"path"`
	Name              string             `json:"name"`
	Description       string             `json:"description"`
	Category          string             `json:"category"`
	Unit              *string            `json:"unit"`
	TrackingMode      *string            `json:"trackingMode"`
	IsTemplate        *bool              `json:"isTemplate"`
	VariantOf         *string            `json:"variantOf"`
	IsVirtual         *bool              `json:"isVirtual"`
	IsPurchaseable    *bool              `json:"isPurchaseable"`
	IsAssembly        *bool              `json:"isAssembly"`
	Parameters        []ParameterValue   `json:"parameters"`
	ManufacturerParts []ManufacturerPart `json:"manufacturerParts,omitempty"`
	SupplierParts     []SupplierPart     `json:"supplierParts,omitempty"`
}

// ParameterValue is a part's own value for a parameter template.
type ParameterValue struct {
	Template string  `json:"template"`
	Value    string  `json:"value"`
	Unit     *string `json:"unit"`
}

// ManufacturerPart is a manufacturer part of the part it is nested in, whose
// path it takes.
type ManufacturerPart struct {
	Key         string  `json:"key"`
	Company     string  `json:"company"`
	MPN         string  `json:"mpn"`
	URL         *string `json:"url"`
	Description string  `json:"description"`
}

// SupplierPart is a supplier part of the part it is nested in, whose path it
// takes. ManufacturerPart is a manufacturer part of the same part.
type SupplierPart struct {
	Key              string  `json:"key"`
	Company          string  `json:"company"`
	ManufacturerPart *string `json:"manufacturerPart"`
	SKU              *string `json:"sku"`
	URL              *string `json:"url"`
	PackQuantity     *string `json:"packQuantity"`
	PackUnit         *string `json:"packUnit"`
	Description      string  `json:"description"`
}
