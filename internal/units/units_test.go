package units

import (
	"errors"
	"math/big"
	"testing"
)

type spec struct {
	symbol   string
	category Category
	factor   string
	aliases  []string
}

// want is written out independently of the table in units.go (spec 4.1).
var want = []spec{
	{"mm", Length, "1", nil}, {"cm", Length, "10", nil}, {"m", Length, "1000", nil},
	{"in", Length, "25.4", []string{"inch", `"`}}, {"ft", Length, "304.8", []string{"feet", "'"}},
	{"g", Mass, "1", nil}, {"kg", Mass, "1000", nil}, {"lb", Mass, "453.59237", []string{"lbs"}}, {"oz", Mass, "28.349523125", nil},
	{"mL", Volume, "1", []string{"ml"}}, {"L", Volume, "1000", []string{"l"}},
	{"deg", Angle, "1", []string{"°"}},
	{"N", Force, "1", nil}, {"kgf", Force, "9.80665", nil}, {"lbf", Force, "4.4482216152605", nil},
	{"N·m", Torque, "1", []string{"Nm", "N*m"}}, {"kgf·cm", Torque, "0.0980665", []string{"kgf*cm"}},
	{"lbf·in", Torque, "0.1129848290276167", []string{"in-lb"}}, {"lbf·ft", Torque, "1.3558179483314004", []string{"ft-lb"}},
	{"rpm", RotationalSpeed, "1", []string{"RPM"}},
	{"mV", Voltage, "0.001", nil}, {"V", Voltage, "1", nil},
	{"mA", Current, "0.001", nil}, {"A", Current, "1", nil},
	{"W", Power, "1", nil}, {"kW", Power, "1000", nil},
	{"mAh", Charge, "1", nil}, {"Ah", Charge, "1000", nil},
	{"Ω", Resistance, "1", []string{"ohm", "Ω"}}, {"kΩ", Resistance, "1000", []string{"kohm", "kΩ"}},
	{"Hz", Frequency, "1", nil}, {"kHz", Frequency, "1000", nil},
	{"ms", Time, "0.001", nil}, {"s", Time, "1", nil}, {"min", Time, "60", nil}, {"h", Time, "3600", nil},
}

func TestTableMatchesSpec(t *testing.T) {
	all := All()
	if len(all) != len(want) {
		t.Fatalf("%d units, want %d", len(all), len(want))
	}
	cats := map[Category]bool{}
	for i, w := range want {
		if all[i].Symbol != w.symbol || all[i].Category != w.category {
			t.Errorf("All()[%d] = %s/%s, want %s/%s", i, all[i].Symbol, all[i].Category, w.symbol, w.category)
		}
		cats[w.category] = true
		for _, name := range append([]string{w.symbol}, w.aliases...) {
			u, ok := Lookup(name)
			if !ok {
				t.Errorf("Lookup(%q) failed", name)
				continue
			}
			if u.Symbol != w.symbol || u.Category != w.category {
				t.Errorf("Lookup(%q) = %s/%s, want %s/%s", name, u.Symbol, u.Category, w.symbol, w.category)
			}
			if u.Factor.Cmp(rat(t, w.factor)) != 0 {
				t.Errorf("%s factor = %s, want %s", name, u.Factor.RatString(), w.factor)
			}
			if n, err := Normalize(name); err != nil || n != w.symbol {
				t.Errorf("Normalize(%q) = %q, %v", name, n, err)
			}
		}
		if len(all[i].Aliases) != len(w.aliases) {
			t.Errorf("%s aliases = %q, want %q", w.symbol, all[i].Aliases, w.aliases)
		}
		if all[i].IsBase != (w.factor == "1") {
			t.Errorf("%s IsBase = %v", w.symbol, all[i].IsBase)
		}
	}
	if len(cats) != 14 {
		t.Errorf("%d categories, want 14", len(cats))
	}
	// 1 is the factor of exactly one unit per category.
	bases := map[Category]int{}
	for _, u := range all {
		if u.IsBase {
			bases[u.Category]++
		}
	}
	for c := range cats {
		if bases[c] != 1 {
			t.Errorf("%s has %d base units", c, bases[c])
		}
	}
	// Symbol rune checks: the special characters are the exact code points.
	for sym, runes := range map[string][]rune{
		"N·m": {'N', 0xB7, 'm'}, "kgf·cm": {'k', 'g', 'f', 0xB7, 'c', 'm'}, "lbf·in": {'l', 'b', 'f', 0xB7, 'i', 'n'},
		"lbf·ft": {'l', 'b', 'f', 0xB7, 'f', 't'}, "Ω": {0x3A9}, "kΩ": {'k', 0x3A9}, "deg": {'d', 'e', 'g'},
	} {
		if string(runes) != sym {
			t.Errorf("symbol %q is not the expected code points", sym)
		}
	}
}

func TestOhmSignNormalizesToOmega(t *testing.T) {
	for in, w := range map[string]string{"Ω": "Ω", "kΩ": "kΩ", "Ω": "Ω", "ohm": "Ω", "kohm": "kΩ"} {
		if got, err := Normalize(in); err != nil || got != w {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, w)
		}
	}
}

func TestExactFactors(t *testing.T) {
	f := func(s string) *big.Rat { u, _ := Lookup(s); return u.Factor }
	if f("in").Cmp(big.NewRat(127, 5)) != 0 {
		t.Error("1 in != 127/5 mm")
	}
	mul := func(a, b string) *big.Rat { return new(big.Rat).Mul(rat(t, a), rat(t, b)) }
	if f("lbf·in").Cmp(mul("4.4482216152605", "0.0254")) != 0 {
		t.Errorf("lbf·in = %s, want lbf x 0.0254 = %s", f("lbf·in").FloatString(20), mul("4.4482216152605", "0.0254").FloatString(20))
	}
	if f("lbf·ft").Cmp(mul("4.4482216152605", "0.3048")) != 0 {
		t.Errorf("lbf·ft = %s, want lbf x 0.3048 = %s", f("lbf·ft").FloatString(20), mul("4.4482216152605", "0.3048").FloatString(20))
	}
	if f("kgf·cm").Cmp(mul("9.80665", "0.01")) != 0 {
		t.Error("kgf·cm != 9.80665 x 0.01")
	}
	if f("lb").Cmp(mul("16", "28.349523125")) != 0 {
		t.Error("lb != 16 oz")
	}
}

func TestLookupReturnsPrivateCopy(t *testing.T) {
	u, _ := Lookup("in")
	u.Factor.SetInt64(7)
	u2, _ := Lookup("in")
	if u2.Factor.Cmp(rat(t, "25.4")) != 0 {
		t.Error("mutating a looked-up factor changed the table")
	}
	all := All()
	all[0].Aliases = append(all[0].Aliases, "x")
	all[3].Aliases[0] = "zzz"
	if All()[3].Aliases[0] != "inch" {
		t.Error("All() leaks internal slices")
	}
}

func TestUnknownUnits(t *testing.T) {
	for _, in := range []string{"MM", "Mm", "rad", "°C", "AWG", "", " ", "mm ", " mm", "KG", "Hz ", "kω", "kohms", "µm", "inches", "N.m", "N-m", "RPM ", "rad/s", "degrees"} {
		if _, ok := Lookup(in); ok {
			t.Errorf("Lookup(%q) succeeded", in)
		}
		_, err := Normalize(in)
		var uu *UnknownUnitError
		if !errors.As(err, &uu) || uu.Unit != in || !errors.Is(err, ErrUnknownUnit) {
			t.Errorf("Normalize(%q) err = %v", in, err)
		}
		if _, err := ToBase(big.NewRat(1, 1), in); !errors.Is(err, ErrUnknownUnit) {
			t.Errorf("ToBase unit %q err = %v", in, err)
		}
	}
}

func TestCompatible(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"mm", "in", true}, {`"`, "ft", true}, {"kg", "lbs", true}, {"ml", "L", true}, {"deg", "°", true},
		{"N·m", "ft-lb", true}, {"kΩ", "Ω", true}, {"min", "h", true}, {"", "", true},
		{"mm", "g", false}, {"deg", "rpm", false}, {"N", "N·m", false}, {"mAh", "A", false}, {"V", "mA", false},
		{"mm", "", false}, {"", "mm", false}, {"mm", "MM", false}, {"MM", "MM", false},
	}
	for _, tt := range tests {
		if got := Compatible(tt.a, tt.b); got != tt.want {
			t.Errorf("Compatible(%q,%q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestConvert(t *testing.T) {
	tests := []struct {
		v, from, to, want string
	}{
		{"1/2", "in", "mm", "12.7"}, {"1 1/4", "in", "mm", "31.75"}, {"1", "ft", "in", "12"}, {"1", "ft", "mm", "304.8"},
		{"1", "lb", "oz", "16"}, {"1", "h", "s", "3600"}, {"1", "h", "min", "60"}, {"1", "Ah", "mAh", "1000"},
		{"-3", "mm", "cm", "-0.3"}, {"-1 1/4", "in", "mm", "-31.75"}, {"2", "kΩ", "Ω", "2000"}, {"500", "ms", "s", "0.5"},
		{"1", "kgf·cm", "N·m", "0.0980665"}, {"1", "mm", "mm", "1"}, {"1", "mm", "in", "5/127"},
	}
	for _, tt := range tests {
		got, err := Convert(mustParse(t, tt.v), tt.from, tt.to)
		if err != nil || got.Cmp(rat(t, tt.want)) != 0 {
			t.Errorf("Convert(%s %s -> %s) = %v, %v; want %s", tt.v, tt.from, tt.to, got, err, tt.want)
		}
	}
	if _, err := Convert(big.NewRat(1, 1), "mm", "g"); !errors.Is(err, ErrIncompatible) {
		t.Errorf("mm->g err = %v", err)
	}
	if _, err := Convert(big.NewRat(1, 1), "mm", "MM"); !errors.Is(err, ErrUnknownUnit) {
		t.Errorf("mm->MM err = %v", err)
	}
	if _, err := Convert(big.NewRat(1, 1), "MM", "mm"); !errors.Is(err, ErrUnknownUnit) {
		t.Errorf("MM->mm err = %v", err)
	}
	// Input must not be mutated.
	v := big.NewRat(3, 1)
	if _, err := Convert(v, "in", "mm"); err != nil || v.Cmp(big.NewRat(3, 1)) != 0 {
		t.Error("Convert mutated its input")
	}
	if b, err := ToBase(big.NewRat(2, 1), "kg"); err != nil || b.Cmp(big.NewRat(2000, 1)) != 0 {
		t.Errorf("ToBase = %v, %v", b, err)
	}
}

func TestCompare(t *testing.T) {
	n := func(s string) *big.Rat { return mustParse(t, s) }
	tests := []struct {
		av, au, bv, bu string
		want           int
	}{
		{"1/2", "in", "12.7", "mm", 0}, {"1 1/4", "in", "31.75", "mm", 0}, {"1", "kg", "999", "g", 1}, {"1", "kg", "1001", "g", -1},
		{"1", "lb", "16", "oz", 0}, {"1", "h", "3600", "s", 0}, {"1", "Ah", "1000", "mAh", 0}, {"1", "Ah", "1001", "mAh", -1},
		{"-3", "mm", "-2", "mm", -1}, {"-3", "mm", "1", "mm", -1}, {"-1", "in", "-25.4", "mm", 0}, {"-1", "in", "-25.3", "mm", -1},
		{"0", "mm", "0", "g", 99}, // placeholder replaced below
		{"5", "", "5", "", 0}, {"1/3", "", "0.333", "", 1}, {"-1", "", "0", "", -1},
		{"1", "lbf·in", "0.1129848290276167", "N·m", 0}, {"1", "lbf·ft", "12", "lbf·in", 0}, // 12 x 0.1129848290276167 = 1.3558179483314004 exactly
	}
	for _, tt := range tests {
		if tt.want == 99 {
			continue
		}
		got, err := Compare(n(tt.av), tt.au, n(tt.bv), tt.bu)
		if err != nil || got != tt.want {
			t.Errorf("Compare(%s %s, %s %s) = %d, %v; want %d", tt.av, tt.au, tt.bv, tt.bu, got, err, tt.want)
		}
	}
	one := big.NewRat(1, 1)
	for _, c := range [][2]string{{"mm", "g"}, {"deg", "rpm"}, {"N", "N·m"}, {"mm", ""}, {"", "mm"}} {
		if _, err := Compare(one, c[0], one, c[1]); !errors.Is(err, ErrIncompatible) {
			t.Errorf("Compare(%q,%q) err = %v, want ErrIncompatible", c[0], c[1], err)
		}
	}
	for _, c := range [][2]string{{"MM", "mm"}, {"mm", "rad"}, {"mm", "°C"}, {"AWG", ""}} {
		if _, err := Compare(one, c[0], one, c[1]); !errors.Is(err, ErrUnknownUnit) && !errors.Is(err, ErrIncompatible) {
			t.Errorf("Compare(%q,%q) err = %v", c[0], c[1], err)
		}
	}
	if _, err := Compare(one, "MM", one, "mm"); !errors.Is(err, ErrUnknownUnit) {
		t.Errorf("unknown unit err = %v", err)
	}
	// Inputs are not mutated.
	a := big.NewRat(1, 2)
	_, _ = Compare(a, "in", big.NewRat(1, 1), "mm")
	if a.Cmp(big.NewRat(1, 2)) != 0 {
		t.Error("Compare mutated its input")
	}
}
