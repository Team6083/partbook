// Package units implements the exact-number grammar, the built-in unit table
// and rational unit arithmetic of partbook (spec sections 4.1 and 6.2).
//
// Everything is exact: values are *big.Rat built from decimal strings, and
// float64 is never used. The package knows nothing about HTTP; callers map
// its errors with api.unitsError (see internal/api).
package units

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// MaxNumberLen caps the length (bytes) of a number string. It bounds the
// cost of big.Int parsing and of ParseQuantity's prefix search; no real part
// parameter needs more. Not in the spec: a conservative input limit.
const MaxNumberLen = 64

// ErrInvalidNumber is wrapped by every number grammar failure.
var ErrInvalidNumber = errors.New("invalid number")

func invalid(s, why string) error {
	return fmt.Errorf("%w %q: %s", ErrInvalidNumber, s, why)
}

// ParseNumber parses the strict number grammar into an exact rational:
//
//	decimal   -?\d+(\.\d+)?          12.7  -3  0.50  007
//	fraction  -?\d+/\d+              1/2   -3/8       (denominator > 0)
//	mixed     -?\d+ \d+/\d+          1 1/4 -1 1/4     (exactly one ASCII
//	                                 space, 0 < numerator < denominator;
//	                                 the sign applies to the whole number)
//
// Digits are ASCII only. Leading zeros ("007", "0.50") match the grammar and
// are accepted. No whitespace is allowed around the number, and no sign "+",
// exponent, bare ".5" or "5." form is accepted.
func ParseNumber(s string) (*big.Rat, error) {
	if s == "" {
		return nil, invalid(s, "empty")
	}
	if len(s) > MaxNumberLen {
		return nil, invalid(s[:MaxNumberLen]+"...", "too long")
	}
	neg := false
	body := s
	if body[0] == '-' {
		neg = true
		body = body[1:]
	}
	var r *big.Rat
	switch {
	case strings.Contains(body, " "):
		whole, frac, ok := strings.Cut(body, " ")
		if !ok || !allDigits(whole) {
			return nil, invalid(s, "bad mixed number")
		}
		n, d, err := parseFraction(s, frac)
		if err != nil {
			return nil, err
		}
		if n.Sign() <= 0 || n.Cmp(d) >= 0 {
			return nil, invalid(s, "fraction part of a mixed number must be proper")
		}
		w, _ := new(big.Int).SetString(whole, 10)
		r = new(big.Rat).SetFrac(new(big.Int).Add(new(big.Int).Mul(w, d), n), d)
	case strings.Contains(body, "/"):
		n, d, err := parseFraction(s, body)
		if err != nil {
			return nil, err
		}
		r = new(big.Rat).SetFrac(n, d)
	default:
		ip, fp, hasDot := strings.Cut(body, ".")
		if !allDigits(ip) || (hasDot && !allDigits(fp)) {
			return nil, invalid(s, "not a decimal number")
		}
		n, _ := new(big.Int).SetString(ip+fp, 10)
		den := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(fp))), nil)
		r = new(big.Rat).SetFrac(n, den)
	}
	if neg {
		r.Neg(r)
	}
	return r, nil
}

// parseFraction parses "n/d" (ASCII digits, d > 0). whole is the original
// input, used for error messages.
func parseFraction(whole, s string) (n, d *big.Int, err error) {
	ns, ds, ok := strings.Cut(s, "/")
	if !ok || !allDigits(ns) || !allDigits(ds) {
		return nil, nil, invalid(whole, "bad fraction")
	}
	n, _ = new(big.Int).SetString(ns, 10)
	d, _ = new(big.Int).SetString(ds, 10)
	if d.Sign() == 0 {
		return nil, nil, invalid(whole, "zero denominator")
	}
	return n, d, nil
}

// allDigits reports whether s is non-empty and made of ASCII digits only.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidateNumber reports whether s matches the number grammar. Use it for
// packQuantity and parameter values, which are stored as the original string.
func ValidateNumber(s string) error {
	_, err := ParseNumber(s)
	return err
}

// IsPositive reports whether r > 0 (packQuantity must be positive).
func IsPositive(r *big.Rat) bool { return r != nil && r.Sign() > 0 }
