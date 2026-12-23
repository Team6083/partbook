// Package pagination implements the limit parameter and opaque cursor used by
// cursor-paginated list endpoints.
package pagination

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
)

const (
	// DefaultLimit is used when the limit parameter is absent.
	DefaultLimit = 50
	// MaxLimit is the default per-endpoint maximum.
	MaxLimit = 200
)

// ParseLimit reads the "limit" query parameter. Absent or empty gives
// DefaultLimit (clamped to max); values above max are clamped to max;
// non-numeric or < 1 values are a 400 invalid_request (field code invalid and
// out_of_range respectively).
func ParseLimit(q url.Values, max int) (int, error) {
	raw := q.Get("limit")
	if raw == "" {
		return min(DefaultLimit, max), nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		code := domain.FieldInvalid
		if err == nil {
			code = domain.FieldOutOfRange
		}
		return 0, apierr.InvalidRequest("invalid limit", apierr.FieldError{
			Field: "limit", Code: code, Message: "must be an integer >= 1",
		})
	}
	return min(n, max), nil
}

// EncodeCursor encodes v as an opaque base64url JSON cursor.
func EncodeCursor(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DecodeCursor decodes a cursor into v. A malformed cursor is a 400. An empty
// cursor is not an error and leaves v untouched; callers check for "" first
// when they need to know whether a cursor was supplied.
func DecodeCursor(cursor string, v any) error {
	if cursor == "" {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return apierr.InvalidRequest("invalid cursor", apierr.FieldError{
			Field: "cursor", Code: "invalid", Message: "malformed cursor",
		})
	}
	return nil
}
