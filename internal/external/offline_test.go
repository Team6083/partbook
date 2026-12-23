package external_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/team6083/partbook/internal/external"
)

func TestCheckWithoutStoredData(t *testing.T) {
	if got := external.Check("repo", base()); len(got) != 0 {
		t.Fatalf("a valid state: %+v", got)
	}
	s := base()
	s.Categories[0].Parent = ptr("resistors")           // a cycle
	s.Categories[1].Parameters[0].Template = "nothing"  // a missing reference
	s.Companies[1].Name = "Phycomp"                     // the alias of another
	s.Parts[1].Parameters[0].Unit = ptr("m")            // checked against the template
	s.Parts[1].ManufacturerParts[0].Company = "digikey" // not a manufacturer
	s.Parts[0].Key = "r-10k"                            // a key used twice
	got := map[string]int{}
	for _, it := range external.Check("repo", s) {
		got[it.Kind+"/"+it.Key] += len(it.Errors)
	}
	for _, want := range []string{
		"categories/electronics", "categories/resistors", "companies/digikey", "parts/r-10k", "manufacturerParts/r-10k-yageo",
	} {
		if got[want] == 0 {
			t.Errorf("no error for %s: %v", want, got)
		}
	}
}

func TestCheckAdopt(t *testing.T) {
	const id, other = "0123456789abcdef01234567", "0123456789abcdef01234568"
	s := base()
	s.Companies[0].Adopt = &external.Adopt{ID: id, Version: 3}
	if got := external.Check("repo", s); len(got) != 0 {
		t.Fatalf("a valid state: %+v", got)
	}
	s.Companies[1].Adopt = &external.Adopt{ID: id, Version: 1}
	s.Parts[0].Adopt = &external.Adopt{ID: "nope", Version: 1}
	s.Parts[1].Adopt = &external.Adopt{ID: other}
	s.Parts[1].ManufacturerParts[0].Adopt = &external.Adopt{Version: -1}
	got := map[string][]string{}
	for _, it := range external.Check("repo", s) {
		for _, e := range it.Errors {
			got[it.Key] = append(got[it.Key], fmt.Sprintf("%s %v", e.Field, e.Details["fieldCode"]))
		}
	}
	want := map[string][]string{
		"digikey":     {"adopt.id duplicate"},
		"r-template":  {"adopt.id invalid"},
		"r-10k":       {"adopt.version out_of_range"},
		"r-10k-yageo": {"adopt.version out_of_range", "adopt.id required"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors %v", got)
	}
}
