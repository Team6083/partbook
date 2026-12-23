package httpx

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
)

// NoMatchVersion is returned by IfMatch for a well-formed If-Match that can
// never match an object (a weak tag, a tag that is not a version). Object
// versions start at 1, so the service answers 412 version_conflict with the
// current version in details.
const NoMatchVersion = 0

// ETag formats an object version as a strong entity-tag, e.g. "12".
func ETag(version int) string { return `"` + strconv.Itoa(version) + `"` }

// SetETag sets the ETag response header for an object at version.
func SetETag(w http.ResponseWriter, version int) { w.Header().Set("ETag", ETag(version)) }

// IfMatch returns the object version a modifying request is based on, read
// from the If-Match header (RFC 9110 section 13.1.1):
//
//   - absent or empty: 428 if_match_required.
//   - "*": 428 if_match_required; a specific ETag is required.
//   - exactly one entity-tag, `"opaque"` or `W/"opaque"`, is accepted. A list
//     of several tags, on one or more header lines, and anything that is not
//     an entity-tag (an unquoted 12, a stray character, "*" mixed with tags)
//     is 400 invalid_request with a field error on If-Match.
//   - strong comparison: a weak tag never matches. A weak tag, or a strong one
//     that is not a positive integer, yields NoMatchVersion, so the request
//     fails as 412 version_conflict.
func IfMatch(r *http.Request) (int, error) {
	raw := strings.TrimSpace(strings.Join(r.Header.Values("If-Match"), ","))
	if raw == "" {
		return 0, apierr.IfMatchRequired("the If-Match header with the current ETag of the object is required")
	}
	if raw == "*" {
		return 0, apierr.IfMatchRequired("If-Match: * is not accepted; send the specific ETag of the object")
	}
	weak := strings.HasPrefix(raw, "W/")
	tag := strings.TrimPrefix(raw, "W/")
	// The opaque value cannot contain a quote (it may contain a comma), so a
	// list of tags fails here too.
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' || !validOpaque(tag[1:len(tag)-1]) {
		return 0, apierr.InvalidRequest("If-Match must be a single quoted entity-tag",
			apierr.FieldError{Field: "If-Match", Code: "invalid", Message: `must be one quoted entity-tag such as "12"`})
	}
	if weak {
		return NoMatchVersion, nil
	}
	opaque := tag[1 : len(tag)-1]
	n, err := strconv.Atoi(opaque)
	if err != nil || n < 1 || strconv.Itoa(n) != opaque {
		return NoMatchVersion, nil
	}
	return n, nil
}

// validOpaque reports whether s is a valid opaque-tag (etagc characters).
func validOpaque(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x21 || (c >= 0x23 && c <= 0x7e) || c >= 0x80 {
			continue
		}
		return false
	}
	return true
}
