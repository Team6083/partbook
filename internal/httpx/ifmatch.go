package httpx

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/team6083/partbook/internal/apierr"
)

// NoMatchVersion is returned by IfMatch for a well-formed If-Match that can
// never match an object (weak tags, several strong tags, a tag that is not a
// version). Object versions start at 1, so the service answers
// 412 version_conflict with the current version in details.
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
//   - the value is a comma-separated list of entity-tags; anything that is
//     not a list of `"opaque"` or `W/"opaque"` tags (an unquoted 12, a
//     stray character, "*" mixed with tags) is 400 invalid_request with a
//     field error on If-Match.
//   - strong comparison: weak tags never match. Exactly one strong tag
//     whose opaque value is a positive integer is the version. Any other
//     well-formed list (only weak tags, several strong tags, a strong tag
//     that is not a positive integer) yields NoMatchVersion, so the request
//     fails as 412 version_conflict.
func IfMatch(r *http.Request) (int, error) {
	raw := strings.TrimSpace(strings.Join(r.Header.Values("If-Match"), ","))
	if raw == "" {
		return 0, apierr.IfMatchRequired("the If-Match header with the current ETag of the object is required")
	}
	if raw == "*" {
		return 0, apierr.IfMatchRequired("If-Match: * is not accepted; send the specific ETag of the object")
	}
	var strong []string
	for _, part := range strings.Split(raw, ",") {
		tag := strings.TrimSpace(part)
		weak := strings.HasPrefix(tag, "W/")
		if weak {
			tag = tag[2:]
		}
		if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' || !validOpaque(tag[1:len(tag)-1]) {
			return 0, apierr.InvalidRequest("If-Match must be a list of quoted entity-tags",
				apierr.FieldError{Field: "If-Match", Code: "invalid", Message: `must be quoted entity-tags such as "12"`})
		}
		if !weak {
			strong = append(strong, tag[1:len(tag)-1])
		}
	}
	if len(strong) != 1 {
		return NoMatchVersion, nil
	}
	n, err := strconv.Atoi(strong[0])
	if err != nil || n < 1 || strconv.Itoa(n) != strong[0] {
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
