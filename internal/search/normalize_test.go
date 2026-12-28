package search_test

import (
	"reflect"
	"testing"

	"github.com/team6083/partbook/internal/search"
)

func TestNormalize(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"ABC xyz", "abcxyz"},
		{"ＡＭ４１２１", "am4121"},  // full-width letters and digits
		{"Ａ　１\t2\n3", "a123"}, // full-width space, tab, newline
		{"am-4121", "am4121"}, // hyphen
		{"ＡＭ－４１２１", "am4121"}, // full-width hyphen
		{"a_b/c", "abc"},      // underscore, slash
		{"a＿b／c", "abc"},      // their full-width forms
		{"1.5 mm", "1.5mm"},   // the decimal point stays
		{"15 mm", "15mm"},     // and keeps 1.5 apart from 15
		{"１．５", "1.5"},        // full-width period
		{"3×10", "3x10"},      // multiplication sign
		{"3 X 10", "3x10"},    // the letter
		{"M3 內六角螺絲 10 mm", "m3內六角螺絲10mm"}, // Chinese is kept
		{"10 kΩ", "10kω"},      // GREEK CAPITAL LETTER OMEGA
		{"10 k\u2126", "10kω"}, // OHM SIGN
		{"- _ /", ""},
	} {
		if got := search.Normalize(tc.in); got != tc.want {
			t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWords(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{" - _/ ", nil},
		{"M3  10　m-3 - 10", []string{"m3", "10"}},
	} {
		if got := search.Words(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Words(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
