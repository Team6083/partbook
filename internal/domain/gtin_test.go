package domain

import (
	"slices"
	"testing"
)

func TestGTINValidator(t *testing.T) {
	for _, v := range []string{"012345678905", "0012345678905", "4006381333931", "96385074", "10012345678902", "00012345678905"} {
		var f FieldErrors
		GTIN(&f, "gtin", v)
		if err := f.Err(); err != nil {
			t.Errorf("%q: %v", v, fieldsOf(t, err))
		}
	}
	for name, v := range map[string]string{
		"empty": "", "wrong check digit": "012345678906", "wrong EAN-8 check digit": "96385075",
		"7 digits": "1234565", "9 digits": "000000000", "11 digits": "12345678905", "15 digits": "000012345678905",
		"space": "012345 678905", "surrounding space": " 012345678905", "hyphen": "0-12345-67890-5",
		"letter": "01234567890X", "zeros": "00000000", "14 zeros": "00000000000000", "full-width digits": "９６３８５０７４", "arabic-indic digits": "٩٦٣٨",
	} {
		var f FieldErrors
		GTIN(&f, "gtin", v)
		if got := fieldsOf(t, f.Err())["gtin"]; got != FieldInvalid {
			t.Errorf("%s (%q): code %q, want invalid", name, v, got)
		}
		if got := GTINSpellings(v); got != nil {
			t.Errorf("%s: spellings %v", name, got)
		}
	}
}

func TestGTINSpellings(t *testing.T) {
	upc := []string{"012345678905", "0012345678905", "00012345678905"}
	ean8 := []string{"96385074", "000096385074", "0000096385074", "00000096385074"}
	for v, want := range map[string][]string{
		"012345678905": upc, "0012345678905": upc, "00012345678905": upc,
		"96385074": ean8, "00000096385074": ean8,
		"4006381333931":  {"4006381333931", "04006381333931"},
		"10012345678902": {"10012345678902"},
	} {
		if got := GTINSpellings(v); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}
