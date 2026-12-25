// Package domain holds the pure business rules of partbook: field
// validation, parameter value validation and category parameter
// inheritance. It never touches MongoDB or HTTP, so everything here is unit
// tested without a database. Persistence lives in internal/store (generic
// audited writes) and internal/catalog (the operations that combine both).
package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/units"
)

// Field error codes used in details.fields[].code of a 400 invalid_request.
const (
	FieldRequired   = "required"
	FieldInvalid    = "invalid"
	FieldTooLong    = "too_long"
	FieldWhitespace = "surrounding_whitespace"
	FieldNotFound   = "not_found"
	FieldDuplicate  = "duplicate"
	FieldTooShort   = "too_short"
	FieldOutOfRange = "out_of_range"
	// FieldUnknown is a body field that the endpoint does not have.
	FieldUnknown = "unknown_field"
)

// Length limits. Every description uses the same limit (judgment call).
const (
	MaxNameLen        = 100
	MaxDescriptionLen = 2000
	MaxChoiceLen      = 200
	MaxTextValueLen   = 200
)

// FieldErrors accumulates field errors so that a request reports every
// problem at once. The zero value is ready to use.
type FieldErrors struct{ list []apierr.FieldError }

// Add records one invalid field.
func (f *FieldErrors) Add(field, code, message string) {
	f.list = append(f.list, apierr.FieldError{Field: field, Code: code, Message: message})
}

// Empty reports whether no error was recorded.
func (f *FieldErrors) Empty() bool { return len(f.list) == 0 }

// Err returns nil, or a 400 invalid_request carrying all field errors in
// details.fields (an array of {field, code, message}).
func (f *FieldErrors) Err() error {
	if len(f.list) == 0 {
		return nil
	}
	return apierr.InvalidRequest("the request has invalid fields", f.list...)
}

// Name validates a name-like value (category, template; later part, company,
// mpn, sku): 1..max runes, no leading or trailing whitespace (unicode.IsSpace).
// Names are never trimmed, only rejected.
func Name(f *FieldErrors, field, v string, max int) {
	n := utf8.RuneCountInString(v)
	switch {
	case n == 0:
		f.Add(field, FieldRequired, "must not be empty")
	case n > max:
		f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", max))
	case hasSurroundingSpace(v):
		f.Add(field, FieldWhitespace, "must not start or end with whitespace")
	}
}

// QueryText validates a text query parameter that is passed to MongoDB: valid
// UTF-8 without NUL, which MongoDB refuses in a regular expression, and at most
// max runes, as a very long one is refused too.
func QueryText(f *FieldErrors, field, v string, max int) {
	switch {
	case !utf8.ValidString(v):
		f.Add(field, FieldInvalid, "must be valid UTF-8")
	case strings.ContainsRune(v, 0):
		f.Add(field, FieldInvalid, "must not contain a NUL character")
	case utf8.RuneCountInString(v) > max:
		f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", max))
	}
}

// Description validates a free-text description: at most max runes (may be
// empty).
func Description(f *FieldErrors, field, v string, max int) {
	if utf8.RuneCountInString(v) > max {
		f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", max))
	}
}

func hasSurroundingSpace(s string) bool {
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(first) || unicode.IsSpace(last)
}

// MapUnitsError maps an error from the units package to its API error: 400
// unknown_unit, incompatible_unit or invalid_value. Other errors are returned
// unchanged.
func MapUnitsError(err error) error {
	var unk *units.UnknownUnitError
	switch {
	case errors.As(err, &unk):
		return apierr.UnknownUnit(unk.Unit)
	case errors.Is(err, units.ErrIncompatible):
		return apierr.IncompatibleUnit(err.Error())
	case errors.Is(err, units.ErrInvalidNumber):
		return apierr.InvalidValue(err.Error())
	}
	return err
}
