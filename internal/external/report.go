package external

import (
	"cmp"
	"slices"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/store"
)

// The actions of a record besides the store's: it is already as desired, or it
// takes over an object that partbook manages (see Adopt).
const (
	ActionUnchanged = "unchanged"
	ActionAdopt     = "adopt"
)

// Report is the outcome of a Preview or an Apply.
type Report struct {
	Source string `json:"source"`
	// BaseVersion is the source's version before the run, Version after it:
	// one more only when an apply changed something.
	BaseVersion int     `json:"baseVersion"`
	Version     int     `json:"version"`
	DryRun      bool    `json:"dryRun"`
	Summary     Summary `json:"summary"`
	// Removals is the deactivations plus the deletes of the summary; an apply
	// with more than MaxRemovals is refused.
	Removals    int `json:"removals"`
	MaxRemovals int `json:"maxRemovals"`
	// Items lists every record that changes or has an error, deactivations and
	// deletes first.
	Items []Item `json:"items"`
}

// Failed reports whether any item has an error; nothing was written then.
func (r *Report) Failed() bool { return r.Summary.Errors > 0 }

// FailureError turns the report of a failed Apply into the API error of the
// request: 400 invalid_request with the items that have errors in
// details.items and the summary in details.summary.
func (r *Report) FailureError() *apierr.Error {
	items := []Item{}
	for _, it := range r.Items {
		if len(it.Errors) > 0 {
			items = append(items, it)
		}
	}
	return apierr.InvalidRequest("the state has errors; nothing was written").
		WithDetails("items", items).WithDetails("summary", r.Summary)
}

// Summary counts the records without errors by action, and all errors.
type Summary struct {
	Create     int `json:"create"`
	Adopt      int `json:"adopt"`
	Update     int `json:"update"`
	Activate   int `json:"activate"`
	Deactivate int `json:"deactivate"`
	Delete     int `json:"delete"`
	Unchanged  int `json:"unchanged"`
	Errors     int `json:"errors"`
}

// Item is the outcome for one record. Kind is one of the imports.Kind values.
type Item struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	Path string `json:"path"`
	// ID is omitted for a record that has no object: not created (preview or
	// failed run), or an adoption that did not get one.
	ID     string `json:"id,omitempty"`
	Action string `json:"action"`
	// Changes are in the vocabulary of the input: keys, not ids. Empty for a
	// create, whose changes would only repeat the input.
	Changes []store.Change      `json:"changes"`
	Errors  []imports.ItemError `json:"errors"`
}

var kindRank = map[string]int{
	imports.KindCategories: 0, imports.KindTemplates: 1, imports.KindCompanies: 2,
	imports.KindParts: 3, imports.KindMPs: 4, imports.KindSPs: 5,
}

var actionRank = map[string]int{store.ActionDeactivate: 0, store.ActionDelete: 1}

func rankOf(action string) int {
	if r, ok := actionRank[action]; ok {
		return r
	}
	return len(actionRank)
}

func (r *run) report(baseVersion int, dryRun bool) *Report {
	rep := &Report{Source: r.source, BaseVersion: baseVersion, Version: baseVersion, DryRun: dryRun, Items: []Item{}}
	failed := r.failed()
	for _, o := range r.objects {
		rep.Summary.Errors += len(o.errs)
		if len(o.errs) == 0 {
			switch o.action {
			case store.ActionCreate:
				rep.Summary.Create++
			case ActionAdopt:
				rep.Summary.Adopt++
			case store.ActionUpdate:
				rep.Summary.Update++
			case store.ActionActivate:
				rep.Summary.Activate++
			case store.ActionDeactivate:
				rep.Summary.Deactivate++
			case store.ActionDelete:
				rep.Summary.Delete++
			default:
				rep.Summary.Unchanged++
				continue
			}
		}
		it := Item{Kind: o.kind, Key: o.key, Path: o.path, Action: o.action, Changes: o.changes, Errors: o.errs}
		if o.adopting && o.adopted || !o.adopting && (o.action != store.ActionCreate || !dryRun && !failed) {
			it.ID = o.id.Hex()
		}
		if it.Changes == nil {
			it.Changes = []store.Change{}
		}
		if it.Errors == nil {
			it.Errors = []imports.ItemError{}
		}
		rep.Items = append(rep.Items, it)
	}
	rep.Removals = rep.Summary.Deactivate + rep.Summary.Delete
	slices.SortStableFunc(rep.Items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(rankOf(a.Action), rankOf(b.Action)),
			cmp.Compare(kindRank[a.Kind], kindRank[b.Kind]), cmp.Compare(a.Key, b.Key))
	})
	return rep
}
