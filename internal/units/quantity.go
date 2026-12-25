package units

import (
	"math/big"
	"strings"
)

// maxQuantityLen bounds a number plus a separating space and a unit.
const maxQuantityLen = MaxNumberLen + 32

// ParseQuantity parses a query value such as "12.7 mm", "1/2 in",
// "1 1/4 in", `1/2"`, "90°", "5 N·m", "10" or "-3 mm".
//
// The numeric part is the longest prefix that matches the number grammar and
// leaves a remainder that is empty or a known unit, optionally separated from
// the number by exactly one space. So "1 1/4 in" is 5/4 in, "1 1/4" is 5/4
// without a unit, and "2 ft-lb" is 2 lbf·ft.
//
// It returns the value, the numeric text as written (raw), and the canonical
// unit symbol ("" when there is none). Errors: a bad number, and blanks around
// or instead of the unit (as in "12 " or "12  mm"), wrap ErrInvalidNumber; a
// well-formed number followed by something else that is not a unit gives
// *UnknownUnitError (the unit field is the text after the number and its
// single separating space).
func ParseQuantity(s string) (value *big.Rat, raw, unit string, err error) {
	if len(s) > maxQuantityLen {
		return nil, "", "", invalid(s[:MaxNumberLen]+"...", "too long")
	}
	for i := len(s); i > 0; i-- {
		v, perr := ParseNumber(s[:i])
		if perr != nil {
			continue
		}
		rest := s[i:]
		if rest == "" {
			return v, s[:i], "", nil
		}
		if u, ok := Lookup(strings.TrimPrefix(rest, " ")); ok {
			return v, s[:i], u.Symbol, nil
		}
	}
	// No split worked: decide between "bad number" and "unknown unit" by the
	// lexical numeric run (digits . / - space), without trailing spaces.
	end := 0
	for end < len(s) && strings.IndexByte("0123456789./- ", s[end]) >= 0 {
		end++
	}
	numPart := strings.TrimRight(s[:end], " ")
	if _, perr := ParseNumber(numPart); perr != nil {
		return nil, "", "", invalid(s, "not a number followed by an optional unit")
	}
	// A stray blank is a mistake in the value, not a unit we do not know.
	name := strings.TrimPrefix(s[len(numPart):], " ")
	if name == "" || strings.TrimSpace(name) != name {
		return nil, "", "", invalid(s, "extra space around the unit, or no unit after the space")
	}
	return nil, "", "", &UnknownUnitError{Unit: name}
}
