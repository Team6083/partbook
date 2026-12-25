package imports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

func isNotFound(err error) bool {
	var ae *apierr.Error
	return errors.As(err, &ae) && ae.Status == 404
}

// loadCurrent loads the object an update item names. found is false when the
// item got an error (not found, or the version given is stale): the services
// would report the same, but the pre-checks need the current object first and
// must not hide a version_conflict behind a duplicate.
func loadCurrent[T interface{ Common() *store.Meta }](r *runner, it *item, get func() (T, error)) (cur T, ok bool, fatal error) {
	cur, err := get()
	if err != nil {
		return cur, false, r.handle(it, err)
	}
	if v := cur.Common().Version; v != it.version {
		it.addAPI(apierr.VersionConflict(v), nil)
		return cur, false, nil
	}
	return cur, true, nil
}

// --- parameter templates ----------------------------------------------------

func (r *runner) template(ctx context.Context, it *item) error {
	if !it.isUpdate {
		p := it.payload.(*templateCreate)
		if dup, err := r.duplicate(ctx, it, store.ParameterTemplates, bson.D{{Key: "name", Value: p.Name}},
			"name", "a parameter template with this name already exists"); err != nil || dup {
			return err
		}
		t, err := r.s.cat.CreateTemplate(ctx, r.actor, p.TemplateCreate)
		if ferr := r.handle(it, err); ferr != nil || err != nil {
			return ferr
		}
		it.created(t.ID.Hex(), t.Version)
		return nil
	}
	p := it.payload.(*templateUpdate)
	cur, ok, err := loadCurrent(r, it, func() (*catalog.ParameterTemplate, error) { return r.s.cat.GetTemplate(ctx, it.id) })
	if err != nil || !ok {
		return err
	}
	if p.Name.HasValue() {
		if dup, err := r.duplicate(ctx, it, store.ParameterTemplates,
			bson.D{{Key: "name", Value: p.Name.Value}, notSelf(cur.ID)},
			"name", "a parameter template with this name already exists"); err != nil || dup {
			return err
		}
	}
	t, err := r.s.cat.UpdateTemplate(ctx, r.actor, it.id, it.version, p.TemplatePatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	it.updated(t.ID.Hex(), t.Version)
	return nil
}

// --- companies --------------------------------------------------------------

func (r *runner) company(ctx context.Context, it *item) error {
	if !it.isUpdate {
		p := it.payload.(*companyCreate)
		if dup, err := r.companyKeysTaken(ctx, it, bson.ObjectID{}, &p.Name, p.Aliases); err != nil || dup {
			return err
		}
		c, err := r.s.src.CreateCompany(ctx, r.actor, p.CompanyCreate)
		if ferr := r.handle(it, err); ferr != nil || err != nil {
			return ferr
		}
		it.created(c.ID.Hex(), c.Version)
		return nil
	}
	p := it.payload.(*companyUpdate)
	cur, ok, err := loadCurrent(r, it, func() (*sourcing.Company, error) { return r.s.src.GetCompany(ctx, it.id) })
	if err != nil || !ok {
		return err
	}
	var name *string
	if p.Name.HasValue() {
		name = &p.Name.Value
	}
	var aliases []string
	if p.Aliases.HasValue() {
		aliases = p.Aliases.Value
	}
	if dup, err := r.companyKeysTaken(ctx, it, cur.ID, name, aliases); err != nil || dup {
		return err
	}
	c, err := r.s.src.UpdateCompany(ctx, r.actor, it.id, it.version, p.CompanyPatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	it.updated(c.ID.Hex(), c.Version)
	return nil
}

// companyKeysTaken checks the name (when not nil) and the aliases against the
// name and aliases (nameKeys) of the other companies, with the collation of
// the unique index. The check runs in the import's transaction, so it also
// sees the companies written by earlier items of the batch. self is the
// company being updated (zero for a create).
func (r *runner) companyKeysTaken(ctx context.Context, it *item, self bson.ObjectID, name *string, aliases []string) (bool, error) {
	check := func(field, value string) (bool, error) {
		filter := bson.D{{Key: "nameKeys", Value: value}}
		if !self.IsZero() {
			filter = append(filter, notSelf(self))
		}
		return r.duplicate(ctx, it, store.Companies, filter, field,
			"a company with this name or alias already exists")
	}
	found := false
	if name != nil {
		dup, err := check("name", *name)
		if err != nil {
			return false, err
		}
		found = found || dup
	}
	for i, a := range aliases {
		dup, err := check(fmt.Sprintf("aliases[%d]", i), a)
		if err != nil {
			return false, err
		}
		found = found || dup
	}
	return found, nil
}

// --- categories -------------------------------------------------------------

// bindingInputs resolves the parameters of a category item and checks what
// SetBindings would check, before the category is written.
func (r *runner) bindingInputs(ctx context.Context, it *item, list []bindingItem) ([]catalog.BindingInput, error) {
	out := make([]catalog.BindingInput, 0, len(list))
	seen := map[string]bool{}
	for i, b := range list {
		idField := fmt.Sprintf("parameters[%d].templateId", i)
		refField := fmt.Sprintf("parameters[%d].templateRef", i)
		tid := r.resolve(it, idField, refField, b.TemplateID, b.TemplateRef, KindTemplates, true)
		if b.Required == nil {
			it.invalid(fmt.Sprintf("parameters[%d].required", i), "required must be true or false")
		}
		if b.TemplateID != nil && b.TemplateRef != nil || tid == "" && b.TemplateID == nil {
			continue
		}
		field := it.mapField(idField)
		if _, ok := catalog.ParseID(tid); !ok {
			it.invalid(field, "not a valid template id")
			continue
		}
		if seen[tid] {
			it.invalid(field, "template listed more than once")
			continue
		}
		seen[tid] = true
		if _, err := r.s.cat.GetTemplate(ctx, tid); err != nil {
			if !isNotFound(err) {
				return nil, err
			}
			it.invalid(field, "no such parameter template")
			continue
		}
		out = append(out, catalog.BindingInput{TemplateID: tid, Required: b.Required})
	}
	return out, nil
}

// setBindings replaces the category's own bindings (its version is the one
// the item's create or update produced) and returns the category's new
// version.
func (r *runner) setBindings(ctx context.Context, it *item, id string, version int, list []catalog.BindingInput) (int, error) {
	v := version
	view, err := r.s.cat.SetBindings(ctx, r.actor, id, version, catalog.BindingsPut{Version: &v, Parameters: &list})
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return version, ferr
	}
	return view.Version, nil
}

func (r *runner) category(ctx context.Context, it *item) error {
	if it.cycle {
		it.addErr(apierr.CodeInvalidParent, "parentRef", "parentRef forms a cycle with other categories of this import")
		return nil
	}
	if !it.isUpdate {
		return r.categoryCreate(ctx, it, it.payload.(*categoryCreate))
	}
	return r.categoryUpdate(ctx, it, it.payload.(*categoryUpdate))
}

func (r *runner) categoryCreate(ctx context.Context, it *item, p *categoryCreate) error {
	in := p.CategoryCreate
	if pid := r.resolve(it, "parentId", "parentRef", p.ParentID, p.ParentRef, KindCategories, false); p.ParentRef != nil {
		in.ParentID = &pid
	}
	var bindings []catalog.BindingInput
	if p.Parameters != nil {
		var err error
		if bindings, err = r.bindingInputs(ctx, it, *p.Parameters); err != nil {
			return err
		}
	}
	if it.failed {
		return nil
	}
	var parent any // nil: root
	if in.ParentID != nil {
		oid, ok := catalog.ParseID(*in.ParentID)
		if !ok { // the service reports the invalid id
			c, err := r.s.cat.CreateCategory(ctx, r.actor, in)
			return r.categoryCreated(ctx, it, p, c, err, bindings)
		}
		parent = oid
	}
	if dup, err := r.duplicate(ctx, it, store.Categories,
		bson.D{{Key: "parentId", Value: parent}, {Key: "name", Value: in.Name}},
		"name", "a category with this name already exists under the same parent"); err != nil || dup {
		return err
	}
	c, err := r.s.cat.CreateCategory(ctx, r.actor, in)
	return r.categoryCreated(ctx, it, p, c, err, bindings)
}

func (r *runner) categoryCreated(ctx context.Context, it *item, p *categoryCreate, c *catalog.Category, err error, bindings []catalog.BindingInput) error {
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	id, version := c.ID.Hex(), c.Version
	if p.Parameters != nil {
		var err error
		if version, err = r.setBindings(ctx, it, id, version, bindings); err != nil || it.failed {
			return err
		}
	}
	it.created(id, version)
	return nil
}

func (r *runner) categoryUpdate(ctx context.Context, it *item, p *categoryUpdate) error {
	r.resolveOptional(it, "parentId", "parentRef", &p.ParentID, p.ParentRef, KindCategories)
	var bindings []catalog.BindingInput
	if p.Parameters != nil {
		var err error
		if bindings, err = r.bindingInputs(ctx, it, *p.Parameters); err != nil {
			return err
		}
	}
	if it.failed {
		return nil
	}
	cur, ok, err := loadCurrent(r, it, func() (*catalog.Category, error) { return r.s.cat.GetCategory(ctx, it.id) })
	if err != nil || !ok {
		return err
	}
	if p.Name.HasValue() || p.ParentID.Set {
		name := cur.Name
		if p.Name.HasValue() {
			name = p.Name.Value
		}
		parent, ok := cur.ParentID, true
		if p.ParentID.Set {
			parent = nil
			if p.ParentID.HasValue() {
				var oid bson.ObjectID
				if oid, ok = catalog.ParseID(p.ParentID.Value); ok {
					parent = &oid
				}
			}
		}
		if ok { // otherwise the service reports the invalid id
			var pv any
			if parent != nil {
				pv = *parent
			}
			if dup, err := r.duplicate(ctx, it, store.Categories,
				bson.D{{Key: "parentId", Value: pv}, {Key: "name", Value: name}, notSelf(cur.ID)},
				"name", "a category with this name already exists under the same parent"); err != nil || dup {
				return err
			}
		}
	}
	c, err := r.s.cat.UpdateCategory(ctx, r.actor, it.id, it.version, p.CategoryPatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	version := c.Version
	if p.Parameters != nil {
		if version, err = r.setBindings(ctx, it, it.id, version, bindings); err != nil || it.failed {
			return err
		}
	}
	it.updated(it.id, version)
	return nil
}

// --- parts ------------------------------------------------------------------

// listIDs resolves the variantParameters of a part item to template ids. The
// service checks them, and its errors are reported on the field the entry used.
func (r *runner) listIDs(it *item, list []listItem) []string {
	out := make([]string, len(list))
	for i, l := range list {
		field := fmt.Sprintf("variantParameters[%d]", i)
		out[i] = r.resolve(it, field+".templateId", field+".templateRef", l.TemplateID, l.TemplateRef, KindTemplates, true)
		switch {
		case l.TemplateRef != nil:
			it.renames[field] = field + ".templateRef"
		case l.TemplateID != nil:
			it.renames[field] = field + ".templateId"
		}
	}
	return out
}

// listPatch is listIDs for the raw list of an update item.
func (r *runner) listPatch(it *item, raw json.RawMessage) optional.Optional[[]string] {
	if string(raw) == "null" {
		return optional.NullValue[[]string]() // the service refuses it
	}
	var list []listItem
	if errs := decodeStrict(raw, &list); errs != nil {
		for _, e := range errs {
			switch {
			case strings.HasPrefix(e.Field, "["):
				e.Field = "variantParameters" + e.Field
			case e.Field != "":
				e.Field = "variantParameters." + e.Field
			default:
				e.Field = "variantParameters"
			}
			it.errs = append(it.errs, e)
			it.failed = true
		}
		return optional.Optional[[]string]{}
	}
	return optional.Of(r.listIDs(it, list))
}

type paramSet struct {
	idx   int
	tid   string
	value string
	unit  *string
}

// paramSets resolves the parameters of a part item and checks them as
// the services would (template exists, value valid for it), reporting every
// problem under the field of the entry, before anything is written.
func (r *runner) paramSets(ctx context.Context, it *item, list []paramItem) ([]paramSet, error) {
	out := make([]paramSet, 0, len(list))
	seen := map[string]bool{}
	for i, pi := range list {
		idField := fmt.Sprintf("parameters[%d].templateId", i)
		refField := fmt.Sprintf("parameters[%d].templateRef", i)
		tid := r.resolve(it, idField, refField, pi.TemplateID, pi.TemplateRef, KindTemplates, true)
		if pi.Value == nil {
			it.invalid(fmt.Sprintf("parameters[%d].value", i), "the value is required")
		}
		if pi.TemplateID != nil && pi.TemplateRef != nil || tid == "" && pi.TemplateID == nil {
			continue
		}
		field := it.mapField(idField)
		if _, ok := catalog.ParseID(tid); !ok {
			it.invalid(field, "not a valid template id")
			continue
		}
		if seen[tid] {
			it.invalid(field, "template listed more than once")
			continue
		}
		seen[tid] = true
		t, err := r.s.cat.GetTemplate(ctx, tid)
		if err != nil {
			if !isNotFound(err) {
				return nil, err
			}
			it.invalid(field, "no such parameter template")
			continue
		}
		if pi.Value == nil {
			continue
		}
		if _, err := domain.CheckValue(t.Spec(), *pi.Value, pi.Unit); err != nil {
			var ae *apierr.Error
			if !errors.As(err, &ae) {
				return nil, err
			}
			errs := ToItemErrors(ae, it.mapField)
			for j := range errs {
				if errs[j].Field == "" {
					errs[j].Field = fmt.Sprintf("parameters[%d].value", i)
				}
			}
			it.errs = append(it.errs, errs...)
			it.failed = true
			continue
		}
		out = append(out, paramSet{i, tid, *pi.Value, pi.Unit})
	}
	return out, nil
}

func (r *runner) part(ctx context.Context, it *item) error {
	if !it.isUpdate {
		return r.partCreate(ctx, it, it.payload.(*partCreate))
	}
	return r.partUpdate(ctx, it, it.payload.(*partUpdate))
}

func (r *runner) partCreate(ctx context.Context, it *item, p *partCreate) error {
	in := p.PartCreate
	cat := r.resolve(it, "categoryId", "categoryRef", strPtr(p.CategoryID), p.CategoryRef, KindCategories, false)
	if p.CategoryRef != nil {
		in.CategoryID = cat
	}
	ref := p.VariantOfRef
	if p.VariantOfID == nil && r.badVariantRef(it, ref) {
		ref = nil
	}
	variant := r.resolve(it, "variantOfId", "variantOfRef", p.VariantOfID, ref, KindParts, false)
	if p.VariantOfRef != nil {
		in.VariantOfID = &variant
	}
	in.VariantParameters = nil
	if p.VariantParameters != nil {
		in.VariantParameters = r.listIDs(it, *p.VariantParameters)
	}
	in.Parameters = nil
	if p.Parameters != nil {
		sets, err := r.paramSets(ctx, it, *p.Parameters)
		if err != nil {
			return err
		}
		for _, s := range sets {
			in.Parameters = append(in.Parameters, parts.ParameterInput{TemplateID: s.tid, Value: s.value, Unit: s.unit})
		}
	}
	if it.failed {
		return nil
	}
	pr, err := r.s.parts.Create(ctx, r.actor, in)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	it.name, it.categoryID = pr.Name, pr.CategoryID
	it.created(pr.ID, pr.Version)
	return nil
}

func (r *runner) partUpdate(ctx context.Context, it *item, p *partUpdate) error {
	r.resolveOptional(it, "categoryId", "categoryRef", &p.CategoryID, p.CategoryRef, KindCategories)
	if p.VariantOfID.Set || !r.badVariantRef(it, p.VariantOfRef) {
		r.resolveOptional(it, "variantOfId", "variantOfRef", &p.VariantOfID, p.VariantOfRef, KindParts)
	}
	if p.VariantParameters != nil {
		p.PartPatch.VariantParameters = r.listPatch(it, p.VariantParameters)
	}
	var sets []paramSet
	if p.Parameters != nil {
		var err error
		if sets, err = r.paramSets(ctx, it, *p.Parameters); err != nil {
			return err
		}
	}
	if it.failed {
		return nil
	}
	pr, err := r.s.parts.Update(ctx, r.actor, it.id, it.version, p.PartPatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	version := pr.Version
	for _, s := range sets {
		v, value := version, s.value
		pr, err := r.s.parts.SetParameter(ctx, r.actor, it.id, s.tid, version, parts.ParameterPut{Version: &v, Value: &value, Unit: s.unit})
		if err != nil {
			var ae *apierr.Error
			if errors.As(err, &ae) && ae.Status < 500 && ae.Code != apierr.CodeDuplicate {
				it.addAPI(ae, func(f string) string {
					if f == "templateId" || f == "value" {
						return it.mapField(fmt.Sprintf("parameters[%d].%s", s.idx, f))
					}
					return it.mapField(f)
				})
				return nil
			}
			return r.handle(it, err)
		}
		version = pr.Version
	}
	it.updated(it.id, version)
	return nil
}

// --- manufacturer parts -----------------------------------------------------

func (r *runner) manufacturerPart(ctx context.Context, it *item) error {
	if !it.isUpdate {
		return r.mpCreate(ctx, it, it.payload.(*mpCreate))
	}
	return r.mpUpdate(ctx, it, it.payload.(*mpUpdate))
}

// partNotFound reports the 404 of a missing part (the part of a manufacturer
// or supplier part is named by partId or partRef) on that field.
func (r *runner) partNotFound(it *item, err error, field string) error {
	var ae *apierr.Error
	if errors.As(err, &ae) && ae.Status == 404 {
		it.errs = append(it.errs, ItemError{Code: ae.Code, Message: "no such part", Field: field})
		it.failed = true
		return nil
	}
	return r.handle(it, err)
}

func (r *runner) mpCreate(ctx context.Context, it *item, p *mpCreate) error {
	in := p.ManufacturerPartCreate
	partID := r.resolve(it, "partId", "partRef", p.PartID, p.PartRef, KindParts, true)
	company := r.resolve(it, "companyId", "companyRef", strPtr(in.CompanyID), p.CompanyRef, KindCompanies, false)
	if p.CompanyRef != nil {
		in.CompanyID = company
	}
	if it.failed {
		return nil
	}
	if cid, ok := catalog.ParseID(in.CompanyID); ok {
		if dup, err := r.duplicate(ctx, it, store.ManufacturerParts, bson.D{
			{Key: "companyId", Value: cid}, {Key: "mpn", Value: in.MPN}, {Key: "status", Value: store.StatusActive}},
			"mpn", "an active manufacturer part of this company with this mpn already exists"); err != nil || dup {
			return err
		}
	}
	m, err := r.s.src.CreateManufacturerPart(ctx, r.actor, partID, in)
	if err != nil {
		return r.partNotFound(it, err, partField(it))
	}
	it.created(m.ID.Hex(), m.Version)
	return nil
}

func (r *runner) mpUpdate(ctx context.Context, it *item, p *mpUpdate) error {
	r.resolveOptional(it, "companyId", "companyRef", &p.CompanyID, p.CompanyRef, KindCompanies)
	if it.failed {
		return nil
	}
	cur, ok, err := loadCurrent(r, it, func() (*sourcing.ManufacturerPart, error) { return r.s.src.GetManufacturerPart(ctx, it.id) })
	if err != nil || !ok {
		return err
	}
	if cur.Status == store.StatusActive && (p.MPN.HasValue() || p.CompanyID.HasValue()) {
		company, mpn, ok := cur.CompanyID, cur.MPN, true
		if p.MPN.HasValue() {
			mpn = p.MPN.Value
		}
		if p.CompanyID.HasValue() {
			company, ok = catalog.ParseID(p.CompanyID.Value)
		}
		if ok {
			if dup, err := r.duplicate(ctx, it, store.ManufacturerParts, bson.D{
				{Key: "companyId", Value: company}, {Key: "mpn", Value: mpn},
				{Key: "status", Value: store.StatusActive}, notSelf(cur.ID)},
				"mpn", "an active manufacturer part of this company with this mpn already exists"); err != nil || dup {
				return err
			}
		}
	}
	m, err := r.s.src.UpdateManufacturerPart(ctx, r.actor, it.id, it.version, p.ManufacturerPartPatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	it.updated(m.ID.Hex(), m.Version)
	return nil
}

// --- supplier parts ---------------------------------------------------------

func (r *runner) supplierPart(ctx context.Context, it *item) error {
	if !it.isUpdate {
		return r.spCreate(ctx, it, it.payload.(*spCreate))
	}
	return r.spUpdate(ctx, it, it.payload.(*spUpdate))
}

func (r *runner) spCreate(ctx context.Context, it *item, p *spCreate) error {
	in := p.SupplierPartCreate
	partID := r.resolve(it, "partId", "partRef", p.PartID, p.PartRef, KindParts, true)
	company := r.resolve(it, "companyId", "companyRef", strPtr(in.CompanyID), p.CompanyRef, KindCompanies, false)
	if p.CompanyRef != nil {
		in.CompanyID = company
	}
	mp := r.resolve(it, "manufacturerPartId", "manufacturerPartRef", in.ManufacturerPartID, p.ManufacturerPartRef, KindMPs, false)
	if p.ManufacturerPartRef != nil {
		in.ManufacturerPartID = &mp
	}
	if it.failed {
		return nil
	}
	if cid, ok := catalog.ParseID(in.CompanyID); ok && in.SKU != nil {
		if dup, err := r.duplicate(ctx, it, store.SupplierParts, bson.D{
			{Key: "companyId", Value: cid}, {Key: "sku", Value: *in.SKU}, {Key: "status", Value: store.StatusActive}},
			"sku", "an active supplier part of this company with this sku already exists"); err != nil || dup {
			return err
		}
	}
	sp, err := r.s.src.CreateSupplierPart(ctx, r.actor, partID, in)
	if err != nil {
		return r.partNotFound(it, err, partField(it))
	}
	it.created(sp.ID.Hex(), sp.Version)
	return nil
}

func partField(it *item) string { return it.mapField("partId") }

func (r *runner) spUpdate(ctx context.Context, it *item, p *spUpdate) error {
	r.resolveOptional(it, "companyId", "companyRef", &p.CompanyID, p.CompanyRef, KindCompanies)
	r.resolveOptional(it, "manufacturerPartId", "manufacturerPartRef", &p.ManufacturerPartID, p.ManufacturerPartRef, KindMPs)
	if it.failed {
		return nil
	}
	cur, ok, err := loadCurrent(r, it, func() (*sourcing.SupplierPart, error) { return r.s.src.GetSupplierPart(ctx, it.id) })
	if err != nil || !ok {
		return err
	}
	if cur.Status == store.StatusActive && (p.SKU.Set || p.CompanyID.HasValue()) {
		company, sku, ok := cur.CompanyID, cur.SKU, true
		if p.SKU.Set {
			sku = nil
			if p.SKU.HasValue() {
				v := p.SKU.Value
				sku = &v
			}
		}
		if p.CompanyID.HasValue() {
			company, ok = catalog.ParseID(p.CompanyID.Value)
		}
		if ok && sku != nil {
			if dup, err := r.duplicate(ctx, it, store.SupplierParts, bson.D{
				{Key: "companyId", Value: company}, {Key: "sku", Value: *sku},
				{Key: "status", Value: store.StatusActive}, notSelf(cur.ID)},
				"sku", "an active supplier part of this company with this sku already exists"); err != nil || dup {
				return err
			}
		}
	}
	sp, err := r.s.src.UpdateSupplierPart(ctx, r.actor, it.id, it.version, p.SupplierPartPatch)
	if ferr := r.handle(it, err); ferr != nil || err != nil {
		return ferr
	}
	it.updated(sp.ID.Hex(), sp.Version)
	return nil
}
