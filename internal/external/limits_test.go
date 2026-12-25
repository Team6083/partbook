package external_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/sourcing"
)

// chain is n categories, each the child of the one before.
func chain(n int) []external.Category {
	out := make([]external.Category, n)
	for i := range out {
		out[i] = external.Category{Key: fmt.Sprint("c", i), Path: "c", Name: fmt.Sprint("c", i)}
		if i > 0 {
			out[i].Parent = ptr(out[i-1].Key)
		}
	}
	return out
}

func names(n int, prefix string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint(prefix, i)
	}
	return out
}

// atLimits has every nested list at its limit.
func atLimits() external.State {
	s := external.State{
		Categories: chain(external.MaxCategoryDepth),
		Companies: []external.Company{{Key: "co", Path: "co", Name: "Co", IsSupplier: true,
			Aliases: names(sourcing.MaxAliases, "alias ")}},
		Parts: []external.Part{{Key: "p", Path: "p", Name: "p", Category: "c0"}},
	}
	s.ParameterTemplates = []external.ParameterTemplate{{Key: "choice", Path: "t", Name: "choice", Type: "choice",
		Choices: names(external.MaxChoices, "v")}}
	for i := range external.MaxPartParameters {
		k := fmt.Sprint("t", i)
		s.ParameterTemplates = append(s.ParameterTemplates, external.ParameterTemplate{Key: k, Path: "t", Name: k, Type: "text"})
		s.Parts[0].Parameters = append(s.Parts[0].Parameters, external.ParameterValue{Template: k, Value: "x"})
		s.Categories[0].Parameters = append(s.Categories[0].Parameters, external.CategoryParameter{Template: k, Required: ptr(false)})
	}
	return s
}

func TestNestedListLimits(t *testing.T) {
	e := newEnv(t)
	e.apply(atLimits())

	// One entry more each. Those entries would be errors of their own, but are
	// not looked at.
	s := atLimits()
	s.Categories = chain(external.MaxCategoryDepth + 1)
	s.Categories[0].Parameters = append(atLimits().Categories[0].Parameters, external.CategoryParameter{Template: "nothing"})
	s.ParameterTemplates[0].Choices = append(s.ParameterTemplates[0].Choices, " not a choice")
	s.Companies[0].Aliases = append(s.Companies[0].Aliases, "Co")
	s.Parts[0].Parameters = append(s.Parts[0].Parameters, external.ParameterValue{Template: "nothing"})
	// A value that only the choices beyond the limit could judge.
	s.Parts[0].Parameters[0] = external.ParameterValue{Template: "choice", Value: "v1000000"}
	// A change of its own each, which must not show up beside the error.
	s.Categories[0].Name, s.ParameterTemplates[0].Name = "renamed", "renamed"
	s.Companies[0].Name, s.Parts[0].Name = "renamed", "renamed"
	rep := e.refused(s)
	last := fmt.Sprint("c", external.MaxCategoryDepth)
	for _, w := range []struct{ key, field string }{
		{last, "parent"}, {"c0", "parameters"}, {"choice", "choices"}, {"co", "aliases"}, {"p", "parameters"},
	} {
		got := wantError(t, rep, w.key, apierr.CodeInvalidRequest, w.field)
		if got.Details["fieldCode"] != "too_long" {
			t.Errorf("%s: %+v", w.key, got)
		}
	}
	// A cut list is not what was sent, so its record is not compared.
	for _, it := range rep.Items {
		if it.Key != last && (it.Action != "update" || len(it.Changes) > 0) {
			t.Errorf("%s: %s, changes %+v", it.Key, it.Action, it.Changes)
		}
	}
	if rep.Summary.Errors != 5 {
		t.Errorf("%d errors, want 5: %s", rep.Summary.Errors, dumpJSON(rep))
	}
}

// A template this large would not fit in a document of 16 MB.
func TestHugeChoiceList(t *testing.T) {
	e := newEnv(t)
	choices := names(100_000, strings.Repeat("x", 190))
	s := external.State{ParameterTemplates: []external.ParameterTemplate{
		{Key: "t", Path: "t", Name: "t", Type: "choice", Choices: choices}}}
	rep, err := e.ext.Preview(e.ctx, actor, "repo", noLimit, s)
	if err != nil {
		t.Fatal(err)
	}
	wantError(t, rep, "t", apierr.CodeInvalidRequest, "choices")
	e.refused(s)
}

// The work on a record must not grow with the square of its input. Each case
// takes minutes (or gigabytes) if it does.
func TestLargeInputsAreQuick(t *testing.T) {
	aliases := names(200_000, "alias ")
	aliases[0] = "Co"
	for name, c := range map[string]struct {
		state  external.State
		errors int
	}{
		"aliases": {external.State{Companies: []external.Company{
			{Key: "co", Path: "co", Name: "Co", IsSupplier: true, Aliases: aliases}}}, 1},
		"category chain": {external.State{Categories: chain(20_000)}, 20_000 - external.MaxCategoryDepth},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			got := 0
			for _, it := range external.Check("repo", c.state) {
				got += len(it.Errors)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("took %s", d)
			}
			if got != c.errors {
				t.Errorf("%d errors, want %d", got, c.errors)
			}
		})
	}
}

// Values that are equal for the database, though not as strings, are errors of
// their records.
func TestCollationDuplicates(t *testing.T) {
	e := newEnv(t)
	must(e.cat.CreateTemplate(e.ctx, actor, catalog.TemplateCreate{Name: "電阻（mm）", Type: "text"}))(t)
	must(e.src.CreateCompany(e.ctx, actor, sourcing.CompanyCreate{Name: "Ａcme", IsSupplier: true}))(t)
	s := external.State{
		Categories: []external.Category{{Key: "cat", Path: "c", Name: "c"}},
		ParameterTemplates: []external.ParameterTemplate{
			{Key: "stored", Path: "t", Name: "電阻(mm)", Type: "text"},
			{Key: "area", Path: "t", Name: "m²", Type: "text"}, {Key: "area2", Path: "t", Name: "m2", Type: "text"},
		},
		Companies: []external.Company{
			{Key: "acme", Path: "co", Name: "Acme", IsSupplier: true},
			{Key: "ti", Path: "co", Name: "Texas Instruments", IsSupplier: true, IsManufacturer: true},
			{Key: "ti2", Path: "co", Name: "Texas\u00a0Instruments", IsSupplier: true},
		},
		Parts: []external.Part{{Key: "p", Path: "p", Name: "p", Category: "cat",
			ManufacturerParts: []external.ManufacturerPart{
				{Key: "m1", Company: "ti", MPN: "LM358－N"}, {Key: "m2", Company: "ti", MPN: "LM358-N"}},
			SupplierParts: []external.SupplierPart{
				{Key: "s1", Company: "ti", SKU: ptr("A\u200b1")}, {Key: "s2", Company: "ti", SKU: ptr("A1")}},
		}},
	}
	preview, err := e.ext.Preview(e.ctx, actor, "repo", noLimit, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, rep := range []*external.Report{preview, e.refused(s)} {
		for _, w := range []struct{ key, field string }{
			{"stored", "name"}, {"area2", "name"}, {"acme", "name"}, {"ti2", "name"}, {"m2", "mpn"}, {"s2", "sku"},
		} {
			wantError(t, rep, w.key, apierr.CodeDuplicate, w.field)
		}
		// An MPN and a SKU name the company too.
		if rep.Summary.Errors != 8 {
			t.Errorf("%d errors, want 8: %s", rep.Summary.Errors, dumpJSON(rep))
		}
	}
}
