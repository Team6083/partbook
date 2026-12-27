package external

import (
	"cmp"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// manufacturerRecord and supplierRecord add the path, which in the input is
// the path of the part they are nested in.
type manufacturerRecord struct {
	ManufacturerPart
	Path string `json:"path"`
}

type supplierRecord struct {
	SupplierPart
	Path string `json:"path"`
}

// keyNames maps ids to the keys of the records.
type keyNames map[bson.ObjectID]string

// name is the key of id, or the id itself when it has none.
func (n keyNames) name(id bson.ObjectID) string {
	if k, ok := n[id]; ok {
		return k
	}
	return id.Hex()
}

func (n keyNames) optional(id *bson.ObjectID) *string {
	if id == nil {
		return nil
	}
	s := n.name(*id)
	return &s
}

// record turns a managed document back into its input record. bindings are
// the own binding rows of a category. A part's record does not nest its
// manufacturer parts and supplier parts: they are records of their own.
func (n keyNames) record(doc store.Doc, bindings []catalog.CategoryParameter) any {
	by := doc.Common().ManagedBy
	switch d := doc.(type) {
	case *catalog.Category:
		r := Category{
			Key: by.Key, Path: by.Path, Name: d.Name, Description: d.Description,
			Parent: n.optional(d.ParentID), Parameters: []CategoryParameter{},
		}
		for _, b := range bindings {
			required := b.Required
			r.Parameters = append(r.Parameters, CategoryParameter{Template: n.name(b.TemplateID), Required: &required})
		}
		slices.SortFunc(r.Parameters, func(a, b CategoryParameter) int { return cmp.Compare(a.Template, b.Template) })
		return r
	case *catalog.ParameterTemplate:
		v := d.View()
		return ParameterTemplate{
			Key: by.Key, Path: by.Path, Name: d.Name, Description: d.Description, Type: d.Type,
			Unit: d.Unit, Choices: v.Choices,
		}
	case *sourcing.Company:
		v := d.View()
		return Company{
			Key: by.Key, Path: by.Path, Name: d.Name, Website: d.Website, Description: d.Description,
			IsManufacturer: d.IsManufacturer, IsSupplier: d.IsSupplier,
			Aliases: v.Aliases, DefaultCurrency: d.DefaultCurrency,
		}
	case *parts.Part:
		r := Part{
			Key: by.Key, Path: by.Path, Name: d.Name, Description: d.Description, Category: n.name(d.CategoryID),
			Unit: d.Unit, TrackingMode: &d.TrackingMode, IsTemplate: &d.IsTemplate, VariantOf: n.optional(d.VariantOfID),
			IsVirtual: &d.IsVirtual, IsPurchaseable: &d.IsPurchaseable, IsAssembly: &d.IsAssembly,
			Parameters: []ParameterValue{},
		}
		for _, id := range d.VariantParameters {
			r.VariantParameters = append(r.VariantParameters, n.name(id))
		}
		for _, im := range d.Images {
			r.Images = append(r.Images, Image{URL: im.URL, Alt: im.Alt})
		}
		for _, p := range d.Parameters {
			r.Parameters = append(r.Parameters, ParameterValue{Template: n.name(p.TemplateID), Value: p.Value, Unit: p.Unit})
		}
		slices.SortFunc(r.Parameters, func(a, b ParameterValue) int { return cmp.Compare(a.Template, b.Template) })
		return r
	case *sourcing.ManufacturerPart:
		return manufacturerRecord{Path: by.Path, ManufacturerPart: ManufacturerPart{
			Key: by.Key, Company: n.name(d.CompanyID), MPN: d.MPN, URL: d.URL, Description: d.Description,
		}}
	case *sourcing.SupplierPart:
		return supplierRecord{Path: by.Path, SupplierPart: SupplierPart{
			Key: by.Key, Company: n.name(d.CompanyID), ManufacturerPart: n.optional(d.ManufacturerPartID),
			SKU: d.SKU, URL: d.URL, GTIN: d.GTIN, PackQuantity: &d.PackQuantity, PackUnit: d.PackUnit, Description: d.Description,
		}}
	}
	return nil
}
