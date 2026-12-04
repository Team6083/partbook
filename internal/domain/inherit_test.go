package domain

import (
	"reflect"
	"testing"
)

var names = map[string]string{"t-len": "Length", "t-dia": "diameter", "t-mat": "Material", "t-clr": "Color"}

func TestEffectiveParametersMultiLevel(t *testing.T) {
	chain := []Level{
		{CategoryID: "root", Bindings: []Binding{{"t-len", true}, {"t-mat", false}}},
		{CategoryID: "mid", Bindings: []Binding{{"t-mat", true}, {"t-dia", false}}},                    // flips required of inherited, adds one
		{CategoryID: "leaf", Bindings: []Binding{{"t-len", false}, {"t-clr", true}, {"t-dia", false}}}, // flips back, adds, re-binds
	}
	got := EffectiveParameters(chain, names)
	want := []Effective{
		// depth 0 first, by name: Length, Material
		{TemplateID: "t-len", Required: false, DefinedIn: "root", RequiredSetIn: "leaf", Own: true},
		{TemplateID: "t-mat", Required: true, DefinedIn: "root", RequiredSetIn: "mid", Own: false},
		// depth 1: diameter
		{TemplateID: "t-dia", Required: false, DefinedIn: "mid", RequiredSetIn: "leaf", Own: true},
		// depth 2: Color
		{TemplateID: "t-clr", Required: true, DefinedIn: "leaf", RequiredSetIn: "leaf", Own: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestEffectiveParametersInheritedOnly(t *testing.T) {
	chain := []Level{
		{CategoryID: "root", Bindings: []Binding{{"t-len", true}}},
		{CategoryID: "leaf"},
	}
	got := EffectiveParameters(chain, names)
	want := []Effective{{TemplateID: "t-len", Required: true, DefinedIn: "root", RequiredSetIn: "root", Own: false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestEffectiveParametersSingleLevelAndEmpty(t *testing.T) {
	if got := EffectiveParameters([]Level{{CategoryID: "a"}}, names); len(got) != 0 {
		t.Errorf("empty chain level: %+v", got)
	}
	if got := EffectiveParameters(nil, nil); len(got) != 0 {
		t.Errorf("nil chain: %+v", got)
	}
	got := EffectiveParameters([]Level{{CategoryID: "a", Bindings: []Binding{{"x", true}}}}, nil)
	if len(got) != 1 || !got[0].Own || got[0].DefinedIn != "a" || got[0].RequiredSetIn != "a" {
		t.Errorf("single level: %+v", got)
	}
}

func TestEffectiveParametersOrderIsCaseInsensitiveThenIDStable(t *testing.T) {
	// "diameter" sorts before "Length" and "Material" case-insensitively.
	chain := []Level{{CategoryID: "a", Bindings: []Binding{{"t-mat", false}, {"t-len", false}, {"t-dia", false}}}}
	var ids []string
	for _, e := range EffectiveParameters(chain, names) {
		ids = append(ids, e.TemplateID)
	}
	if !reflect.DeepEqual(ids, []string{"t-dia", "t-len", "t-mat"}) {
		t.Errorf("order %v", ids)
	}
	// Same name: tie broken by id.
	same := map[string]string{"b": "X", "a": "X"}
	chain = []Level{{CategoryID: "c", Bindings: []Binding{{"b", false}, {"a", false}}}}
	got := EffectiveParameters(chain, same)
	if got[0].TemplateID != "a" || got[1].TemplateID != "b" {
		t.Errorf("tie order %+v", got)
	}
}
