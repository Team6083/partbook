package external_test

import (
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
