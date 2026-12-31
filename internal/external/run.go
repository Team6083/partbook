package external

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// object is one record of a run: a desired one, or a stored one to remove.
type object struct {
	kind, key, path string
	id              bson.ObjectID
	action          string
	changes         []store.Change
	errs            []imports.ItemError
	// adopting marks a record that takes over an object partbook manages,
	// successfully or not; adopted that it has that object's id.
	adopting, adopted bool
	// truncated marks a record with a list over its limit. Its document is not
	// what was sent, so the report has no changes for it.
	truncated bool
}

// rewrites reports whether the run changes a stored document in place.
func (o *object) rewrites() bool { return o.action == store.ActionUpdate || o.action == ActionAdopt }

// inputNames renames the fields the services report to those of the input.
var inputNames = strings.NewReplacer(
	"categoryId", "category", "parentId", "parent", "variantOfId", "variantOf",
	"companyId", "company", "manufacturerPartId", "manufacturerPart", "templateId", "template",
)

// fail records err, which must be an API error, on the object; nil is ignored.
// field, when given, names the input field the error is about.
func (o *object) fail(err error, field ...string) {
	if err == nil {
		return
	}
	errs := imports.ToItemErrors(apierr.From(err), inputNames.Replace)
	if len(field) > 0 {
		for i := range errs {
			errs[i].Field = field[0]
		}
	}
	o.errs = append(o.errs, errs...)
}

func (o *object) invalid(field, code, message string) {
	var f domain.FieldErrors
	f.Add(field, code, message)
	o.fail(f.Err())
}

// The desired (or removed) records by type. old is the stored document, nil
// for a new one; doc the final one, nil for a delete.
type (
	categoryObj struct {
		*object
		old, doc      *catalog.Category
		parent        *categoryObj
		oldRows, rows []catalog.CategoryParameter
	}
	templateObj struct {
		*object
		old, doc *catalog.ParameterTemplate
		badSpec  bool // values cannot be checked against it
	}
	companyObj struct {
		*object
		old, doc *sourcing.Company
	}
	partObj struct {
		*object
		old, doc *parts.Part
		specs    []parts.ParameterSpec
		badUnit  bool
		noCat    bool // the category is not in the state
	}
	mpObj struct {
		*object
		old, doc *sourcing.ManufacturerPart
	}
	spObj struct {
		*object
		old, doc *sourcing.SupplierPart
	}
)

// run is the state of one attempt.
type run struct {
	st     *store.Store
	actor  store.Actor
	source string
	stored stored

	objects []*object

	// Records of the state, then the removed ones.
	categories []*categoryObj
	templates  []*templateObj
	companies  []*companyObj
	parts      []*partObj
	mps        []*mpObj
	sps        []*spObj

	removedCategories []*categoryObj
	removedTemplates  []*templateObj
	removedCompanies  []*companyObj

	ids     map[string]map[string]bson.ObjectID // kind, key
	used    map[string]bool                     // keys of the state
	mpParts map[bson.ObjectID]bson.ObjectID     // manufacturer part: its part
	desired map[bson.ObjectID]bool
	removed map[bson.ObjectID]bool
	names   keyNames

	// candidates are the documents, by kind and id, that the state may adopt:
	// those named by a record whose key is new.
	candidates map[string]map[bson.ObjectID]store.Doc
	claimed    map[bson.ObjectID]bool // ids of the adopt fields

	// ancestors are the silent rewrites of ancestorIds.
	ancestors map[bson.ObjectID][]bson.ObjectID

	folder *folder
}

func newRun(st *store.Store, actor store.Actor, source string) *run {
	r := &run{
		st: st, actor: actor, source: source,
		ids: map[string]map[string]bson.ObjectID{}, used: map[string]bool{}, mpParts: map[bson.ObjectID]bson.ObjectID{},
		desired: map[bson.ObjectID]bool{}, removed: map[bson.ObjectID]bool{},
		names: keyNames{}, ancestors: map[bson.ObjectID][]bson.ObjectID{},
		candidates: map[string]map[bson.ObjectID]store.Doc{}, claimed: map[bson.ObjectID]bool{},
		folder: newFolder(),
	}
	for kind := range kindRank {
		r.ids[kind] = map[string]bson.ObjectID{}
	}
	return r
}

func (r *run) failed() bool {
	return slices.ContainsFunc(r.objects, func(o *object) bool { return len(o.errs) > 0 })
}

// execute validates state against the stored data and, when it has no errors,
// writes it. changed reports whether anything was written.
func (r *run) execute(ctx context.Context, state State) (changed bool, err error) {
	if err := r.load(ctx, state); err != nil {
		return false, err
	}
	if err := r.build(ctx, state); err != nil {
		return false, err
	}
	if err := r.checkState(ctx); err != nil {
		return false, err
	}
	r.planRemovals()
	if err := r.checkRemovals(ctx); err != nil {
		return false, err
	}
	if err := r.checkOutside(ctx); err != nil {
		return false, err
	}
	if err := r.plan(); err != nil {
		return false, err
	}
	if r.failed() {
		return false, nil
	}
	return r.write(ctx)
}

// register creates the object of a desired record and gives its key an id:
// the stored document's when the key already names one of this kind, else the
// adopted one's.
func (r *run) register(kind, key, path string, checkPath bool, adopt *Adopt) *object {
	o := &object{kind: kind, key: key, path: path, id: bson.NewObjectID()}
	r.objects = append(r.objects, o)
	if checkPath {
		checkRecordPath(o, path)
	}
	adoptID := r.checkAdopt(o, adopt)
	switch {
	case key == "":
		o.invalid("key", domain.FieldRequired, "the key is required")
		return o
	case len(key) > MaxKeyLen || !keyRE.MatchString(key):
		o.invalid("key", domain.FieldInvalid, "must be at most 100 lowercase letters and digits, separated by . _ or -")
	}
	s, known := r.stored.keys[key]
	switch {
	case r.used[key]:
		o.invalid("key", domain.FieldDuplicate, "another record of the source has the same key")
	case known && s.kind != kind:
		o.invalid("key", domain.FieldDuplicate, "the key belongs to a record of another type")
	}
	r.used[key] = true
	// The first record of each type still resolves references, so that a key
	// error does not cause more errors elsewhere.
	if _, ok := r.ids[kind][key]; ok {
		return o
	}
	switch {
	case known && s.kind == kind:
		o.id = s.id
		if !adoptID.IsZero() && adoptID != s.id {
			o.invalid("adopt.id", domain.FieldInvalid,
				"the key already names another object of the source; remove adopt or use a new key")
		}
	case !known && !adoptID.IsZero():
		r.adopt(o, kind, adoptID, adopt.Version)
	}
	r.ids[kind][key] = o.id
	r.desired[o.id] = true
	r.names[o.id] = key
	return o
}

// checkAdopt validates the adopt field of a record. It returns the named id,
// zero when there is none, it is malformed or another record names it.
func (r *run) checkAdopt(o *object, a *Adopt) bson.ObjectID {
	if a == nil {
		return bson.ObjectID{}
	}
	if a.Version < 1 {
		o.invalid("adopt.version", domain.FieldOutOfRange, "must be a version: 1 or more")
	}
	id, err := bson.ObjectIDFromHex(a.ID)
	switch {
	case a.ID == "":
		o.invalid("adopt.id", domain.FieldRequired, "the id is required")
	case err != nil || id.IsZero():
		o.invalid("adopt.id", domain.FieldInvalid, "must be the id of an object: 24 hexadecimal digits")
	case r.claimed[id]:
		o.invalid("adopt.id", domain.FieldDuplicate, "another record adopts the same object")
	default:
		r.claimed[id] = true
		return id
	}
	return bson.ObjectID{}
}

// adopt takes over the object id of a kind for the record o, whose key names
// nothing yet. An object that could be the record's keeps its id also when the
// adoption fails, so that comparing with it adds no misleading errors.
func (r *run) adopt(o *object, kind string, id bson.ObjectID, version int) {
	o.adopting = true
	if r.st == nil {
		return // Check: there is no stored data
	}
	doc := r.candidates[kind][id]
	if doc == nil {
		o.fail(apierr.NotFound("there is no "+kindNames[kind].Label+" with this id to adopt"), "adopt.id")
		return
	}
	m := doc.Common()
	switch by := m.ManagedBy; {
	case by == nil:
	case by.Source == r.source:
		o.invalid("adopt.id", domain.FieldInvalid,
			"the source manages this object already, under the key "+by.Key+"; keys cannot be changed")
		return
	default:
		o.fail(apierr.ManagedExternally(kindNames[kind].Label, by), "adopt.id")
		return
	}
	o.id, o.adopted = id, true
	r.stored.put(doc)
	if version > 0 && version != m.Version {
		e := apierr.VersionConflict(m.Version)
		e.Message = "the object changed in partbook since it was exported: adopt.version is " + itoa(version) +
			", the object is now at version " + itoa(m.Version)
		o.fail(e, "adopt.version")
	}
	if s, ok := doc.(store.StatusDoc); ok && s.CurrentStatus() == store.StatusInactive {
		o.invalid("adopt.id", domain.FieldInvalid, "the object is inactive; activate it first or leave the record out")
	}
}

func checkRecordPath(o *object, path string) {
	switch {
	case path == "":
		o.invalid("path", domain.FieldRequired, "the path is required")
	case utf8.RuneCountInString(path) > MaxPathLen:
		o.invalid("path", domain.FieldTooLong, "must be at most 500 characters")
	default:
		for seg := range strings.SplitSeq(path, "/") {
			if seg == "" || seg == "." || seg == ".." {
				o.invalid("path", domain.FieldInvalid, `must be a relative path without empty, "." or ".." segments`)
				return
			}
		}
	}
}

// resolver turns keys into ids. A key that is not in the state is an error of
// the object and gets a placeholder id that renders as the key again.
type resolver struct {
	r     *run
	ghost map[[2]string]bson.ObjectID
}

func (v resolver) id(o *object, field, kind, key, what string) (id bson.ObjectID, ok bool) {
	if id, ok = v.r.ids[kind][key]; ok {
		return id, true
	}
	o.invalid(field, domain.FieldNotFound, "no "+what+" of the source has the key "+key)
	k := [2]string{kind, key}
	if id, ok = v.ghost[k]; !ok {
		id = bson.NewObjectID()
		v.ghost[k], v.r.names[id] = id, key
	}
	return id, false
}

// hex is id for an input of a service, "" (which it reports as required) for
// an empty key.
func (v resolver) hex(o *object, field, kind, key, what string) (string, bool) {
	if key == "" {
		return "", false
	}
	id, ok := v.id(o, field, kind, key, what)
	return id.Hex(), ok
}

func (v resolver) optionalHex(o *object, field, kind string, key *string, what string) (*string, bool) {
	if key == nil {
		return nil, true
	}
	id, ok := v.id(o, field, kind, *key, what)
	s := id.Hex()
	return &s, ok
}

// meta is the common fields of the final document of o: those of the stored
// one, if any, with the path of the state.
func (r *run) meta(o *object, old *store.Meta) store.Meta {
	m := store.Meta{ID: o.id}
	if old != nil {
		m = *old
	}
	m.ManagedBy = &store.ManagedBy{Source: r.source, Key: o.key, Path: o.path}
	return m
}

// oldMeta is the common fields of a stored document, nil when there is none.
func oldMeta[T any, P interface {
	*T
	store.Doc
}](old P) *store.Meta {
	if old == nil {
		return nil
	}
	return old.Common()
}

// limit returns list cut to max entries. A longer one is an error of o on
// field; the entries beyond the limit are not looked at.
func limit[T any](o *object, field string, list []T, max int) []T {
	if len(list) <= max {
		return list
	}
	o.truncated = true
	o.invalid(field, domain.FieldTooLong, "must have at most "+itoa(max)+" entries")
	return list[:max]
}

// build registers every record of the state, then builds its final document.
// It stops with ctx.Err when ctx is done.
func (r *run) build(ctx context.Context, state State) error {
	v := resolver{r: r, ghost: map[[2]string]bson.ObjectID{}}

	for _, in := range state.Categories {
		o := r.register(imports.KindCategories, in.Key, in.Path, true, in.Adopt)
		r.categories = append(r.categories, &categoryObj{object: o})
	}
	for _, in := range state.ParameterTemplates {
		o := r.register(imports.KindTemplates, in.Key, in.Path, true, in.Adopt)
		r.templates = append(r.templates, &templateObj{object: o})
	}
	for _, in := range state.Companies {
		o := r.register(imports.KindCompanies, in.Key, in.Path, true, in.Adopt)
		r.companies = append(r.companies, &companyObj{object: o})
	}
	for _, in := range state.Parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		o := r.register(imports.KindParts, in.Key, in.Path, true, in.Adopt)
		r.parts = append(r.parts, &partObj{object: o})
		for _, m := range in.ManufacturerParts {
			mp := r.register(imports.KindMPs, m.Key, in.Path, false, m.Adopt)
			r.mpParts[mp.id] = o.id
			r.mps = append(r.mps, &mpObj{object: mp})
		}
		for _, s := range in.SupplierParts {
			r.sps = append(r.sps, &spObj{object: r.register(imports.KindSPs, s.Key, in.Path, false, s.Adopt)})
		}
	}

	templates := map[bson.ObjectID]*templateObj{}
	for i, in := range state.ParameterTemplates {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := r.templates[i]
		choices := limit(c.object, "choices", in.Choices, MaxChoices)
		doc, err := catalog.BuildTemplate(catalog.TemplateCreate{
			Name: in.Name, Description: in.Description, Type: in.Type, Unit: in.Unit, Choices: choices,
		})
		c.fail(err)
		_, specErr := domain.CheckTemplate(doc.Spec())
		c.badSpec = specErr != nil || len(choices) < len(in.Choices)
		c.old = lookup(r.stored.templates, c.id)
		doc.Meta = r.meta(c.object, oldMeta(c.old))
		c.doc = doc
		templates[c.id] = c
	}

	categories := map[bson.ObjectID]*categoryObj{}
	for _, c := range r.categories {
		categories[c.id] = c
	}
	for i, in := range state.Categories {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := r.categories[i]
		parent, _ := v.optionalHex(c.object, "parent", imports.KindCategories, in.Parent, "category")
		doc, err := catalog.BuildCategory(catalog.CategoryCreate{Name: in.Name, Description: in.Description, ParentID: parent})
		c.fail(err)
		c.old = lookup(r.stored.categories, c.id)
		doc.Meta = r.meta(c.object, oldMeta(c.old))
		c.doc = doc
		if doc.ParentID != nil {
			c.parent = categories[*doc.ParentID]
		}
		params := limit(c.object, "parameters", in.Parameters, MaxCategoryParameters)
		bindings := make([]catalog.BindingInput, len(params))
		for j, p := range params {
			field := "parameters[" + itoa(j) + "].template"
			id, _ := v.id(c.object, field, imports.KindTemplates, p.Template, "parameter template")
			bindings[j] = catalog.BindingInput{TemplateID: id.Hex(), Required: p.Required}
		}
		wants, err := catalog.CheckBindings(bindings)
		c.fail(err)
		c.oldRows = r.stored.rows[c.id]
		c.rows = r.bindingRows(c.id, c.oldRows, wants)
	}

	companies := map[bson.ObjectID]*companyObj{}
	for i, in := range state.Companies {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := r.companies[i]
		doc, err := sourcing.BuildCompany(sourcing.CompanyCreate{
			Name: in.Name, Website: in.Website, Description: in.Description,
			IsManufacturer: in.IsManufacturer, IsSupplier: in.IsSupplier,
			Aliases: in.Aliases, DefaultCurrency: in.DefaultCurrency,
		})
		c.fail(err)
		if len(in.Aliases) > sourcing.MaxAliases { // reported by BuildCompany
			c.truncated = true
			doc.Aliases, doc.NameKeys = doc.Aliases[:sourcing.MaxAliases], doc.NameKeys[:sourcing.MaxAliases+1]
		}
		c.old = lookup(r.stored.companies, c.id)
		doc.Meta = r.meta(c.object, oldMeta(c.old))
		c.doc = doc
		companies[c.id] = c
	}

	partsByID := map[bson.ObjectID]*partObj{}
	for i, in := range state.Parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := r.parts[i]
		category, found := v.hex(p.object, "category", imports.KindCategories, in.Category, "category")
		p.noCat = !found
		variantOf, _ := v.optionalHex(p.object, "variantOf", imports.KindParts, in.VariantOf, "part")
		params := limit(p.object, "parameters", in.Parameters, MaxPartParameters)
		values := make([]parts.ParameterInput, len(params))
		for j, q := range params {
			field := "parameters[" + itoa(j) + "].template"
			id, _ := v.id(p.object, field, imports.KindTemplates, q.Template, "parameter template")
			values[j] = parts.ParameterInput{TemplateID: id.Hex(), Value: q.Value, Unit: q.Unit}
		}
		keys := limit(p.object, "variantParameters", in.VariantParameters, parts.MaxVariantParameters)
		listed := make([]string, len(keys))
		for j, key := range keys {
			field := "variantParameters[" + itoa(j) + "]"
			id, _ := v.id(p.object, field, imports.KindTemplates, key, "parameter template")
			listed[j] = id.Hex()
		}
		images := make([]parts.Image, len(in.Images))
		for j, im := range in.Images {
			images[j] = parts.Image{URL: im.URL, Alt: im.Alt}
		}
		doc, specs, err := parts.BuildPart(parts.PartCreate{
			Images:            images,
			VariantParameters: listed,
			Name:              in.Name, Description: in.Description, CategoryID: category, Unit: in.Unit,
			TrackingMode: in.TrackingMode, IsTemplate: in.IsTemplate, VariantOfID: variantOf,
			IsVirtual: in.IsVirtual, IsPurchaseable: in.IsPurchaseable, IsAssembly: in.IsAssembly, Parameters: values,
		})
		p.fail(err)
		p.badUnit = in.Unit != nil && doc.Unit == nil
		p.old = lookup(r.stored.parts, p.id)
		doc.Meta = r.meta(p.object, oldMeta(p.old))
		if p.old != nil {
			// The state has no links: keep those of an adopted part.
			doc.Links = p.old.Links
		}
		p.doc, p.specs = doc, specs
		partsByID[p.id] = p
	}
	for _, p := range r.parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.checkPartValues(p, templates)
	}
	for _, p := range r.parts {
		if p.doc.VariantOfID == nil || p.noCat {
			continue
		}
		if t := partsByID[*p.doc.VariantOfID]; t != nil && !t.noCat {
			if err := parts.CheckVariant(p.doc, t.doc); err != nil {
				p.fail(err, "variantOf")
			} else if !t.truncated {
				checkListedValues(p, t, templates)
			}
		}
	}

	mi, si := 0, 0
	for i, in := range state.Parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		part := r.parts[i]
		for _, m := range in.ManufacturerParts {
			o := r.mps[mi]
			mi++
			company, found := v.hex(o.object, "company", imports.KindCompanies, m.Company, "company")
			doc, err := sourcing.BuildManufacturerPart(part.id, sourcing.ManufacturerPartCreate{
				CompanyID: company, MPN: m.MPN, URL: m.URL, Description: m.Description,
			})
			o.fail(err)
			if found {
				o.fail(sourcing.CheckCompanyRole(companies[doc.CompanyID].doc, "manufacturer"))
			}
			o.old = lookup(r.stored.mps, o.id)
			if o.old != nil && o.old.PartID != part.id {
				if o.adopting {
					o.invalid("adopt.id", domain.FieldInvalid, "the manufacturer part belongs to another part")
				} else {
					o.invalid("key", domain.FieldInvalid, "the manufacturer part of this key belongs to another part; use a new key")
				}
			}
			doc.Meta = r.meta(o.object, oldMeta(o.old))
			o.doc = doc
		}
		for _, s := range in.SupplierParts {
			o := r.sps[si]
			si++
			company, found := v.hex(o.object, "company", imports.KindCompanies, s.Company, "company")
			var mpid *string
			if key := s.ManufacturerPart; key != nil {
				var mp *sourcing.ManufacturerPart
				id, ok := r.ids[imports.KindMPs][*key]
				if ok {
					mp = &sourcing.ManufacturerPart{PartID: r.mpParts[id]}
				} else {
					id = bson.NewObjectID()
					r.names[id] = *key
				}
				h := id.Hex()
				mpid = &h
				o.fail(sourcing.CheckManufacturerPartOf(mp, part.id))
			}
			doc, err := sourcing.BuildSupplierPart(part.id, sourcing.SupplierPartCreate{
				CompanyID: company, ManufacturerPartID: mpid, SKU: s.SKU, URL: s.URL,
				GTIN: s.GTIN, PackQuantity: s.PackQuantity, PackUnit: s.PackUnit, Description: s.Description,
			})
			o.fail(err)
			if found {
				o.fail(sourcing.CheckCompanyRole(companies[doc.CompanyID].doc, "supplier"))
			}
			if doc.PackUnit != nil && !part.badUnit {
				o.fail(sourcing.CheckPackUnitFits(part.doc.Unit, *doc.PackUnit), "packUnit")
			}
			o.old = lookup(r.stored.sps, o.id)
			if o.old != nil && o.old.PartID != part.id {
				if o.adopting {
					o.invalid("adopt.id", domain.FieldInvalid, "the supplier part belongs to another part")
				} else {
					o.invalid("key", domain.FieldInvalid, "the supplier part of this key belongs to another part; use a new key")
				}
			}
			doc.Meta = r.meta(o.object, oldMeta(o.old))
			o.doc = doc
		}
	}
	return nil
}

// bindingRows is the desired binding rows of category cat: the stored row
// where the template is already bound.
func (r *run) bindingRows(cat bson.ObjectID, old []catalog.CategoryParameter, wants []catalog.Binding) []catalog.CategoryParameter {
	have := make(map[bson.ObjectID]catalog.CategoryParameter, len(old))
	for _, row := range old {
		have[row.TemplateID] = row
	}
	out := make([]catalog.CategoryParameter, 0, len(wants))
	for _, w := range wants {
		row, ok := have[w.TemplateID]
		if !ok {
			row = catalog.CategoryParameter{CategoryID: cat, TemplateID: w.TemplateID}
		}
		row.Required = w.Required
		out = append(out, row)
	}
	return out
}

// checkListedValues: a variant has values only for the parameters its template
// part lists. Every apply checks all records of the state, older ones too.
func checkListedValues(p, tmpl *partObj, templates map[bson.ObjectID]*templateObj) {
	for _, spec := range p.specs {
		// An unknown template key is an error already.
		if templates[spec.TemplateID] != nil && !slices.Contains(tmpl.doc.VariantParameters, spec.TemplateID) {
			p.invalid("parameters["+itoa(spec.Index)+"].template", domain.FieldInvalid,
				"the template part does not list this parameter template in variantParameters: add it there "+
					"(and remove the template part's own value, if it has one), or remove this value")
		}
	}
}

func (r *run) checkPartValues(p *partObj, templates map[bson.ObjectID]*templateObj) {
	for _, spec := range p.specs {
		t := templates[spec.TemplateID]
		if t != nil && !t.badSpec {
			unit, err := domain.CheckValue(t.doc.Spec(), spec.Value, spec.Unit)
			if err == nil {
				spec.Unit = unit
			} else {
				field := "parameters[" + itoa(spec.Index) + "].value"
				if code := apierr.From(err).Code; code == apierr.CodeIncompatibleUnit || code == apierr.CodeUnknownUnit {
					field = "parameters[" + itoa(spec.Index) + "].unit"
				}
				p.fail(err, field)
			}
		}
		// A failed value is kept as sent, so that the changes show it. The
		// templates of the specs differ, so none replaces another.
		p.doc.Parameters = append(p.doc.Parameters, parts.Parameter{TemplateID: spec.TemplateID, Value: spec.Value, Unit: spec.Unit})
	}
	slices.SortFunc(p.doc.Parameters, func(a, b parts.Parameter) int { return slices.Compare(a.TemplateID[:], b.TemplateID[:]) })
}
