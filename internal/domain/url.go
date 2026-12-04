package domain

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxURLLen is the longest accepted URL (judgment call; the spec gives none).
const MaxURLLen = 2000

// URL validates an absolute web URL: at most MaxURLLen runes, no whitespace
// or control characters, a host, and scheme https (or http as well when
// allowHTTP). The URL is never fetched, so any host is accepted.
func URL(f *FieldErrors, field, v string, allowHTTP bool) {
	allowed := "https"
	if allowHTTP {
		allowed = "http or https"
	}
	bad := func(msg string) { f.Add(field, FieldInvalid, msg) }
	switch {
	case v == "":
		f.Add(field, FieldRequired, "must not be empty; use null for no value")
		return
	case utf8.RuneCountInString(v) > MaxURLLen:
		f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", MaxURLLen))
		return
	case strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		bad("must not contain whitespace or control characters")
		return
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		bad("must be an absolute " + allowed + " URL")
		return
	}
	if u.Scheme != "https" && (!allowHTTP || u.Scheme != "http") {
		bad("must be an absolute " + allowed + " URL")
	}
}
