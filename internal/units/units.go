package units

import (
	"errors"
	"fmt"
	"math/big"
)

// Category is a unit category (spec 4.1); values are the lower snake_case
// names used in the API.
type Category string

// Categories, in table order.
const (
	Length          Category = "length"
	Mass            Category = "mass"
	Volume          Category = "volume"
	Angle           Category = "angle"
	Force           Category = "force"
	Torque          Category = "torque"
	RotationalSpeed Category = "rotational_speed"
	Voltage         Category = "voltage"
	Current         Category = "current"
	Power           Category = "power"
	Charge          Category = "charge"
	Resistance      Category = "resistance"
	Frequency       Category = "frequency"
	Time            Category = "time"
)

// ErrUnknownUnit is matched (errors.Is) by every *UnknownUnitError.
var ErrUnknownUnit = errors.New("unknown unit")

// ErrIncompatible is returned when two units are not of the same category,
// or when a unitless value is compared with a unit.
var ErrIncompatible = errors.New("incompatible units")

// UnknownUnitError reports a unit that is neither a symbol nor an alias.
type UnknownUnitError struct{ Unit string }

func (e *UnknownUnitError) Error() string { return fmt.Sprintf("unknown unit %q", e.Unit) }

// Is makes errors.Is(err, ErrUnknownUnit) true.
func (e *UnknownUnitError) Is(target error) bool { return target == ErrUnknownUnit }

// Unit is a resolved unit. Factor is the exact multiplier to the base unit of
// its category. Lookup returns a private copy of Factor, safe to mutate.
type Unit struct {
	Symbol   string
	Category Category
	Factor   *big.Rat
}

// Info describes a table entry for listing (GET /units).
type Info struct {
	Symbol   string
	Category Category
	Aliases  []string
	IsBase   bool
}

type entry struct {
	symbol   string
	category Category
	factor   string // exact decimal string
	aliases  []string
	base     bool
}

// Special characters, spelled as escapes so they cannot be mangled.
const (
	omega     = "Ω" // GREEK CAPITAL LETTER OMEGA, the canonical symbol
	ohmSign   = "Ω" // OHM SIGN, accepted as an alias
	midDot    = "·" // MIDDLE DOT in N·m, kgf·cm, ...
	degreeSym = "°"
)

// table is the unit table of spec 4.1, in spec order. Factors are decimal
// strings turned into exact rationals at init.
var table = []entry{
	{"mm", Length, "1", nil, true},
	{"cm", Length, "10", nil, false},
	{"m", Length, "1000", nil, false},
	{"in", Length, "25.4", []string{"inch", `"`}, false},
	{"ft", Length, "304.8", []string{"feet", "'"}, false},

	{"g", Mass, "1", nil, true},
	{"kg", Mass, "1000", nil, false},
	{"lb", Mass, "453.59237", []string{"lbs"}, false},
	{"oz", Mass, "28.349523125", nil, false},

	{"mL", Volume, "1", []string{"ml"}, true},
	{"L", Volume, "1000", []string{"l"}, false},

	{"deg", Angle, "1", []string{degreeSym}, true},

	{"N", Force, "1", nil, true},
	{"kgf", Force, "9.80665", nil, false},
	{"lbf", Force, "4.4482216152605", nil, false},

	{"N" + midDot + "m", Torque, "1", []string{"Nm", "N*m"}, true},
	{"kgf" + midDot + "cm", Torque, "0.0980665", []string{"kgf*cm"}, false},
	{"lbf" + midDot + "in", Torque, "0.1129848290276167", []string{"in-lb"}, false},
	{"lbf" + midDot + "ft", Torque, "1.3558179483314004", []string{"ft-lb"}, false},

	{"rpm", RotationalSpeed, "1", []string{"RPM"}, true},

	{"mV", Voltage, "0.001", nil, false},
	{"V", Voltage, "1", nil, true},

	{"mA", Current, "0.001", nil, false},
	{"A", Current, "1", nil, true},

	{"W", Power, "1", nil, true},
	{"kW", Power, "1000", nil, false},

	{"mAh", Charge, "1", nil, true},
	{"Ah", Charge, "1000", nil, false},

	{omega, Resistance, "1", []string{"ohm", ohmSign}, true},
	{"k" + omega, Resistance, "1000", []string{"kohm", "k" + ohmSign}, false},

	{"Hz", Frequency, "1", nil, true},
	{"kHz", Frequency, "1000", nil, false},

	{"ms", Time, "0.001", nil, false},
	{"s", Time, "1", nil, true},
	{"min", Time, "60", nil, false},
	{"h", Time, "3600", nil, false},
}

// index maps every symbol and alias to its table position.
var index = map[string]int{}

func init() {
	for i, e := range table {
		if _, ok := new(big.Rat).SetString(e.factor); !ok {
			panic("units: bad factor " + e.factor + " for " + e.symbol)
		}
		for _, name := range append([]string{e.symbol}, e.aliases...) {
			if j, dup := index[name]; dup {
				panic(fmt.Sprintf("units: %q of %q collides with %q", name, e.symbol, table[j].symbol))
			}
			index[name] = i
		}
	}
	// Each category has exactly one base unit with factor 1.
	bases := map[Category]int{}
	for _, e := range table {
		if e.base {
			bases[e.category]++
			if e.factor != "1" {
				panic("units: base unit " + e.symbol + " must have factor 1")
			}
		}
	}
	for _, e := range table {
		if bases[e.category] != 1 {
			panic("units: category " + string(e.category) + " needs exactly one base unit")
		}
	}
}

func unitAt(i int) Unit {
	e := table[i]
	f, _ := new(big.Rat).SetString(e.factor) // validated in init
	return Unit{Symbol: e.symbol, Category: e.category, Factor: f}
}

// Lookup resolves a symbol or alias (case-sensitive, exact) to its unit.
func Lookup(s string) (Unit, bool) {
	i, ok := index[s]
	if !ok {
		return Unit{}, false
	}
	return unitAt(i), true
}

// Normalize returns the canonical symbol of s, or an *UnknownUnitError.
func Normalize(s string) (string, error) {
	u, ok := Lookup(s)
	if !ok {
		return "", &UnknownUnitError{Unit: s}
	}
	return u.Symbol, nil
}

// Compatible reports whether a and b are known units of the same category.
// Two empty strings (both unitless) are compatible; anything unknown is not.
func Compatible(a, b string) bool {
	if a == "" && b == "" {
		return true
	}
	ua, ok1 := Lookup(a)
	ub, ok2 := Lookup(b)
	return ok1 && ok2 && ua.Category == ub.Category
}

// ToBase converts value in unit to the base unit of its category.
func ToBase(value *big.Rat, unit string) (*big.Rat, error) {
	u, ok := Lookup(unit)
	if !ok {
		return nil, &UnknownUnitError{Unit: unit}
	}
	return new(big.Rat).Mul(value, u.Factor), nil
}

// Convert converts value from one unit to another of the same category.
func Convert(value *big.Rat, from, to string) (*big.Rat, error) {
	uf, ok := Lookup(from)
	if !ok {
		return nil, &UnknownUnitError{Unit: from}
	}
	ut, ok := Lookup(to)
	if !ok {
		return nil, &UnknownUnitError{Unit: to}
	}
	if uf.Category != ut.Category {
		return nil, fmt.Errorf("%w: %s (%s) and %s (%s)", ErrIncompatible, uf.Symbol, uf.Category, ut.Symbol, ut.Category)
	}
	r := new(big.Rat).Mul(value, uf.Factor)
	return r.Quo(r, ut.Factor), nil
}

// Compare compares two quantities exactly and returns -1, 0 or +1. When both
// units are empty the values are compared as plain numbers. A unitless value
// against a unit, or units of different categories, give ErrIncompatible;
// unknown units give *UnknownUnitError.
func Compare(aVal *big.Rat, aUnit string, bVal *big.Rat, bUnit string) (int, error) {
	if aUnit == "" && bUnit == "" {
		return aVal.Cmp(bVal), nil
	}
	if aUnit == "" || bUnit == "" {
		return 0, fmt.Errorf("%w: unitless value compared with a unit", ErrIncompatible)
	}
	ua, ok := Lookup(aUnit)
	if !ok {
		return 0, &UnknownUnitError{Unit: aUnit}
	}
	ub, ok := Lookup(bUnit)
	if !ok {
		return 0, &UnknownUnitError{Unit: bUnit}
	}
	if ua.Category != ub.Category {
		return 0, fmt.Errorf("%w: %s (%s) and %s (%s)", ErrIncompatible, ua.Symbol, ua.Category, ub.Symbol, ub.Category)
	}
	x := new(big.Rat).Mul(aVal, ua.Factor)
	y := new(big.Rat).Mul(bVal, ub.Factor)
	return x.Cmp(y), nil
}

// All returns every unit in table order (the order of spec 4.1: categories as
// listed there, units within a category as listed there). The result is a
// fresh slice and may be modified.
func All() []Info {
	out := make([]Info, len(table))
	for i, e := range table {
		out[i] = Info{
			Symbol:   e.symbol,
			Category: e.category,
			Aliases:  append([]string{}, e.aliases...),
			IsBase:   e.base,
		}
	}
	return out
}
