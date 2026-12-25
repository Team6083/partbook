package units

import (
	"errors"
	"testing"
)

func TestParseQuantity(t *testing.T) {
	tests := []struct {
		in, value, raw, unit string
	}{
		{"12.7 mm", "12.7", "12.7", "mm"},
		{"12mm", "12", "12", "mm"},
		{"1/2 in", "1/2", "1/2", "in"},
		{`1/2"`, "1/2", "1/2", "in"},
		{"1 1/4 in", "5/4", "1 1/4", "in"},
		{"1 1/4in", "5/4", "1 1/4", "in"},
		{`1 1/4"`, "5/4", "1 1/4", "in"},
		{"1 1/4", "5/4", "1 1/4", ""},
		{"-1 1/4 in", "-5/4", "-1 1/4", "in"},
		{"90°", "90", "90", "deg"},
		{"90 °", "90", "90", "deg"},
		{"5 N·m", "5", "5", "N·m"},
		{"5 Nm", "5", "5", "N·m"},
		{"2 ft-lb", "2", "2", "lbf·ft"},
		{"2 in-lb", "2", "2", "lbf·in"},
		{"3 N*m", "3", "3", "N·m"},
		{"10", "10", "10", ""},
		{"-3 mm", "-3", "-3", "mm"},
		{"-3mm", "-3", "-3", "mm"},
		{"0.50 kg", "1/2", "0.50", "kg"},
		{"1/4", "1/4", "1/4", ""},
		{"10 Ω", "10", "10", "Ω"},
		{"4.7kΩ", "4.7", "4.7", "kΩ"},
		{"4.7 kohm", "4.7", "4.7", "kΩ"},
		{"5'", "5", "5", "ft"},
		{"1 l", "1", "1", "L"},
		{"1 ml", "1", "1", "mL"},
		{"3 min", "3", "3", "min"},
		{"3 mAh", "3", "3", "mAh"},
	}
	for _, tt := range tests {
		v, raw, unit, err := ParseQuantity(tt.in)
		if err != nil {
			t.Errorf("ParseQuantity(%q): %v", tt.in, err)
			continue
		}
		if v.Cmp(rat(t, tt.value)) != 0 || raw != tt.raw || unit != tt.unit {
			t.Errorf("ParseQuantity(%q) = %s, %q, %q; want %s, %q, %q", tt.in, v.RatString(), raw, unit, tt.value, tt.raw, tt.unit)
		}
	}
}

func TestParseQuantityErrors(t *testing.T) {
	unknown := map[string]string{ // input -> reported unit
		"12 MM": "MM", "12 rad": "rad", "12 °C": "°C", "12 AWG": "AWG",
		"12abc": "abc", "1 1/4 MM": "MM", "-3 KG": "KG", "5 mm.": "mm.", "1/2 inches": "inches", "1e3 mm": "e3 mm",
	}
	for in, u := range unknown {
		_, _, _, err := ParseQuantity(in)
		var uu *UnknownUnitError
		if !errors.As(err, &uu) {
			t.Errorf("ParseQuantity(%q) err = %v, want unknown unit", in, err)
			continue
		}
		if uu.Unit != u {
			t.Errorf("ParseQuantity(%q) unit = %q, want %q", in, uu.Unit, u)
		}
	}
	for _, in := range []string{"", " ", "mm", ".5 mm", "5. mm", "1/0 mm", "1 5/4 in", "1 0/4 in", "+3 mm", "5 -", " 12 mm", "--1 mm", "abc", "1/ mm", "١ mm", "1 2",
		"12 ", "12  mm", "12\tmm", "3 mm ", "1 1/4 "} {
		_, _, _, err := ParseQuantity(in)
		if !errors.Is(err, ErrInvalidNumber) {
			t.Errorf("ParseQuantity(%q) err = %v, want invalid number", in, err)
		}
	}
}
