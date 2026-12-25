package imports

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/store"
)

// runner is the state of one attempt of an import.
type runner struct {
	s     *Service
	actor store.Actor
	items map[string][]*item
	refs  map[string]*item
}

// newRunner decodes every item and registers the refs: a ref repeated in the
// batch is an error of the later item.
func newRunner(s *Service, actor store.Actor, req Request) *runner {
	r := &runner{s: s, actor: actor, items: map[string][]*item{}, refs: map[string]*item{}}
	for _, kind := range kindOrder {
		for i, raw := range req.raws(kind) {
			it, ref := parseItem(kind, i, raw)
			r.items[kind] = append(r.items[kind], it)
			if ref == "" {
				continue
			}
			if first, dup := r.refs[ref]; dup {
				it.invalid("ref", fmt.Sprintf("ref %q is already used by %s item %d; refs must be unique in the whole import", ref, first.kind, first.index))
				continue
			}
			it.ref = ref
			r.refs[ref] = it
		}
	}
	return r
}

// run processes the items in dependency order.
func (r *runner) run(ctx context.Context) error {
	for _, it := range r.items[KindTemplates] {
		if err := r.process(ctx, it, r.template); err != nil {
			return err
		}
	}
	// Items that failed to decode never run, but their version is still
	// checked (see process); they depend on nothing, so they go first.
	order := r.categoryOrder()
	for _, it := range r.items[KindCategories] {
		if it.failed {
			order = append([]*item{it}, order...)
		}
	}
	for _, it := range order {
		if err := r.process(ctx, it, r.category); err != nil {
			return err
		}
	}
	for _, it := range r.items[KindCompanies] {
		if err := r.process(ctx, it, r.company); err != nil {
			return err
		}
	}
	templates, others, err := r.splitParts(ctx)
	if err != nil {
		return err
	}
	for _, group := range [][]*item{templates, others} {
		for _, it := range group {
			if err := r.process(ctx, it, r.part); err != nil {
				return err
			}
		}
	}
	for _, it := range r.items[KindMPs] {
		if err := r.process(ctx, it, r.manufacturerPart); err != nil {
			return err
		}
	}
	for _, it := range r.items[KindSPs] {
		if err := r.process(ctx, it, r.supplierPart); err != nil {
			return err
		}
	}
	return r.possibleDuplicates(ctx)
}

func (r *runner) process(ctx context.Context, it *item, f func(context.Context, *item) error) error {
	defer func() { it.done = true }()
	// The version and the ownership come first for every update item, also one
	// that already has errors, so that a stale version (412) and a managed
	// object are always reported and not hidden behind other problems of the
	// item.
	if it.isUpdate {
		if ok, err := r.checkCurrent(ctx, it); err != nil || !ok {
			return err
		}
	}
	if it.failed {
		return nil
	}
	return f(ctx, it)
}

// collections maps a kind to its MongoDB collection.
var collections = map[string]string{
	KindCategories: store.Categories, KindTemplates: store.ParameterTemplates, KindCompanies: store.Companies,
	KindParts: store.Parts, KindMPs: store.ManufacturerParts, KindSPs: store.SupplierParts,
}

// checkCurrent checks an update item against its current object, in the order
// of the single-object writes: a version that does not match adds
// version_conflict (details.version is the current version), then an object of
// an external source adds managed_externally. Either one reports ok false: the
// item is not processed further. An item without a usable id, or whose object
// does not exist, passes; the item's own processing reports those, and a
// missing or invalid version.
func (r *runner) checkCurrent(ctx context.Context, it *item) (ok bool, err error) {
	if it.id == "" {
		return true, nil
	}
	oid, valid := catalog.ParseID(it.id)
	if !valid {
		return true, nil
	}
	var cur struct {
		Version   int              `bson:"version"`
		ManagedBy *store.ManagedBy `bson:"managedBy"`
	}
	err = r.s.st.DB.Collection(collections[it.kind]).FindOne(ctx, bson.D{{Key: "_id", Value: oid}},
		options.FindOne().SetProjection(bson.D{{Key: "version", Value: 1}, {Key: "managedBy", Value: 1}})).Decode(&cur)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case it.version >= 1 && cur.Version != it.version:
		it.addAPI(apierr.VersionConflict(cur.Version), nil)
	case cur.ManagedBy != nil:
		it.addAPI(apierr.ManagedExternally(kindLabel[it.kind], cur.ManagedBy), nil)
	default:
		return true, nil
	}
	return false, nil
}

// handle records a business error of a service call on the item and returns
// nil; it returns the error itself when it must stop the import: anything
// that is not a client-class API error (the transaction may be dead; a
// transient error makes the driver run the import again), and duplicate,
// which the services only report after a unique index rejected a write that
// the pre-check did not foresee (a concurrent writer), which aborts the
// MongoDB transaction.
func (r *runner) handle(it *item, err error) error {
	if err == nil {
		return nil
	}
	var ae *apierr.Error
	if errors.As(err, &ae) && ae.Status < 500 {
		if ae.Code == apierr.CodeDuplicate {
			return apierr.Duplicate(fmt.Sprintf("a concurrent change conflicted with %s item %d (%s); nothing was written, retry the import", it.kind, it.index, ae.Message)).
				WithDetails("kind", it.kind).WithDetails("index", it.index)
		}
		it.addAPI(ae, nil)
		return nil
	}
	return err
}

// resolve turns an xxxId / xxxRef pair into an id string. Giving both is an
// error; a ref must name an earlier, successful item of the kind want; with
// neither it returns "" (and an error when required). The service later
// reports problems of an id it was given under the field name the item used.
func (r *runner) resolve(it *item, idField, refField string, id, ref *string, want string, required bool) string {
	switch {
	case id != nil && ref != nil:
		it.invalid(refField, "give either "+idField+" or "+refField+", not both")
	case ref != nil:
		got, msg := r.lookup(*ref, want)
		if msg != "" {
			it.invalid(refField, msg)
			return ""
		}
		it.renames[idField] = refField
		return got
	case id != nil:
		return *id
	case required:
		it.invalid(idField, "one of "+idField+" and "+refField+" is required")
	}
	return ""
}

// resolveOptional is resolve for the Optional id of an update item: a ref
// sets it (and conflicts with an id or an explicit null).
func (r *runner) resolveOptional(it *item, idField, refField string, id *optional.Optional[string], ref *string, want string) {
	if ref == nil {
		return
	}
	if id.Set {
		it.invalid(refField, "give either "+idField+" or "+refField+", not both")
		return
	}
	got, msg := r.lookup(*ref, want)
	if msg != "" {
		it.invalid(refField, msg)
		return
	}
	it.renames[idField] = refField
	*id = optional.Of(got)
}

// strPtr is nil for the empty string, which is how an absent id looks in a
// service's create input.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// --- duplicate pre-checks ---------------------------------------------------

var ciCollation = &options.Collation{Locale: "en", Strength: 2}

// taken reports whether a document matches filter, compared case-insensitively
// like the unique indexes; the filter must carry the index's partial
// conditions. It runs in the import's transaction, so it sees the batch's
// own writes.
func (r *runner) taken(ctx context.Context, coll string, filter bson.D) (bool, error) {
	err := r.s.st.DB.Collection(coll).FindOne(ctx, filter,
		options.FindOne().SetCollation(ciCollation).SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func notSelf(id bson.ObjectID) bson.E {
	return bson.E{Key: "_id", Value: bson.D{{Key: "$ne", Value: id}}}
}

// duplicate runs taken and, when a document matches, records the duplicate
// error on the item. dup reports whether it did.
func (r *runner) duplicate(ctx context.Context, it *item, coll string, filter bson.D, field, msg string) (dup bool, err error) {
	found, err := r.taken(ctx, coll, filter)
	if err != nil {
		return false, err
	}
	if found {
		it.addErr(apierr.CodeDuplicate, field, msg)
	}
	return found, nil
}

// --- categories: order ------------------------------------------------------

func categoryParentRef(it *item) *string {
	switch p := it.payload.(type) {
	case *categoryCreate:
		return p.ParentRef
	case *categoryUpdate:
		return p.ParentRef
	}
	return nil
}

// categoryOrder sorts the categories so that a parent named by parentRef comes
// before its children (stable: the original order otherwise). Items on a
// parentRef cycle are flagged and reported as errors; their children then
// fail as dependents.
func (r *runner) categoryOrder() []*item {
	var items []*item
	for _, it := range r.items[KindCategories] {
		if !it.failed {
			items = append(items, it)
		}
	}
	inSet := map[*item]bool{}
	for _, it := range items {
		inSet[it] = true
	}
	parentOf := func(it *item) *item {
		ref := categoryParentRef(it)
		if ref == nil {
			return nil
		}
		p := r.refs[*ref]
		if p == nil || !inSet[p] {
			return nil
		}
		return p
	}
	emitted := map[*item]bool{}
	var order []*item
	for len(order) < len(items) {
		progressed := false
		for _, it := range items {
			if emitted[it] {
				continue
			}
			if p := parentOf(it); p == nil || emitted[p] {
				emitted[it] = true
				order = append(order, it)
				progressed = true
			}
		}
		if progressed {
			continue
		}
		// Every remaining item has a parent among the remaining: they are on
		// a cycle or hang below one.
		for _, it := range items {
			if emitted[it] || !onCycle(it, parentOf, len(items)) {
				continue
			}
			it.cycle = true
			emitted[it] = true
			order = append(order, it)
		}
	}
	return order
}

func onCycle(start *item, parentOf func(*item) *item, limit int) bool {
	cur := start
	for i := 0; i <= limit; i++ {
		cur = parentOf(cur)
		if cur == nil {
			return false
		}
		if cur == start {
			return true
		}
	}
	return false
}

// --- parts: order and possible duplicates ----------------------------------

// splitParts divides the part items into those that are templates in their
// final state (processed first, so variants can name them) and the others.
func (r *runner) splitParts(ctx context.Context) (templates, others []*item, err error) {
	for _, it := range r.items[KindParts] {
		isTemplate := false
		switch p := it.payload.(type) {
		case *partCreate:
			isTemplate = !it.failed && p.IsTemplate != nil && *p.IsTemplate
		case *partUpdate:
			switch {
			case it.failed:
			case p.IsTemplate.HasValue():
				isTemplate = p.IsTemplate.Value
			case !p.IsTemplate.Set:
				cur, gerr := r.s.parts.Get(ctx, it.id)
				if gerr != nil && !isNotFound(gerr) {
					return nil, nil, gerr
				}
				isTemplate = gerr == nil && cur.IsTemplate
			}
		}
		it.template = isTemplate
		if isTemplate {
			templates = append(templates, it)
		} else {
			others = append(others, it)
		}
	}
	return templates, others, nil
}

// variantTarget is the create item of this import that the variantOfRef of a
// new part names, nil when there is none.
func (r *runner) variantTarget(it *item) *item {
	p, ok := it.payload.(*partCreate)
	if !ok || p.VariantOfRef == nil {
		return nil
	}
	if t := r.refs[*p.VariantOfRef]; t != nil && t.kind == KindParts {
		return t
	}
	return nil
}

// badVariantRef records invalid_variant on a part item whose variantOfRef can
// never work, and reports whether it did. These are decided from the items as
// given, so that the message does not depend on their order (lookup would say
// that the target is processed later). Refs that name no part are left to
// lookup.
func (r *runner) badVariantRef(it *item, ref *string) bool {
	if ref == nil {
		return false
	}
	t := r.refs[*ref]
	if t == nil || t.kind != KindParts {
		return false
	}
	var msg string
	p, isCreate := t.payload.(*partCreate)
	switch {
	case t == it:
		msg = "a part cannot be a variant of itself"
	case onCycle(it, r.variantTarget, len(r.items[KindParts])):
		msg = "variantOfRef forms a cycle with other parts of this import (variants have one level)"
	case it.template:
		msg = "a template part cannot itself be a variant (variants have one level)"
	case !isCreate || t.undecoded: // its fields are not all known
		return false
	case p.VariantOfRef != nil || p.VariantOfID != nil:
		msg = fmt.Sprintf("ref %q names a part that is itself a variant (variants have one level)", *ref)
	case p.IsTemplate == nil || !*p.IsTemplate:
		msg = fmt.Sprintf("ref %q names a part that is not a template (isTemplate is not true)", *ref)
	default:
		return false
	}
	it.addErr(apierr.CodeInvalidVariant, "variantOfRef", msg)
	return true
}

// possibleDuplicates adds the possible_duplicate warning to every created part
// whose trimmed, case-folded name and category equal those of an existing part
// (any status) or of another created part of the batch. Both sides of a
// pair inside the batch get the warning.
func (r *runner) possibleDuplicates(ctx context.Context) error {
	byCategory := map[string][]*item{}
	byID := map[string]*item{}
	for _, it := range r.items[KindParts] {
		if it.isUpdate || it.failed || it.resultID == "" {
			continue
		}
		byCategory[it.categoryID] = append(byCategory[it.categoryID], it)
		byID[it.resultID] = it
	}
	for catID, created := range byCategory {
		cid, ok := catalog.ParseID(catID)
		if !ok {
			continue
		}
		cur, err := r.s.st.DB.Collection(store.Parts).Find(ctx, bson.D{{Key: "categoryId", Value: cid}},
			options.Find().SetProjection(bson.D{{Key: "name", Value: 1}}).SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return err
		}
		var docs []struct {
			ID   bson.ObjectID `bson:"_id"`
			Name string        `bson:"name"`
		}
		if err := cur.All(ctx, &docs); err != nil {
			return err
		}
		for _, it := range created {
			key := strings.TrimSpace(it.name)
			var existing, inBatch []Match
			for _, d := range docs {
				if d.ID.Hex() == it.resultID || !strings.EqualFold(strings.TrimSpace(d.Name), key) {
					continue
				}
				if other, ok := byID[d.ID.Hex()]; ok {
					inBatch = append(inBatch, Match{Kind: KindParts, Index: idxPtr(other.index), Ref: other.ref})
				} else {
					existing = append(existing, Match{ID: d.ID.Hex()})
				}
			}
			if len(existing)+len(inBatch) == 0 {
				continue
			}
			sort.Slice(inBatch, func(i, j int) bool { return *inBatch[i].Index < *inBatch[j].Index })
			matches := append(existing, inBatch...)
			it.warns = append(it.warns, Warning{
				Code:    CodePossibleDuplicate,
				Message: "another part in the same category has the same name (ignoring case and surrounding spaces)",
				Matches: matches,
			})
		}
	}
	return nil
}
