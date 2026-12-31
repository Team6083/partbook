// Package search keeps parts.searchText, the text that GET /parts?q= searches,
// and normalizes queries the same way.
//
// The text is derived from a part, its template part, its manufacturer and
// supplier parts and their companies, so it is recomputed (Refresh) in the
// transaction of every write that changes one of those. A part's text is a
// list of normalized segments joined by "\n", which no query word contains, so
// that nothing matches across fields. The first segment is always the name,
// which the relevance sort relies on.
package search

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize is the form in which queries and search texts are compared: Unicode
// NFKC (full-width letters as half-width, "㎜" as "mm", the micro sign as the
// Greek letter), lowercase, "×" as "x", and without white space, dashes of any
// kind, "_" and "/". Decimal points stay, so that 1.5 does not match 15.
func Normalize(s string) string {
	// NFKC first, so that the other forms of the removed characters go too.
	s = strings.ToLower(norm.NFKC.String(s))
	return strings.Map(func(r rune) rune {
		switch {
		case r == '×':
			return 'x'
		case r == '_' || r == '/' || r == '\u2044' || isDash(r) || unicode.IsSpace(r):
			return -1 // U+2044 is the slash that NFKC puts in "½"
		}
		return r
	}, s)
}

// isDash reports whether r is written for a hyphen, as in text copied from web
// pages and PDFs: the hyphen itself, U+2010 to U+2015 (hyphens, en and em dash),
// the minus sign and the soft hyphen.
func isDash(r rune) bool {
	return r == '-' || r >= '\u2010' && r <= '\u2015' || r == '\u2212' || r == '\u00AD'
}

// Words splits a query at white space into its normalized words, without the
// empty and the repeated ones.
func Words(q string) []string {
	var words []string
	for _, f := range strings.Fields(q) {
		if w := Normalize(f); w != "" && !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	return words
}
