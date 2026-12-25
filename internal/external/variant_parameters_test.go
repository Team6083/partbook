package external_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/parts"
)

func TestVariantParametersInTheState(t *testing.T) {
	for name, c := range map[string]struct {
		change     func(*external.State)
		key, field string
	}{
		"not a template part": {func(s *external.State) { part(s, "r-10k").VariantParameters = []string{"package"} }, "r-10k", "variantParameters"},
		"unknown key": {func(s *external.State) {
			part(s, "r-template").VariantParameters = []string{"resistance", "nope"}
		}, "r-template", "variantParameters[1]"},
		"repeated": {func(s *external.State) {
			part(s, "r-template").VariantParameters = []string{"resistance", "resistance"}
		}, "r-template", "variantParameters[1]"},
		"not bound":                   {func(s *external.State) { s.Categories[1].Parameters = s.Categories[1].Parameters[1:] }, "r-template", "variantParameters[0]"},
		"template part's value":       {func(s *external.State) { part(s, "r-template").VariantParameters = []string{"resistance", "package"} }, "r-template", "parameters[0].template"},
		"unlisted value of a variant": {func(s *external.State) { part(s, "r-template").VariantParameters = nil }, "r-10k", "parameters[0].template"},
	} {
		s := base()
		c.change(&s)
		var found bool
		for _, it := range external.Check("repo", s) {
			for _, e := range it.Errors {
				found = found || it.Key == c.key && e.Field == c.field && e.Code == apierr.CodeInvalidRequest
			}
		}
		if !found {
			t.Errorf("%s: %s", name, dumpJSON(external.Check("repo", s)))
		}
	}
	data, err := json.Marshal(external.Part{})
	if err != nil || strings.Contains(string(data), "variantParameters") {
		t.Errorf("an empty list must be left out: %s %v", data, err)
	}
}

// Data that partbook manages blocks what the source would take from it.
func TestVariantParametersOutside(t *testing.T) {
	e := newEnv(t)
	s := base()
	e.apply(s)
	ctx := context.Background()

	v := must(e.parts.Create(ctx, actor, parts.PartCreate{Name: "mine", CategoryID: e.id("resistors").Hex(), VariantOfID: ptr(e.id("r-template").Hex()),
		Parameters: []parts.ParameterInput{{TemplateID: e.id("resistance").Hex(), Value: "1", Unit: ptr("ohm")}}}))(t)
	unlist := base()
	part(&unlist, "r-template").VariantParameters = nil
	part(&unlist, "r-10k").Parameters = nil
	wantError(t, e.refused(unlist), "r-template", apierr.CodeBlocked, "")
	if _, err := e.parts.DeleteParameter(ctx, actor, v.ID, e.id("resistance").Hex(), 1); err != nil {
		t.Fatal(err)
	}
	if rep := e.apply(unlist); !strings.Contains(dumpJSON(rep), "variantParameters[0]") {
		t.Errorf("report %s", dumpJSON(rep))
	}
	e.apply(s)

	sub := must(e.cat.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "sub", ParentID: ptr(e.id("resistors").Hex())}))(t)
	must(e.parts.Create(ctx, actor, parts.PartCreate{Name: "theirs", CategoryID: sub.ID.Hex(), IsTemplate: ptr(true),
		VariantParameters: []string{e.id("package").Hex()}}))(t)
	unbind := base()
	unbind.Categories[1].Parameters = unbind.Categories[1].Parameters[:1]
	part(&unbind, "r-template").Parameters = nil
	wantError(t, e.refused(unbind), "resistors", apierr.CodeBlocked, "")

	// Another category of the chain that binds it keeps it effective: the
	// source's parent, or partbook's own subcategory.
	viaParent := base()
	viaParent.Categories[0].Parameters = []external.CategoryParameter{{Template: "package", Required: ptr(false)}}
	viaParent.Categories[1].Parameters = viaParent.Categories[1].Parameters[:1]
	e.apply(viaParent)
	// Moving away from that parent loses it again.
	moved := viaParent
	moved.Categories = append([]external.Category{}, viaParent.Categories...)
	moved.Categories[1].Parent = nil
	wantError(t, e.refused(moved), "resistors", apierr.CodeBlocked, "")
	must(e.cat.SetBindings(ctx, actor, sub.ID.Hex(), 1, catalog.BindingsPut{Parameters: &[]catalog.BindingInput{
		{TemplateID: e.id("package").Hex(), Required: ptr(false)}}}))(t)
	e.apply(moved)
}
