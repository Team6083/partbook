// Package imports implements the batch import (POST /api/v1/imports): many categories, parameter templates, companies, parts,
// manufacturer parts and supplier parts in one request, checked completely
// before anything is written, and then written all or nothing.
//
// Execution model. A dry run and a real run take the same path (a dry run
// only skips the writes that lock referenced objects): one
// outer MongoDB transaction (store.Store.WithTransaction), inside it a ctx
// from store.WithImport, and the items processed in a fixed dependency order
// by calling the regular service operations (internal/catalog,
// internal/parts, internal/sourcing). Every rule of the single-object
// endpoints therefore applies to imported data unchanged, and an item sees
// the uncommitted writes of the items before it. At the end the transaction
// is aborted (dry run, or any item error) or committed (real run without
// errors). The driver may run the callback again after a transient error, so
// the whole run state is built from scratch inside every attempt.
//
// Two rules keep the transaction alive until the end:
//
//   - A failed write aborts a MongoDB transaction, and every later operation
//     then fails. So before each create or update that could hit a unique
//     index the import asks the database (same case-insensitive collation and
//     the same partial conditions as the index) and reports a per-item
//     duplicate error instead of writing. If a write still fails with a
//     duplicate key (a concurrent writer), the run stops and the whole request
//     fails with 409 duplicate; any other unexpected error fails it with 500.
//   - The services validate before they write, so a business error leaves the
//     transaction usable and is reported for the item. Items that need
//     several writes (a category and its bindings, a part update and its
//     parameter values) are checked as far as possible before the first
//     write; whatever is written before a later step fails stays inside a
//     transaction that is aborted anyway, because any item error aborts the
//     batch. Items that refer to a failed item are reported as failed and
//     never run.
package imports

import (
	"context"
	"encoding/json"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
)

// Kinds of items; they are the top-level keys of the request and the `kind`
// of the report items.
const (
	KindCategories = "categories"
	KindTemplates  = "parameterTemplates"
	KindCompanies  = "companies"
	KindParts      = "parts"
	KindMPs        = "manufacturerParts"
	KindSPs        = "supplierParts"
)

// kindOrder is the order of kinds in the request and in the report. It is not
// the processing order (see runner.run).
var kindOrder = []string{KindCategories, KindTemplates, KindCompanies, KindParts, KindMPs, KindSPs}

// kindLabel names a kind in messages.
var kindLabel = map[string]string{
	KindCategories: "category", KindTemplates: "parameter template", KindCompanies: "company",
	KindParts: "part", KindMPs: "manufacturer part", KindSPs: "supplier part",
}

// Actions of a report item.
const (
	ActionCreate    = "create"
	ActionUpdate    = "update"
	ActionUnchanged = "unchanged"
)

// Codes of report errors and warnings that are not apierr codes.
const (
	CodePossibleDuplicate = "possible_duplicate"
)

// Request is the body of POST /imports. Items are decoded one by one later,
// so that a bad item is reported for itself and not as a bad request.
type Request struct {
	Categories         []json.RawMessage `json:"categories"`
	ParameterTemplates []json.RawMessage `json:"parameterTemplates"`
	Companies          []json.RawMessage `json:"companies"`
	Parts              []json.RawMessage `json:"parts"`
	ManufacturerParts  []json.RawMessage `json:"manufacturerParts"`
	SupplierParts      []json.RawMessage `json:"supplierParts"`
}

func (r *Request) raws(kind string) []json.RawMessage {
	switch kind {
	case KindCategories:
		return r.Categories
	case KindTemplates:
		return r.ParameterTemplates
	case KindCompanies:
		return r.Companies
	case KindParts:
		return r.Parts
	case KindMPs:
		return r.ManufacturerParts
	case KindSPs:
		return r.SupplierParts
	}
	return nil
}

// Count is the total number of items.
func (r *Request) Count() int {
	n := 0
	for _, k := range kindOrder {
		n += len(r.raws(k))
	}
	return n
}

// Service runs imports.
type Service struct {
	st       *store.Store
	cat      *catalog.Service
	parts    *parts.Service
	src      *sourcing.Service
	maxItems int
}

// New returns a Service. maxItems is IMPORT_MAX_ITEMS: a request with more
// items (all kinds together) is refused with 413 payload_too_large.
func New(st *store.Store, cat *catalog.Service, p *parts.Service, src *sourcing.Service, maxItems int) *Service {
	return &Service{st: st, cat: cat, parts: p, src: src, maxItems: maxItems}
}

// errAbort ends the transaction without committing; the report is kept
// outside.
var errAbort = errors.New("import: abort transaction")

// Run checks (dryRun) or checks and writes (not dryRun) the batch and returns
// the report. The report says whether the batch had errors (Report.Failed);
// a real run with errors wrote nothing. A returned error is a failure of the
// request as a whole: 413 for too many items, 409 duplicate when a concurrent
// writer won a unique key between check and write (nothing is written), 412
// version_conflict or 500 for other failures.
func (s *Service) Run(ctx context.Context, actor store.Actor, dryRun bool, req Request) (*Report, error) {
	if n := req.Count(); n > s.maxItems {
		return nil, apierr.PayloadTooLarge("the import has more items than allowed").
			WithDetails("items", n).WithDetails("maxItems", s.maxItems)
	}
	importID := bson.NewObjectID().Hex()
	if dryRun {
		// A preview commits nothing, so it need not make concurrent writers
		// wait on the objects it only refers to.
		ctx = store.WithoutRefLocks(ctx)
	}
	var rep *Report
	err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
		rep = nil
		r := newRunner(s, actor, req)
		// The search texts are computed once, after the last item.
		collecting, texts := search.Collect(ctx)
		if err := r.run(store.WithImport(collecting, importID)); err != nil {
			return err
		}
		rep = r.report(dryRun)
		if dryRun || rep.Failed() {
			return errAbort
		}
		if err := texts.Flush(ctx, s.st); err != nil {
			return err
		}
		rep.ImportID = importID
		created := r.createdIDs()
		rep.CreatedIDs = &created
		return nil
	})
	if err != nil && !errors.Is(err, errAbort) {
		return nil, err
	}
	if rep == nil {
		return nil, apierr.Internal(errors.New("import produced no report"))
	}
	return rep, nil
}
