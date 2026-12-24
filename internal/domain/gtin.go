package domain

import (
	"slices"
	"strings"
)

// gtinLengths are the lengths of a GTIN, shortest first: GTIN-8, -12 (UPC-A),
// -13 (EAN-13) and -14.
var gtinLengths = []int{8, 12, 13, 14}

// GTIN validates a product barcode number: 8, 12, 13 or 14 ASCII digits of
// which the last is the GS1 mod-10 check digit, not all zeros. It is never
// trimmed or reformatted.
func GTIN(f *FieldErrors, field, v string) {
	if msg := gtinProblem(v); msg != "" {
		f.Add(field, FieldInvalid, msg)
	}
}

// GTINSpellings returns every way to write the GTIN v: the same number padded
// with leading zeros to each length it fits in, so that all of them name the
// same product. It returns nil when v is not a valid GTIN.
func GTINSpellings(v string) []string {
	if gtinProblem(v) != "" {
		return nil
	}
	digits := strings.TrimLeft(v, "0")
	var out []string
	for _, n := range gtinLengths {
		if len(digits) <= n {
			out = append(out, strings.Repeat("0", n-len(digits))+digits)
		}
	}
	return out
}

// gtinProblem says what is wrong with v, or "" when v is a valid GTIN.
func gtinProblem(v string) string {
	const shape = "must be 8, 12, 13 or 14 digits without spaces or hyphens"
	if v == "" {
		return "must not be empty; use null for no value"
	}
	if !slices.Contains(gtinLengths, len(v)) || strings.Trim(v, "0123456789") != "" {
		return shape
	}
	if strings.Trim(v, "0") == "" {
		return "must not be all zeros"
	}
	// From the right, the digits weigh 1 (the check digit), 3, 1, 3, ...
	sum := 0
	for i := range len(v) {
		d := int(v[len(v)-1-i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	if sum%10 != 0 {
		return "wrong check digit"
	}
	return ""
}
