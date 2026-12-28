package domain

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxURLLen is the longest accepted URL (judgment call).
const MaxURLLen = 2000

// URL validates an absolute web URL: at most MaxURLLen runes, no whitespace
// or control characters, a host, and scheme https (or http as well when
// allowHTTP). The URL is never fetched, so any host is accepted.
func URL(f *FieldErrors, field, v string, allowHTTP bool) {
	checkURL(f, field, v, allowHTTP, MaxURLLen)
}

// WebURL is URL for http or https, with at most max runes.
func WebURL(f *FieldErrors, field, v string, max int) {
	checkURL(f, field, v, true, max)
}

// HTTPSURL is URL for https only, with at most max runes.
func HTTPSURL(f *FieldErrors, field, v string, max int) {
	checkURL(f, field, v, false, max)
}

func checkURL(f *FieldErrors, field, v string, allowHTTP bool, max int) {
	allowed := "https"
	if allowHTTP {
		allowed = "http or https"
	}
	bad := func(msg string) { f.Add(field, FieldInvalid, msg) }
	switch {
	case v == "":
		f.Add(field, FieldRequired, "must not be empty; use null for no value")
		return
	case utf8.RuneCountInString(v) > max:
		f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", max))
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
