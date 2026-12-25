package parts

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func sp(s string) *string { return &s }

func oid() bson.ObjectID { return bson.NewObjectID() }

func ids(eff []EffectiveParameter) []string {
	out := []string{}
	for _, e := range eff {
		out = append(out, e.TemplateID+":"+e.Source)
	}
	return out
}

func TestEffectiveOwnTemplateAndOutOfCategory(t *testing.T) {
	cat := oid()
	length, width, color, stray1, stray2 := oid(), oid(), oid(), oid(), oid()
	if stray1.Hex() > stray2.Hex() {
		stray1, stray2 = stray2, stray1
	}
	env := &Env{
		Category:      map[bson.ObjectID][]CategoryTemplate{cat: {{length, true}, {width, false}, {color, false}}},
		TemplateParts: map[bson.ObjectID][]Parameter{}}
	tmplPart := oid()
	env.TemplateParts[tmplPart] = []Parameter{
		{TemplateID: length, Value: "10", Unit: sp("mm")},
		{TemplateID: width, Value: "5", Unit: sp("mm")},
		{TemplateID: stray2, Value: "inherited stray"},
	}
	p := &Part{CategoryID: cat, VariantOfID: &tmplPart, Parameters: []Parameter{
		{TemplateID: stray1, Value: "own stray"},
		{TemplateID: width, Value: "6", Unit: sp("mm")}, // own wins over the template's 5
	}}
	eff, missing := Effective(p, env)
	want := []EffectiveParameter{
		{TemplateID: length.Hex(), Value: "10", Unit: sp("mm"), Source: SourceTemplate, Required: true},
		{TemplateID: width.Hex(), Value: "6", Unit: sp("mm"), Source: SourceOwn, Required: false},
		// color has no value anywhere: absent. Then values outside the category by id.
		{TemplateID: stray1.Hex(), Value: "own stray", Source: SourceOwn},
		{TemplateID: stray2.Hex(), Value: "inherited stray", Source: SourceTemplate},
	}
	if !reflect.DeepEqual(eff, want) {
		t.Errorf("effective:\n got %v\nwant %v", ids(eff), ids(want))
	}
	if len(missing) != 0 {
		t.Errorf("missing = %v", missing)
	}
}

func TestEffectiveMissingRequired(t *testing.T) {
	cat := oid()
	a, b, c := oid(), oid(), oid()
	env := &Env{
		Category:      map[bson.ObjectID][]CategoryTemplate{cat: {{a, true}, {b, true}, {c, false}}},
		TemplateParts: map[bson.ObjectID][]Parameter{},
	}
	p := &Part{CategoryID: cat, Parameters: []Parameter{{TemplateID: b, Value: "x"}}}
	eff, missing := Effective(p, env)
	if len(eff) != 1 || eff[0].TemplateID != b.Hex() || !eff[0].Required {
		t.Errorf("eff = %v", eff)
	}
	if !reflect.DeepEqual(missing, []MissingParameter{{TemplateID: a.Hex()}}) {
		t.Errorf("missing = %v (optional c must not be listed)", missing)
	}
}

// A template part may leave the values it lists to its variants, so only the
// variant without one is incomplete.
func TestEffectiveMissingOnTemplatePart(t *testing.T) {
	cat, length, width := oid(), oid(), oid()
	tmpl := &Part{CategoryID: cat, IsTemplate: true, Parameters: []Parameter{{TemplateID: width, Value: "3"}},
		VariantParameters: []bson.ObjectID{length}}
	tmpl.ID = oid()
	env := &Env{
		Category:          map[bson.ObjectID][]CategoryTemplate{cat: {{length, true}, {width, true}}},
		TemplateParts:     map[bson.ObjectID][]Parameter{tmpl.ID: tmpl.Parameters},
		VariantParameters: map[bson.ObjectID][]bson.ObjectID{tmpl.ID: tmpl.VariantParameters},
	}
	eff, missing := Effective(tmpl, env)
	if len(eff) != 1 || !eff[0].Required || missing == nil || len(missing) != 0 {
		t.Errorf("template part: eff=%v missing=%v", eff, missing)
	}
	variant := &Part{CategoryID: cat, VariantOfID: &tmpl.ID}
	if _, missing := Effective(variant, env); !reflect.DeepEqual(missing, []MissingParameter{{TemplateID: length.Hex()}}) {
		t.Errorf("variant without a value: %v", missing)
	}
	variant.Parameters = []Parameter{{TemplateID: length, Value: "10"}}
	if _, missing := Effective(variant, env); len(missing) != 0 {
		t.Errorf("variant with a value: %v", missing)
	}
}

func TestEffectiveVariantWithoutTemplateValue(t *testing.T) {
	cat := oid()
	a := oid()
	tmplPart := oid()
	env := &Env{
		Category:      map[bson.ObjectID][]CategoryTemplate{cat: {{a, true}}},
		TemplateParts: map[bson.ObjectID][]Parameter{tmplPart: nil},
	}
	p := &Part{CategoryID: cat, VariantOfID: &tmplPart}
	eff, missing := Effective(p, env)
	if len(eff) != 0 || len(missing) != 1 {
		t.Errorf("eff=%v missing=%v", eff, missing)
	}
	// Both lists are non-nil so they serialize as [].
	if eff == nil || missing == nil {
		t.Error("nil slices")
	}
	// Unknown category (no templates) and no values: empty lists.
	eff, missing = Effective(&Part{CategoryID: oid()}, env)
	if len(eff) != 0 || len(missing) != 0 || eff == nil || missing == nil {
		t.Errorf("eff=%v missing=%v", eff, missing)
	}
}

func TestCheckVariant(t *testing.T) {
	cat, other := oid(), oid()
	tmpl := &Part{CategoryID: cat, IsTemplate: true}
	tmpl.ID = oid()
	notTmpl := &Part{CategoryID: cat}
	notTmpl.ID = oid()
	self := oid()
	cases := []struct {
		name string
		p    *Part
		tmpl *Part
		ok   bool
	}{
		{"no link", &Part{CategoryID: cat}, nil, true},
		{"valid", &Part{CategoryID: cat, VariantOfID: &tmpl.ID}, tmpl, true},
		{"template and variant", &Part{CategoryID: cat, IsTemplate: true, VariantOfID: &tmpl.ID}, tmpl, false},
		{"target not a template", &Part{CategoryID: cat, VariantOfID: &notTmpl.ID}, notTmpl, false},
		{"other category", &Part{CategoryID: other, VariantOfID: &tmpl.ID}, tmpl, false},
		{"self", &Part{CategoryID: cat, VariantOfID: &self}, tmpl, false},
	}
	cases[5].p.ID = self
	for _, c := range cases {
		err := CheckVariant(c.p, c.tmpl)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}

// A variant lists every parameter it has to fill in, required or not, once and
// in catalog order, those outside the category last; a template part lists what
// is required and not left to variants. An unlisted own value still shows.
func TestEffectiveVariantParameters(t *testing.T) {
	cat, required, optional, shared, outside := oid(), oid(), oid(), oid(), oid()
	list := []bson.ObjectID{outside, optional, required}
	tmpl := &Part{CategoryID: cat, IsTemplate: true, VariantParameters: list}
	tmpl.ID = oid()
	env := &Env{
		Category:          map[bson.ObjectID][]CategoryTemplate{cat: {{required, true}, {optional, false}, {shared, true}}},
		TemplateParts:     map[bson.ObjectID][]Parameter{},
		VariantParameters: map[bson.ObjectID][]bson.ObjectID{tmpl.ID: list},
	}
	ids := func(want ...bson.ObjectID) []MissingParameter {
		out := []MissingParameter{}
		for _, id := range want {
			out = append(out, MissingParameter{TemplateID: id.Hex()})
		}
		return out
	}
	if _, missing := Effective(tmpl, env); !reflect.DeepEqual(missing, ids(shared)) {
		t.Errorf("template part: %v", missing)
	}
	variant := &Part{CategoryID: cat, VariantOfID: &tmpl.ID}
	if _, missing := Effective(variant, env); !reflect.DeepEqual(missing, ids(required, optional, shared, outside)) {
		t.Errorf("variant: %v", missing)
	}
	variant.Parameters = []Parameter{{TemplateID: required, Value: "1"}, {TemplateID: optional, Value: "2"},
		{TemplateID: shared, Value: "old"}, {TemplateID: outside, Value: "3"}}
	env.TemplateParts[tmpl.ID] = []Parameter{{TemplateID: shared, Value: "common"}}
	eff, missing := Effective(variant, env)
	if len(missing) != 0 || eff[2].Value != "old" || eff[2].Source != SourceOwn {
		t.Errorf("filled variant: eff=%v missing=%v", eff, missing)
	}
}
