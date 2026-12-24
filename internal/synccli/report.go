package synccli

// Text output of reports and API errors.

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/syncrepo"
)

var kindLabels = map[string]string{
	imports.KindCategories: "category", imports.KindTemplates: "parameter template", imports.KindCompanies: "company",
	imports.KindParts: "part", imports.KindMPs: "manufacturer part", imports.KindSPs: "supplier part",
}

func kindLabel(kind string) string {
	if l, ok := kindLabels[kind]; ok {
		return l
	}
	return kind
}

// itemProblems are the errors of report items as problems of the files.
func itemProblems(items []external.Item) []syncrepo.Problem {
	var out []syncrepo.Problem
	for _, it := range items {
		for _, e := range it.Errors {
			msg := e.Message + " (" + e.Code + ")"
			if b := blockersText(e.Details["blockers"]); b != "" {
				msg += "; blocked by " + b
			}
			out = append(out, syncrepo.Problem{Path: it.Path, Key: it.Key, Field: e.Field, Message: msg})
		}
	}
	return out
}

// blockersText describes details.blockers, "" when v is not that.
func blockersText(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var list []apierr.Blocker
	if json.Unmarshal(raw, &list) != nil {
		return ""
	}
	var out []string
	for _, b := range list {
		var sample []string
		for _, s := range b.Sample {
			sample = append(sample, s.Label+" ("+s.ID+")")
		}
		if b.Count > len(b.Sample) {
			sample = append(sample, "…")
		}
		out = append(out, show(b.Count)+" × "+b.ObjectType+": "+strings.Join(sample, ", "))
	}
	return strings.Join(out, "; ")
}

func printProblems(w io.Writer, problems []syncrepo.Problem) {
	for _, p := range problems {
		printf(w, "%s\n", clean(p.String()))
	}
}

func counts(s external.Summary) string {
	return "create " + show(s.Create) + ", adopt " + show(s.Adopt) + ", update " + show(s.Update) + ", activate " + show(s.Activate) +
		", deactivate " + show(s.Deactivate) + ", delete " + show(s.Delete) + ", unchanged " + show(s.Unchanged) +
		", errors " + show(s.Errors)
}

// The actions in the order they are printed: what removes data first, then the
// errors, then what takes objects over, then the rest.
var (
	removalActions = []string{store.ActionDeactivate, store.ActionDelete}
	otherActions   = []string{external.ActionAdopt, store.ActionUpdate, store.ActionActivate, store.ActionCreate}
)

func printReport(w io.Writer, rep *external.Report) {
	verb := "applied"
	if rep.DryRun {
		verb = "preview"
	}
	printf(w, "source %s, version %d: %s\n%s\nremovals: %d (maximum %d)\n",
		clean(rep.Source), rep.BaseVersion, verb, counts(rep.Summary), rep.Removals, rep.MaxRemovals)
	for _, action := range removalActions {
		printAction(w, rep, action)
	}
	if problems := itemProblems(rep.Items); len(problems) > 0 {
		printf(w, "\nerrors:\n")
		printProblems(w, problems)
	}
	for _, action := range otherActions {
		printAction(w, rep, action)
	}
}

// printAction lists the items of an action. One with errors is only listed
// when it is a removal.
func printAction(w io.Writer, rep *external.Report, action string) {
	first := true
	for _, it := range rep.Items {
		if it.Action != action || len(it.Errors) > 0 && !removes(action) {
			continue
		}
		if first {
			printf(w, "\n%s:\n", action)
			first = false
		}
		printf(w, "  %s: [%s] (%s)\n", clean(it.Path), clean(it.Key), kindLabel(it.Kind))
		for _, c := range it.Changes {
			if !removes(action) {
				printf(w, "      %s: %s -> %s\n", clean(c.Field), show(c.From), show(c.To))
			}
		}
	}
}

func removes(action string) bool {
	return action == store.ActionDeactivate || action == store.ActionDelete
}

// detail decodes one detail of an API error into out.
func (e *apiError) detail(name string, out any) bool {
	raw, ok := e.Details[name]
	return ok && json.Unmarshal(raw, out) == nil
}

// printAPIError prints the error with its details in readable form.
func printAPIError(w io.Writer, e *apiError) {
	printf(w, "the server refused: %s\n", clean(e.Error()))
	rest := maps.Clone(e.Details)
	var fields []apierr.FieldError
	if e.detail("fields", &fields) {
		delete(rest, "fields")
		for _, f := range fields {
			printf(w, "  %s: %s (%s)\n", clean(f.Field), clean(f.Message), clean(f.Code))
		}
	}
	var items []external.Item
	if e.detail("items", &items) {
		delete(rest, "items")
		delete(rest, "summary") // repeats what the items say
		printProblems(w, itemProblems(items))
	}
	var blockers any
	if e.detail("blockers", &blockers) {
		if text := blockersText(blockers); text != "" {
			delete(rest, "blockers")
			printf(w, "  blocked by %s\n", clean(text))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(rest)) {
		printf(w, "  %s: %s\n", clean(k), clean(string(rest[k])))
	}
}
