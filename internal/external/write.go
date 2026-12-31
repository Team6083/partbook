package external

import (
	"context"
	"reflect"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// planRemovals adds what the source owns and the state no longer has: parts,
// manufacturer parts and supplier parts are deactivated (inactive ones are
// left alone), the others deleted.
func (r *run) planRemovals() {
	remove := func(kind, action string, doc store.Doc) *object {
		m := doc.Common()
		o := &object{kind: kind, key: m.ManagedBy.Key, path: m.ManagedBy.Path, id: m.ID, action: action}
		r.objects = append(r.objects, o)
		r.removed[m.ID] = true
		return o
	}
	for _, d := range inOrder(r.stored.categories) {
		if !r.desired[d.ID] {
			o := remove(imports.KindCategories, store.ActionDelete, d)
			r.removedCategories = append(r.removedCategories, &categoryObj{object: o, old: d, oldRows: r.stored.rows[d.ID]})
		}
	}
	for _, d := range inOrder(r.stored.templates) {
		if !r.desired[d.ID] {
			o := remove(imports.KindTemplates, store.ActionDelete, d)
			r.removedTemplates = append(r.removedTemplates, &templateObj{object: o, old: d})
		}
	}
	for _, d := range inOrder(r.stored.companies) {
		if !r.desired[d.ID] {
			o := remove(imports.KindCompanies, store.ActionDelete, d)
			r.removedCompanies = append(r.removedCompanies, &companyObj{object: o, old: d})
		}
	}
	for _, d := range inOrder(r.stored.parts) {
		if !r.desired[d.ID] && d.Status == store.StatusActive {
			next := *d
			next.Status = store.StatusInactive
			o := remove(imports.KindParts, store.ActionDeactivate, d)
			r.parts = append(r.parts, &partObj{object: o, old: d, doc: &next})
		}
	}
	for _, d := range inOrder(r.stored.mps) {
		if !r.desired[d.ID] && d.Status == store.StatusActive {
			next := *d
			next.Status = store.StatusInactive
			o := remove(imports.KindMPs, store.ActionDeactivate, d)
			r.mps = append(r.mps, &mpObj{object: o, old: d, doc: &next})
		}
	}
	for _, d := range inOrder(r.stored.sps) {
		if !r.desired[d.ID] && d.Status == store.StatusActive {
			next := *d
			next.Status = store.StatusInactive
			o := remove(imports.KindSPs, store.ActionDeactivate, d)
			r.sps = append(r.sps, &spObj{object: o, old: d, doc: &next})
		}
	}
}

// inOrder returns the documents by id.
func inOrder[T any](m map[bson.ObjectID]*T) []*T {
	ids := make([]bson.ObjectID, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, compareIDs)
	out := make([]*T, len(ids))
	for i, id := range ids {
		out[i] = m[id]
	}
	return out
}

// viewChanges are the audited changes from old to next.
func viewChanges(old, next store.Doc) ([]store.Change, error) {
	before, err := store.Snapshot(old.AuditView())
	if err != nil {
		return nil, err
	}
	after, err := store.Snapshot(next.AuditView())
	if err != nil {
		return nil, err
	}
	// Derived: a category whose only change is this one is not written.
	delete(before, "ancestorIds")
	delete(after, "ancestorIds")
	return store.DiffSnapshots(before, after), nil
}

// settle sets the action of a desired record (a removed one has it already)
// and its changes in the vocabulary of the input. old and next are nil when
// absent.
func (r *run) settle(o *object, old, next store.Doc, oldRows, rows []catalog.CategoryParameter) error {
	switch {
	case o.action != "": // removal
	case o.adopting:
		o.action = ActionAdopt
		if old == nil {
			return nil // it failed: there is nothing to compare with
		}
		// Only differences in content are changes: compare as if the source
		// managed the object already.
		m := old.Common()
		defer func(by *store.ManagedBy) { m.ManagedBy = by }(m.ManagedBy)
		m.ManagedBy = next.Common().ManagedBy
	case old == nil:
		o.action = store.ActionCreate
		return nil // the report has no changes for a create
	default:
		changes, err := viewChanges(old, next)
		if err != nil {
			return err
		}
		status, _ := old.(store.StatusDoc)
		switch {
		case status != nil && status.CurrentStatus() == store.StatusInactive:
			o.action = store.ActionActivate
		case o.truncated || len(changes) > 0 || !reflect.DeepEqual(catalog.BindingList(oldRows), catalog.BindingList(rows)):
			o.action = store.ActionUpdate
		default:
			o.action = ActionUnchanged
			return nil
		}
	}
	if o.truncated {
		return nil
	}
	var before, after any
	if old != nil {
		before = r.names.record(old, oldRows)
	}
	if next != nil {
		after = r.names.record(next, rows)
	}
	// The report compares content only. For a delete it therefore lists less
	// than the audit event, which store.WriteManaged builds with
	// store.DiffDelete and which also keeps createdAt, createdBy, updatedAt,
	// updatedBy and version.
	var err error
	o.changes, err = store.Diff(before, after)
	return err
}

// docOf turns a typed pointer into a store.Doc that is nil when it is.
func docOf[T any, P interface {
	*T
	store.Doc
}](d P) store.Doc {
	if d == nil {
		return nil
	}
	return d
}

func (r *run) plan() error {
	for _, c := range slices.Concat(r.categories, r.removedCategories) {
		if err := r.settle(c.object, docOf(c.old), docOf(c.doc), c.oldRows, c.rows); err != nil {
			return err
		}
	}
	for _, t := range slices.Concat(r.templates, r.removedTemplates) {
		if err := r.settle(t.object, docOf(t.old), docOf(t.doc), nil, nil); err != nil {
			return err
		}
	}
	for _, c := range slices.Concat(r.companies, r.removedCompanies) {
		if err := r.settle(c.object, docOf(c.old), docOf(c.doc), nil, nil); err != nil {
			return err
		}
	}
	for _, p := range r.parts {
		if err := r.settle(p.object, docOf(p.old), docOf(p.doc), nil, nil); err != nil {
			return err
		}
	}
	for _, m := range r.mps {
		if err := r.settle(m.object, docOf(m.old), docOf(m.doc), nil, nil); err != nil {
			return err
		}
	}
	for _, s := range r.sps {
		if err := r.settle(s.object, docOf(s.old), docOf(s.doc), nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// parked returns a temporary unique value.
func parked() string { return "~parked~" + bson.NewObjectID().Hex() }

// rowWrites are the changes of binding rows.
type rowWrites struct {
	drop    []bson.ObjectID
	replace []catalog.CategoryParameter
	insert  []any
}

func (w *rowWrites) add(actor store.Actor, old, rows []catalog.CategoryParameter) {
	keep := map[bson.ObjectID]catalog.CategoryParameter{}
	for _, row := range rows {
		keep[row.TemplateID] = row
	}
	have := map[bson.ObjectID]bool{}
	for _, o := range old {
		have[o.TemplateID] = true
		switch row, ok := keep[o.TemplateID]; {
		case !ok:
			w.drop = append(w.drop, o.ID)
		case row.Required != o.Required:
			row.Touch(actor)
			w.replace = append(w.replace, row)
		}
	}
	for _, row := range rows {
		if !have[row.TemplateID] {
			row.Init(actor)
			w.insert = append(w.insert, row)
		}
	}
}

// write stores every change, one write and one audit event per document.
func (r *run) write(ctx context.Context) (changed bool, err error) {
	var writes []store.ManagedWrite
	var rows rowWrites
	// add queues the write of o. park is the temporary value of its unique
	// fields, set when the document holds them and is about to change them.
	add := func(o *object, k store.Kind, old, next store.Doc, keyChanged bool, park bson.D, extra store.Extra) {
		if o.action == ActionUnchanged {
			return
		}
		w := store.ManagedWrite{Kind: k, Action: o.action, Before: old, After: next, Extra: extra}
		if o.action == ActionAdopt {
			// Audited as the update it is; managedBy is among the changes.
			w.Action, w.Adopt = store.ActionUpdate, true
		}
		if o.rewrites() && keyChanged {
			w.Park = park
		}
		writes = append(writes, w)
	}

	for _, c := range slices.Concat(r.categories, r.removedCategories) {
		if c.action == ActionUnchanged {
			if !slices.Equal(c.old.AncestorIDs, c.doc.AncestorIDs) {
				r.ancestors[c.id] = c.doc.AncestorIDs
			}
			continue
		}
		var t store.Transition
		switch c.action {
		case store.ActionCreate:
			if len(c.rows) > 0 {
				t.After = catalog.BindingList(c.rows)
			}
		case store.ActionDelete:
			if len(c.oldRows) > 0 {
				t.Before = catalog.BindingList(c.oldRows)
			}
		default:
			t.Before, t.After = catalog.BindingList(c.oldRows), catalog.BindingList(c.rows)
		}
		keyChanged := c.rewrites() && (parentOf(c.old) != parentOf(c.doc) || c.old.Name != c.doc.Name)
		add(c.object, catalog.CategoryKind, docOf(c.old), docOf(c.doc), keyChanged,
			bson.D{{Key: "name", Value: parked()}}, store.Extra{"parameters": t})
		rows.add(r.actor, c.oldRows, c.rows)
	}
	for _, t := range slices.Concat(r.templates, r.removedTemplates) {
		keyChanged := t.rewrites() && t.old.Name != t.doc.Name
		add(t.object, catalog.TemplateKind, docOf(t.old), docOf(t.doc), keyChanged,
			bson.D{{Key: "name", Value: parked()}}, nil)
	}
	for _, c := range slices.Concat(r.companies, r.removedCompanies) {
		keyChanged := c.rewrites() && !slices.Equal(c.old.NameKeys, c.doc.NameKeys)
		name := parked()
		add(c.object, sourcing.CompanyKind, docOf(c.old), docOf(c.doc), keyChanged,
			bson.D{{Key: "name", Value: name}, {Key: "nameKeys", Value: []string{name}}}, nil)
	}
	for _, p := range r.parts {
		add(p.object, parts.PartKind, docOf(p.old), docOf(p.doc), false, nil, nil)
	}
	for _, m := range r.mps {
		keyChanged := m.rewrites() && (m.old.CompanyID != m.doc.CompanyID || m.old.MPN != m.doc.MPN)
		add(m.object, sourcing.ManufacturerPartKind, docOf(m.old), docOf(m.doc), keyChanged,
			bson.D{{Key: "mpn", Value: parked()}}, nil)
	}
	for _, s := range r.sps {
		keyChanged := s.rewrites() && (s.old.CompanyID != s.doc.CompanyID || !equalPtr(s.old.SKU, s.doc.SKU))
		add(s.object, sourcing.SupplierPartKind, docOf(s.old), docOf(s.doc), keyChanged,
			bson.D{{Key: "sku", Value: nil}}, nil)
	}

	if len(writes) == 0 && len(r.ancestors) == 0 {
		return false, nil
	}
	if err := r.st.WriteManaged(ctx, r.actor, r.source, writes); err != nil {
		return false, err
	}
	if err := r.writeRows(ctx, rows); err != nil {
		return false, err
	}
	return true, r.st.SetAncestorIDs(ctx, r.ancestors)
}

// refreshSearch brings up to date the search texts that the writes of the run
// changed, also those of parts the source does not manage. Only an apply does
// it: a preview writes nothing that stays.
func (r *run) refreshSearch(ctx context.Context) error {
	ctx, texts := search.Collect(ctx)
	var ids []bson.ObjectID
	for _, p := range r.parts {
		if p.action != ActionUnchanged {
			ids = append(ids, p.id)
		}
	}
	// Both the part a number belonged to and the one it belongs to.
	for _, m := range r.mps {
		if m.action == ActionUnchanged {
			continue
		}
		for _, d := range []*sourcing.ManufacturerPart{m.old, m.doc} {
			if d != nil {
				ids = append(ids, d.PartID)
			}
		}
	}
	for _, s := range r.sps {
		if s.action == ActionUnchanged {
			continue
		}
		for _, d := range []*sourcing.SupplierPart{s.old, s.doc} {
			if d != nil {
				ids = append(ids, d.PartID)
			}
		}
	}
	if err := search.Refresh(ctx, r.st, ids...); err != nil {
		return err
	}
	for _, c := range r.companies {
		if c.action != ActionUnchanged && c.old != nil && (c.old.Name != c.doc.Name || !slices.Equal(c.old.Aliases, c.doc.Aliases)) {
			if err := search.RefreshCompanies(ctx, r.st, c.id); err != nil {
				return err
			}
		}
	}
	return texts.Flush(ctx, r.st)
}

func (r *run) writeRows(ctx context.Context, w rowWrites) error {
	coll := r.st.DB.Collection(store.CategoryParameters)
	for chunk := range slices.Chunk(w.drop, inChunk) {
		if _, err := coll.DeleteMany(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: chunk}}}}); err != nil {
			return err
		}
	}
	for _, row := range w.replace {
		if _, err := coll.ReplaceOne(ctx, bson.D{{Key: "_id", Value: row.ID}}, row); err != nil {
			return err
		}
	}
	if len(w.insert) == 0 {
		return nil
	}
	_, err := coll.InsertMany(ctx, w.insert)
	return err
}
