package external

// Checks of the final state: among its records (checkState), and against the
// documents that are not in it (checkRemovals, checkOutside). The messages and
// codes are those of the single-object operations.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

var itoa = strconv.Itoa

// fold approximates the case-insensitive collation of the unique indexes; a
// pair the two disagree on still fails the write with 409 duplicate.
func fold(s string) string { return strings.ToLower(strings.ToUpper(s)) }

// uniqueKey is a value of a unique index: the owner (parent, company) and the
// case-folded string.
type uniqueKey struct {
	owner bson.ObjectID
	value string
}

func parentOf(c *catalog.Category) bson.ObjectID {
	if c.ParentID == nil {
		return bson.ObjectID{}
	}
	return *c.ParentID
}

// claims records the holders of unique values and reports a second claim.
type claims map[uniqueKey]bool

func (c claims) taken(owner bson.ObjectID, value string) bool {
	k := uniqueKey{owner, fold(value)}
	if value == "" || !c[k] {
		c[k] = true
		return false
	}
	return true
}

// checkState validates what needs the other records of the state: the category
// tree and uniqueness among them.
func (r *run) checkState() {
	names := claims{}
	for _, c := range r.categories {
		var anc []bson.ObjectID
		seen := map[*categoryObj]bool{c: true}
		for p := c.parent; p != nil; p = p.parent {
			if seen[p] {
				if p == c {
					c.fail(catalog.ErrParentCycle(), "parent")
				}
				break
			}
			seen[p] = true
			anc = append(anc, p.id)
		}
		slices.Reverse(anc)
		c.doc.AncestorIDs = append([]bson.ObjectID{}, anc...)
		if names.taken(parentOf(c.doc), c.doc.Name) {
			c.fail(store.DuplicateError(catalog.CategoryKind))
		}
	}
	names = claims{}
	for _, t := range r.templates {
		if names.taken(bson.ObjectID{}, t.doc.Name) {
			t.fail(store.DuplicateError(catalog.TemplateKind))
		}
	}
	owners := map[string]*companyObj{}
	for _, c := range r.companies {
		for i, key := range c.doc.NameKeys {
			if key == "" {
				continue
			}
			if o := owners[fold(key)]; o == nil {
				owners[fold(key)] = c
			} else if o != c {
				c.fail(sourcing.DuplicateCompanyName(nameField(i), key))
				break
			}
		}
	}
	mpns, skus := claims{}, claims{}
	for _, m := range r.mps {
		if mpns.taken(m.doc.CompanyID, m.doc.MPN) {
			m.fail(store.DuplicateError(sourcing.ManufacturerPartKind))
		}
	}
	for _, s := range r.sps {
		if s.doc.SKU != nil && skus.taken(s.doc.CompanyID, *s.doc.SKU) {
			s.fail(store.DuplicateError(sourcing.SupplierPartKind))
		}
	}
}

// nameField is the input field of a company's i-th nameKey.
func nameField(i int) string {
	if i == 0 {
		return "name"
	}
	return "aliases[" + itoa(i-1) + "]"
}

// blockers collects, per blocked object, what blocks it.
type blockers map[bson.ObjectID][]*typed

type typed struct {
	objectType string
	docs       map[bson.ObjectID]store.BlockerDoc
}

func (b blockers) add(blocked bson.ObjectID, objectType string, d store.BlockerDoc) {
	i := slices.IndexFunc(b[blocked], func(t *typed) bool { return t.objectType == objectType })
	if i < 0 {
		i = len(b[blocked])
		b[blocked] = append(b[blocked], &typed{objectType, map[bson.ObjectID]store.BlockerDoc{}})
	}
	b[blocked][i].docs[d.ID] = d
}

// report records 409 blocked_by_dependency on o when something blocks it.
func (b blockers) report(o *object, message string) {
	var list []apierr.Blocker
	for _, t := range b[o.id] {
		bl := store.NewBlocker(t.objectType)
		ids := make([]bson.ObjectID, 0, len(t.docs))
		for id := range t.docs {
			ids = append(ids, id)
		}
		slices.SortFunc(ids, compareIDs)
		for _, id := range ids {
			bl.Add(t.docs[id])
		}
		if res, ok := bl.Result(); ok {
			list = append(list, res)
		}
	}
	if len(list) > 0 {
		o.fail(apierr.BlockedByDependency(message, list))
	}
}

func compareIDs(a, b bson.ObjectID) int { return slices.Compare(a[:], b[:]) }

// The stored shapes the outside checks read.
type (
	refPart struct {
		store.BlockerDoc `bson:",inline"`
		CategoryID       bson.ObjectID     `bson:"categoryId"`
		VariantOfID      *bson.ObjectID    `bson:"variantOfId"`
		Parameters       []parts.Parameter `bson:"parameters"`
	}
	refCategory struct {
		store.BlockerDoc `bson:",inline"`
		ParentID         *bson.ObjectID  `bson:"parentId"`
		AncestorIDs      []bson.ObjectID `bson:"ancestorIds"`
	}
	refSourced struct {
		store.BlockerDoc `bson:",inline"`
		PartID           bson.ObjectID `bson:"partId"`
		CompanyID        bson.ObjectID `bson:"companyId"`
		PackUnit         *string       `bson:"packUnit"`
		Status           string        `bson:"status"`
	}
)

var (
	partFields     = []string{"name", "categoryId", "variantOfId", "parameters"}
	categoryFields = []string{"name", "parentId", "ancestorIds"}
	sourcedFields  = []string{"mpn", "sku", "url", "partId", "companyId", "packUnit", "status"}
)

// checkRemovals refuses to delete what a document that stays still refers to.
// Inactive documents count.
func (r *run) checkRemovals(ctx context.Context) error {
	var cats, tmpls, cos []bson.ObjectID
	for _, c := range r.removedCategories {
		cats = append(cats, c.id)
	}
	for _, t := range r.removedTemplates {
		tmpls = append(tmpls, t.id)
	}
	for _, c := range r.removedCompanies {
		cos = append(cos, c.id)
	}
	stays := func(id bson.ObjectID) bool { return !r.desired[id] && !r.removed[id] }
	b := blockers{}

	children, err := findIn[refCategory](ctx, r.st, store.Categories, "parentId", cats, nil, categoryFields)
	if err != nil {
		return err
	}
	for _, c := range children {
		if stays(c.ID) {
			b.add(*c.ParentID, store.TypeCategory, c.BlockerDoc)
		}
	}
	inCategory, err := findIn[refPart](ctx, r.st, store.Parts, "categoryId", cats, nil, partFields)
	if err != nil {
		return err
	}
	for _, p := range inCategory {
		if !r.desired[p.ID] {
			b.add(p.CategoryID, store.TypePart, p.BlockerDoc)
		}
	}

	rows, err := findIn[catalog.CategoryParameter](ctx, r.st, store.CategoryParameters, "templateId", tmpls, nil, nil)
	if err != nil {
		return err
	}
	binding := map[bson.ObjectID][]bson.ObjectID{} // category: removed templates
	for _, row := range rows {
		if stays(row.CategoryID) {
			binding[row.CategoryID] = append(binding[row.CategoryID], row.TemplateID)
		}
	}
	binders := make([]bson.ObjectID, 0, len(binding))
	for id := range binding {
		binders = append(binders, id)
	}
	bound, err := findIn[refCategory](ctx, r.st, store.Categories, "_id", binders, nil, categoryFields)
	if err != nil {
		return err
	}
	for _, c := range bound {
		for _, t := range binding[c.ID] {
			b.add(t, store.TypeCategory, c.BlockerDoc)
		}
	}
	valued, err := findIn[refPart](ctx, r.st, store.Parts, "parameters.templateId", tmpls, nil, partFields)
	if err != nil {
		return err
	}
	for _, p := range valued {
		if r.desired[p.ID] {
			continue
		}
		for _, q := range p.Parameters {
			if r.removed[q.TemplateID] {
				b.add(q.TemplateID, store.TypePart, p.BlockerDoc)
			}
		}
	}

	for _, ref := range []struct{ collection, objectType string }{
		{store.ManufacturerParts, store.TypeManufacturerPart}, {store.SupplierParts, store.TypeSupplierPart},
	} {
		docs, err := findIn[refSourced](ctx, r.st, ref.collection, "companyId", cos, nil, sourcedFields)
		if err != nil {
			return err
		}
		for _, d := range docs {
			if !r.desired[d.ID] {
				b.add(d.CompanyID, ref.objectType, d.BlockerDoc)
			}
		}
	}

	for _, c := range r.removedCategories {
		b.report(c.object, "the category still has subcategories or parts")
	}
	for _, t := range r.removedTemplates {
		b.report(t.object, "the parameter template is still used by categories or parts")
	}
	for _, c := range r.removedCompanies {
		b.report(c.object, "the company still has manufacturer parts or supplier parts")
	}
	return nil
}

// checkOutside checks the changes of the run against the documents that are
// not in the state: partbook-managed ones, other sources' and this source's
// removed ones. Only existing documents can be referred to by those.
func (r *run) checkOutside(ctx context.Context) error {
	for _, check := range []func(context.Context) error{
		r.checkStoredValues, r.checkRoleRemovals, r.checkUnitChanges, r.checkVariants,
		r.checkCategoryNames, r.checkTemplateNames, r.checkCompanyNames, r.checkMPNs, r.checkSKUs,
		r.moveOutsideCategories,
	} {
		if err := check(ctx); err != nil {
			return err
		}
	}
	return nil
}

// checkStoredValues: a changed template keeps the values of outside parts valid.
func (r *run) checkStoredValues(ctx context.Context) error {
	changed := map[bson.ObjectID]*templateObj{}
	var ids []bson.ObjectID
	for _, t := range r.templates {
		if t.old != nil && !t.badSpec && !catalog.SameSpec(t.old.Spec(), t.doc.Spec()) {
			changed[t.id] = t
			ids = append(ids, t.id)
		}
	}
	found, err := findIn[refPart](ctx, r.st, store.Parts, "parameters.templateId", ids, nil, partFields)
	if err != nil {
		return err
	}
	b := blockers{}
	for _, p := range found {
		if r.desired[p.ID] {
			continue
		}
		for _, q := range p.Parameters {
			if t := changed[q.TemplateID]; t != nil && domain.ValidateValue(t.doc.Spec(), q.Value, q.Unit) != nil {
				b.add(t.id, store.TypePart, p.BlockerDoc)
			}
		}
	}
	for _, t := range changed {
		b.report(t.object, "the change would make values stored in parts invalid")
	}
	return nil
}

func (r *run) checkRoleRemovals(ctx context.Context) error {
	losing := func(collection, objectType string, loses func(old, next *sourcing.Company) bool, b blockers) error {
		var ids []bson.ObjectID
		for _, c := range r.companies {
			if c.old != nil && loses(c.old, c.doc) {
				ids = append(ids, c.id)
			}
		}
		docs, err := findIn[refSourced](ctx, r.st, collection, "companyId", ids, nil, sourcedFields)
		if err != nil {
			return err
		}
		for _, d := range docs {
			if !r.desired[d.ID] {
				b.add(d.CompanyID, objectType, d.BlockerDoc)
			}
		}
		return nil
	}
	b := blockers{}
	err := losing(store.ManufacturerParts, store.TypeManufacturerPart,
		func(old, next *sourcing.Company) bool { return old.IsManufacturer && !next.IsManufacturer }, b)
	if err != nil {
		return err
	}
	err = losing(store.SupplierParts, store.TypeSupplierPart,
		func(old, next *sourcing.Company) bool { return old.IsSupplier && !next.IsSupplier }, b)
	if err != nil {
		return err
	}
	for _, c := range r.companies {
		b.report(c.object, "the company still has parts of the role being removed; they must be deleted first")
	}
	return nil
}

func (r *run) checkUnitChanges(ctx context.Context) error {
	changed := map[bson.ObjectID]*partObj{}
	var ids []bson.ObjectID
	for _, p := range r.parts {
		if p.old != nil && !p.badUnit && !equalPtr(p.old.Unit, p.doc.Unit) {
			changed[p.id] = p
			ids = append(ids, p.id)
		}
	}
	found, err := findIn[refSourced](ctx, r.st, store.SupplierParts, "partId", ids, nil, sourcedFields)
	if err != nil {
		return err
	}
	b := blockers{}
	for _, s := range found {
		if !r.desired[s.ID] && s.PackUnit != nil && sourcing.CheckPackUnitFits(changed[s.PartID].doc.Unit, *s.PackUnit) != nil {
			b.add(s.PartID, store.TypeSupplierPart, s.BlockerDoc)
		}
	}
	for _, p := range changed {
		b.report(p.object, "the new unit is not compatible with the pack unit of existing supplier parts")
	}
	return nil
}

// checkVariants: a part with outside variants stays a template of its category.
func (r *run) checkVariants(ctx context.Context) error {
	changed := map[bson.ObjectID]*partObj{}
	var ids []bson.ObjectID
	for _, p := range r.parts {
		if p.old != nil && !p.noCat && (p.old.CategoryID != p.doc.CategoryID || p.old.IsTemplate && !p.doc.IsTemplate) {
			changed[p.id] = p
			ids = append(ids, p.id)
		}
	}
	found, err := findIn[refPart](ctx, r.st, store.Parts, "variantOfId", ids, nil, partFields)
	if err != nil {
		return err
	}
	done := map[bson.ObjectID]bool{}
	for _, v := range found {
		if r.desired[v.ID] || done[*v.VariantOfID] {
			continue
		}
		done[*v.VariantOfID] = true
		p := changed[*v.VariantOfID]
		if p.old.CategoryID != p.doc.CategoryID {
			p.fail(parts.ErrTemplateHasVariants("change category"), "category")
		} else {
			p.fail(parts.ErrTemplateHasVariants("set isTemplate to false"), "isTemplate")
		}
	}
	return nil
}

func (r *run) checkCategoryNames(ctx context.Context) error {
	claimed := map[uniqueKey]*categoryObj{}
	var names []string
	for _, c := range r.categories {
		if c.old == nil || parentOf(c.old) != parentOf(c.doc) || c.old.Name != c.doc.Name {
			claimed[uniqueKey{parentOf(c.doc), fold(c.doc.Name)}] = c
			names = append(names, c.doc.Name)
		}
	}
	found, err := findIn[catalog.Category](ctx, r.st, store.Categories, "name", names, nil, []string{"name", "parentId"}, collated)
	if err != nil {
		return err
	}
	for _, d := range found {
		if r.desired[d.ID] || r.removed[d.ID] {
			continue
		}
		if c := claimed[uniqueKey{parentOf(&d), fold(d.Name)}]; c != nil {
			c.fail(store.DuplicateError(catalog.CategoryKind))
		}
	}
	return nil
}

func (r *run) checkTemplateNames(ctx context.Context) error {
	claimed := map[string]*templateObj{}
	var names []string
	for _, t := range r.templates {
		if t.old == nil || t.old.Name != t.doc.Name {
			claimed[fold(t.doc.Name)] = t
			names = append(names, t.doc.Name)
		}
	}
	found, err := findIn[catalog.ParameterTemplate](ctx, r.st, store.ParameterTemplates, "name", names, nil, []string{"name"}, collated)
	if err != nil {
		return err
	}
	for _, d := range found {
		if c := claimed[fold(d.Name)]; c != nil && !r.desired[d.ID] && !r.removed[d.ID] {
			c.fail(store.DuplicateError(catalog.TemplateKind))
		}
	}
	return nil
}

func (r *run) checkCompanyNames(ctx context.Context) error {
	type claim struct {
		c   *companyObj
		i   int
		key string
	}
	claimed := map[string]claim{}
	var keys []string
	for _, c := range r.companies {
		if c.old != nil && slices.Equal(c.old.NameKeys, c.doc.NameKeys) {
			continue
		}
		for i, k := range c.doc.NameKeys {
			claimed[fold(k)] = claim{c, i, k}
			keys = append(keys, k)
		}
	}
	found, err := findIn[sourcing.Company](ctx, r.st, store.Companies, "nameKeys", keys, nil, []string{"nameKeys"}, collated)
	if err != nil {
		return err
	}
	done := map[*companyObj]bool{}
	for _, d := range found {
		if r.desired[d.ID] || r.removed[d.ID] {
			continue
		}
		for _, k := range d.NameKeys {
			if cl, ok := claimed[fold(k)]; ok && !done[cl.c] {
				done[cl.c] = true
				cl.c.fail(sourcing.DuplicateCompanyName(nameField(cl.i), cl.key))
			}
		}
	}
	return nil
}

func active() bson.D { return bson.D{{Key: "status", Value: store.StatusActive}} }

// checkMPNs: (company, mpn) is free among the active outside manufacturer
// parts. A new company has none.
func (r *run) checkMPNs(ctx context.Context) error {
	claimed := map[uniqueKey]*mpObj{}
	var mpns []string
	var companies []bson.ObjectID
	for _, m := range r.mps {
		if lookup(r.stored.companies, m.doc.CompanyID) == nil || m.old != nil && m.old.Status == store.StatusActive &&
			m.old.CompanyID == m.doc.CompanyID && m.old.MPN == m.doc.MPN {
			continue
		}
		claimed[uniqueKey{m.doc.CompanyID, fold(m.doc.MPN)}] = m
		mpns = append(mpns, m.doc.MPN)
		companies = append(companies, m.doc.CompanyID)
	}
	slices.SortFunc(companies, compareIDs)
	filter := append(active(), bson.E{Key: "companyId", Value: bson.D{{Key: "$in", Value: slices.Compact(companies)}}})
	found, err := findIn[sourcing.ManufacturerPart](ctx, r.st, store.ManufacturerParts, "mpn", mpns, filter,
		[]string{"companyId", "mpn"}, collated)
	if err != nil {
		return err
	}
	for _, d := range found {
		if m := claimed[uniqueKey{d.CompanyID, fold(d.MPN)}]; m != nil && !r.desired[d.ID] && !r.removed[d.ID] {
			m.fail(store.DuplicateError(sourcing.ManufacturerPartKind))
		}
	}
	return nil
}

// checkSKUs is checkMPNs for (company, sku) of supplier parts.
func (r *run) checkSKUs(ctx context.Context) error {
	claimed := map[uniqueKey]*spObj{}
	var skus []string
	var companies []bson.ObjectID
	for _, s := range r.sps {
		if s.doc.SKU == nil || lookup(r.stored.companies, s.doc.CompanyID) == nil || s.old != nil &&
			s.old.Status == store.StatusActive && s.old.CompanyID == s.doc.CompanyID && equalPtr(s.old.SKU, s.doc.SKU) {
			continue
		}
		claimed[uniqueKey{s.doc.CompanyID, fold(*s.doc.SKU)}] = s
		skus = append(skus, *s.doc.SKU)
		companies = append(companies, s.doc.CompanyID)
	}
	slices.SortFunc(companies, compareIDs)
	filter := append(active(), bson.E{Key: "companyId", Value: bson.D{{Key: "$in", Value: slices.Compact(companies)}}})
	found, err := findIn[sourcing.SupplierPart](ctx, r.st, store.SupplierParts, "sku", skus, filter,
		[]string{"companyId", "sku"}, collated)
	if err != nil {
		return err
	}
	for _, d := range found {
		if d.SKU == nil || r.desired[d.ID] || r.removed[d.ID] {
			continue
		}
		if s := claimed[uniqueKey{d.CompanyID, fold(*d.SKU)}]; s != nil {
			s.fail(store.DuplicateError(sourcing.SupplierPartKind))
		}
	}
	return nil
}

// moveOutsideCategories rewrites the ancestorIds of categories that are not in
// the state but sit below one that moves, as a move does.
func (r *run) moveOutsideCategories(ctx context.Context) error {
	ancestors := map[bson.ObjectID][]bson.ObjectID{} // of the existing categories of the state
	var moved []bson.ObjectID
	for _, c := range r.categories {
		if c.old == nil {
			continue
		}
		ancestors[c.id] = c.doc.AncestorIDs
		if !slices.Equal(c.old.AncestorIDs, c.doc.AncestorIDs) {
			moved = append(moved, c.id)
		}
	}
	found, err := findIn[refCategory](ctx, r.st, store.Categories, "ancestorIds", moved, nil, categoryFields)
	if err != nil {
		return err
	}
	for _, d := range found {
		if r.desired[d.ID] || r.removed[d.ID] {
			continue
		}
		// Below the deepest ancestor that is in the state nothing changes.
		for i := len(d.AncestorIDs) - 1; i >= 0; i-- {
			if anc, ok := ancestors[d.AncestorIDs[i]]; ok {
				next := append(slices.Clone(anc), d.AncestorIDs[i:]...)
				if !slices.Equal(next, d.AncestorIDs) {
					r.ancestors[d.ID] = next
				}
				break
			}
		}
	}
	return nil
}
