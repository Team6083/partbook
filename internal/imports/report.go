package imports

import (
	"fmt"
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
)

// Report is the response of POST /imports.
type Report struct {
	DryRun  bool         `json:"dryRun"`
	Summary Summary      `json:"summary"`
	Items   []ItemReport `json:"items"`
	// ImportID and CreatedIDs are set only by a successful real run.
	ImportID   string             `json:"importId,omitempty"`
	CreatedIDs *map[string]string `json:"createdIds,omitempty"`
}

// Failed reports whether any item has an error.
func (r *Report) Failed() bool { return r.Summary.Errors > 0 }

// FailureError turns the report of a failed real run into the API error of the
// request: 412 version_conflict when any item has a version mismatch, else 428
// if_match_required when an update item lacks its version, else 400
// invalid_request. The per-item results are in details.items and the summary
// in details.summary.
func (r *Report) FailureError() *apierr.Error {
	var conflict, missing bool
	for _, it := range r.Items {
		for _, e := range it.Errors {
			switch e.Code {
			case apierr.CodeVersionConflict:
				conflict = true
			case apierr.CodeIfMatchRequired:
				missing = true
			}
		}
	}
	var e *apierr.Error
	switch {
	case conflict:
		e = apierr.New(http.StatusPreconditionFailed, apierr.CodeVersionConflict,
			"an update item's version does not match the current version; nothing was written")
	case missing:
		e = apierr.IfMatchRequired("an update item has no version; nothing was written")
	default:
		e = apierr.InvalidRequest("the import has errors; nothing was written")
	}
	return e.WithDetails("items", r.Items).WithDetails("summary", r.Summary)
}

// KindSummary counts the items of one kind that have no error.
type KindSummary struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Unchanged int `json:"unchanged"`
}

// Summary counts per kind (only items without errors) and the total number of
// errors and warnings.
type Summary struct {
	Categories         KindSummary `json:"categories"`
	ParameterTemplates KindSummary `json:"parameterTemplates"`
	Companies          KindSummary `json:"companies"`
	Parts              KindSummary `json:"parts"`
	ManufacturerParts  KindSummary `json:"manufacturerParts"`
	SupplierParts      KindSummary `json:"supplierParts"`
	Errors             int         `json:"errors"`
	Warnings           int         `json:"warnings"`
}

func (s *Summary) kind(kind string) *KindSummary {
	switch kind {
	case KindCategories:
		return &s.Categories
	case KindTemplates:
		return &s.ParameterTemplates
	case KindCompanies:
		return &s.Companies
	case KindParts:
		return &s.Parts
	case KindMPs:
		return &s.ManufacturerParts
	}
	return &s.SupplierParts
}

// ItemReport is the outcome for one item.
type ItemReport struct {
	Kind  string `json:"kind"`
	Index int    `json:"index"`
	// Ref is the item's ref (create items), ID the id of an update item.
	Ref      string      `json:"ref,omitempty"`
	ID       string      `json:"id,omitempty"`
	Action   string      `json:"action"`
	Errors   []ItemError `json:"errors"`
	Warnings []Warning   `json:"warnings"`
}

// ItemError is one problem of an item. Code is an API error code
// (invalid_request, duplicate, blocked_by_dependency, ...); Field names the
// JSON field of the item when there is one.
type ItemError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Field   string         `json:"field,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// Warning never blocks the import.
type Warning struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Matches []Match `json:"matches,omitempty"`
}

// Match names the other object of a possible_duplicate: an existing one by
// id, a batch item by kind, index and ref.
type Match struct {
	ID    string `json:"id,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Index *int   `json:"index,omitempty"`
	Ref   string `json:"ref,omitempty"`
}

// ToItemErrors converts an API error into report errors: one per field error
// of an invalid_request (its details.fieldCode holds the field error code),
// otherwise one carrying the error's details. mapField renames the fields the
// service reports (xxxId) to the ones the item used (xxxRef or a key).
func ToItemErrors(e *apierr.Error, mapField func(string) string) []ItemError {
	var out []ItemError
	if fields, ok := e.Details["fields"].([]apierr.FieldError); ok {
		for _, fe := range fields {
			out = append(out, ItemError{
				Code: e.Code, Message: fe.Message, Field: mapField(fe.Field),
				Details: map[string]any{"fieldCode": fe.Code},
			})
		}
	}
	if len(out) > 0 {
		return out
	}
	var details map[string]any
	for k, v := range e.Details {
		if k == "fields" {
			continue
		}
		if details == nil {
			details = map[string]any{}
		}
		details[k] = v
	}
	return []ItemError{{Code: e.Code, Message: e.Message, Details: details}}
}

// item is one entry of the request while it is processed.
type item struct {
	kind  string
	index int
	// ref is the item's ref (create items; empty when it has none or when it
	// repeats another item's ref).
	ref      string
	isUpdate bool
	id       string // update items: the object id
	version  int    // update items: the version given
	payload  payload

	action string
	errs   []ItemError
	warns  []Warning
	failed bool // has an error: dependents are refused
	done   bool // processed (successfully or not)

	// Result of a successful run.
	resultID      string
	resultVersion int

	// For possible_duplicate: name and category of a created part.
	name, categoryID string

	cycle     bool              // categories: part of a parentRef cycle
	template  bool              // parts: a template in its final state
	undecoded bool              // the payload was not decoded completely
	renames   map[string]string // service field name -> field the item used
}

func newItem(kind string, index int) *item {
	return &item{kind: kind, index: index, action: ActionCreate, renames: map[string]string{}}
}

func (it *item) addErr(code, field, msg string) {
	it.errs = append(it.errs, ItemError{Code: code, Message: msg, Field: field})
	it.failed = true
}

func (it *item) invalid(field, msg string) { it.addErr(apierr.CodeInvalidRequest, field, msg) }

// outOfRange is invalid for a number outside its allowed range.
func (it *item) outOfRange(field, msg string) {
	it.invalid(field, msg)
	it.errs[len(it.errs)-1].Details = map[string]any{"fieldCode": domain.FieldOutOfRange}
}

func (it *item) addAPI(e *apierr.Error, mapField func(string) string) {
	if mapField == nil {
		mapField = it.mapField
	}
	it.errs = append(it.errs, ToItemErrors(e, mapField)...)
	it.failed = true
}

func (it *item) mapField(f string) string {
	if to, ok := it.renames[f]; ok {
		return to
	}
	return f
}

// created records the result of a successful create.
func (it *item) created(id string, version int) {
	it.resultID, it.resultVersion = id, version
}

// updated records the result of a successful update; an update that left the
// version unchanged did nothing.
func (it *item) updated(id string, version int) {
	it.resultID, it.resultVersion = id, version
	if version == it.version {
		it.action = ActionUnchanged
	}
}

func idxPtr(i int) *int { return &i }

func (r *runner) report(dryRun bool) *Report {
	rep := &Report{DryRun: dryRun, Items: []ItemReport{}}
	for _, kind := range kindOrder {
		for _, it := range r.items[kind] {
			ir := ItemReport{Kind: kind, Index: it.index, Ref: it.ref, Action: it.action,
				Errors: it.errs, Warnings: it.warns}
			if it.isUpdate {
				ir.ID = it.id
			}
			if ir.Errors == nil {
				ir.Errors = []ItemError{}
			}
			if ir.Warnings == nil {
				ir.Warnings = []Warning{}
			}
			rep.Items = append(rep.Items, ir)
			rep.Summary.Errors += len(it.errs)
			rep.Summary.Warnings += len(it.warns)
			if len(it.errs) > 0 {
				continue
			}
			ks := rep.Summary.kind(kind)
			switch it.action {
			case ActionCreate:
				ks.Create++
			case ActionUpdate:
				ks.Update++
			default:
				ks.Unchanged++
			}
		}
	}
	return rep
}

// createdIDs maps the ref of every created item to its new id.
func (r *runner) createdIDs() map[string]string {
	out := map[string]string{}
	for _, kind := range kindOrder {
		for _, it := range r.items[kind] {
			if it.ref != "" && !it.isUpdate && !it.failed && it.resultID != "" {
				out[it.ref] = it.resultID
			}
		}
	}
	return out
}

// lookup resolves a ref to the id of the item it names, which must have
// been created successfully before; msg is the problem otherwise.
func (r *runner) lookup(ref, want string) (id, msg string) {
	t, ok := r.refs[ref]
	switch {
	case !ok:
		return "", fmt.Sprintf("ref %q does not name any item of this import", ref)
	case t.kind != want:
		return "", fmt.Sprintf("ref %q names a %s item, but a %s is needed here", ref, kindLabel[t.kind], kindLabel[want])
	case t.failed:
		return "", fmt.Sprintf("ref %q names an item that has errors", ref)
	case !t.done:
		return "", fmt.Sprintf("ref %q names an item that is processed later; items are processed in the order parameterTemplates, categories, companies, template parts, other parts, manufacturerParts, supplierParts", ref)
	}
	return t.resultID, ""
}
