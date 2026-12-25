package imports

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
)

// An item is the body of the matching POST (create item, no id) or PATCH
// (update item, with id and version) plus the import's own fields: ref (create
// items only), id and version (update items) and xxxRef next to every xxxId
// that can name another object. The service structs are embedded, so the
// accepted fields stay the same as the single-object endpoints; unknown
// fields (status, ...) are errors of the item.

type header struct {
	ref     *string
	id      string
	version *int
}

type payload interface{ hdr() header }

// bindingItem is one entry of a category item's parameters.
type bindingItem struct {
	TemplateID  *string `json:"templateId"`
	TemplateRef *string `json:"templateRef"`
	Required    *bool   `json:"required"`
}

// paramItem is one entry of a part item's parameters.
type paramItem struct {
	TemplateID  *string `json:"templateId"`
	TemplateRef *string `json:"templateRef"`
	Value       *string `json:"value"`
	Unit        *string `json:"unit"`
}

// listItem is one entry of a part item's variantParameters.
type listItem struct {
	TemplateID  *string `json:"templateId"`
	TemplateRef *string `json:"templateRef"`
}

type categoryCreate struct {
	Ref *string `json:"ref"`
	catalog.CategoryCreate
	ParentRef  *string        `json:"parentRef"`
	Parameters *[]bindingItem `json:"parameters"`
}

func (p *categoryCreate) hdr() header { return header{ref: p.Ref} }

type categoryUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	catalog.CategoryPatch
	ParentRef  *string        `json:"parentRef"`
	Parameters *[]bindingItem `json:"parameters"`
}

func (p *categoryUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

type templateCreate struct {
	Ref *string `json:"ref"`
	catalog.TemplateCreate
}

func (p *templateCreate) hdr() header { return header{ref: p.Ref} }

type templateUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	catalog.TemplatePatch
}

func (p *templateUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

type companyCreate struct {
	Ref *string `json:"ref"`
	sourcing.CompanyCreate
}

func (p *companyCreate) hdr() header { return header{ref: p.Ref} }

type companyUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	sourcing.CompanyPatch
}

func (p *companyUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

type partCreate struct {
	Ref *string `json:"ref"`
	parts.PartCreate
	CategoryRef  *string      `json:"categoryRef"`
	VariantOfRef *string      `json:"variantOfRef"`
	Parameters   *[]paramItem `json:"parameters"` // shadows PartCreate.Parameters
	// VariantParameters shadows PartCreate.VariantParameters.
	VariantParameters *[]listItem `json:"variantParameters"`
}

func (p *partCreate) hdr() header { return header{ref: p.Ref} }

type partUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	parts.PartPatch
	CategoryRef  *string      `json:"categoryRef"`
	VariantOfRef *string      `json:"variantOfRef"`
	Parameters   *[]paramItem `json:"parameters"`
	// VariantParameters shadows PartPatch.VariantParameters. It is decoded
	// later: optional.Optional would ignore unknown fields of the entries.
	VariantParameters json.RawMessage `json:"variantParameters"`
}

func (p *partUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

type mpCreate struct {
	Ref     *string `json:"ref"`
	PartID  *string `json:"partId"`
	PartRef *string `json:"partRef"`
	sourcing.ManufacturerPartCreate
	CompanyRef *string `json:"companyRef"`
}

func (p *mpCreate) hdr() header { return header{ref: p.Ref} }

type mpUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	sourcing.ManufacturerPartPatch
	CompanyRef *string `json:"companyRef"`
}

func (p *mpUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

type spCreate struct {
	Ref     *string `json:"ref"`
	PartID  *string `json:"partId"`
	PartRef *string `json:"partRef"`
	sourcing.SupplierPartCreate
	CompanyRef          *string `json:"companyRef"`
	ManufacturerPartRef *string `json:"manufacturerPartRef"`
}

func (p *spCreate) hdr() header { return header{ref: p.Ref} }

type spUpdate struct {
	ID  string  `json:"id"`
	Ref *string `json:"ref"`
	sourcing.SupplierPartPatch
	CompanyRef          *string `json:"companyRef"`
	ManufacturerPartRef *string `json:"manufacturerPartRef"`
}

func (p *spUpdate) hdr() header { return header{ref: p.Ref, id: p.ID, version: p.Version} }

// kindSpec makes the payload structs of a kind.
type kindSpec struct {
	create, update func() payload
}

var specs = map[string]kindSpec{
	KindCategories: {func() payload { return &categoryCreate{} }, func() payload { return &categoryUpdate{} }},
	KindTemplates:  {func() payload { return &templateCreate{} }, func() payload { return &templateUpdate{} }},
	KindCompanies:  {func() payload { return &companyCreate{} }, func() payload { return &companyUpdate{} }},
	KindParts:      {func() payload { return &partCreate{} }, func() payload { return &partUpdate{} }},
	KindMPs:        {func() payload { return &mpCreate{} }, func() payload { return &mpUpdate{} }},
	KindSPs:        {func() payload { return &spCreate{} }, func() payload { return &spUpdate{} }},
}

// parseItem decodes one raw item. Problems become errors of the item; the
// item is then marked failed and never runs.
func parseItem(kind string, index int, raw json.RawMessage) (it *item, probeRef string) {
	it = newItem(kind, index)
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		it.invalid("", "each item must be a JSON object")
		return it, ""
	}
	var probe struct {
		ID      json.RawMessage `json:"id"`
		Ref     *string         `json:"ref"`
		Version json.RawMessage `json:"version"`
	}
	_ = json.Unmarshal(raw, &probe) // lenient: only to learn the shape
	it.isUpdate = probe.ID != nil
	if it.isUpdate {
		it.action = ActionUpdate
	} else if probe.Ref != nil {
		probeRef = *probe.Ref
	}
	spec := specs[kind]
	p := spec.create()
	if it.isUpdate {
		p = spec.update()
	}
	it.payload = p
	if errs := decodeStrict(raw, p); errs != nil {
		it.errs = append(it.errs, errs...)
		it.failed = true
		it.undecoded = true
		if it.isUpdate {
			// Keep the id in the report and the version for the version check.
			var id string
			if json.Unmarshal(probe.ID, &id) == nil {
				it.id = id
			}
			switch raw := bytes.TrimSpace(probe.Version); {
			case len(raw) == 0 || string(raw) == "null":
				it.addErr(apierr.CodeIfMatchRequired, "version", "version is required on update items")
			default:
				var v int
				switch {
				case json.Unmarshal(raw, &v) != nil:
					it.invalid("version", "must be an integer >= 1")
				case v < 1:
					it.outOfRange("version", "must be an integer >= 1")
				default:
					it.version = v
				}
			}
		}
		return it, probeRef
	}
	h := p.hdr()
	if it.isUpdate {
		if h.ref != nil {
			it.invalid("ref", "ref is only allowed on create items; an update item names its object by id")
		}
		if h.id == "" {
			it.invalid("id", "id must be a non-empty string")
		} else {
			it.id = h.id
		}
		switch {
		case h.version == nil:
			it.addErr(apierr.CodeIfMatchRequired, "version", "version is required on update items")
		case *h.version < 1:
			it.outOfRange("version", "must be an integer >= 1")
		default:
			it.version = *h.version
		}
	} else if h.ref != nil && *h.ref == "" {
		it.invalid("ref", "ref must not be empty")
	}
	return it, probeRef
}

// decodeStrict decodes raw into v and rejects unknown fields, reporting the
// problems as item errors: one per unknown field.
func decodeStrict(raw json.RawMessage, v any) []ItemError {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		return nil
	}
	const code = apierr.CodeInvalidRequest
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		field := jsonPath(te.Field)
		return []ItemError{{Code: code, Field: field, Message: fmt.Sprintf("must be %s", typeName(te.Type.String()))}}
	}
	if paths, ok := httpx.UnknownFields(err, raw, v); ok {
		out := make([]ItemError, len(paths))
		for i, p := range paths {
			out[i] = ItemError{Code: code, Field: p, Message: "unknown field " + strconv.Quote(p) + " for this kind of item",
				Details: map[string]any{"fieldCode": domain.FieldUnknown}}
		}
		return out
	}
	return []ItemError{{Code: code, Message: "malformed item: " + err.Error()}}
}

func typeName(goType string) string {
	switch {
	case strings.HasPrefix(goType, "int"), strings.HasPrefix(goType, "uint"), strings.HasPrefix(goType, "float"):
		return "a number"
	case goType == "string":
		return "a string"
	case goType == "bool":
		return "true or false"
	case strings.HasPrefix(goType, "[]"):
		return "an array"
	}
	return "of another type"
}

// jsonPath turns the field path of a json.UnmarshalTypeError into the JSON
// path the item used: the path names the Go struct of an embedded service
// input (PartCreate.isTemplate), whose segments start with an upper case
// letter; JSON names of items are camelCase.
func jsonPath(path string) string {
	var keep []string
	for _, seg := range strings.Split(path, ".") {
		if seg != "" && seg[0] >= 'A' && seg[0] <= 'Z' {
			continue
		}
		keep = append(keep, seg)
	}
	return strings.Join(keep, ".")
}
