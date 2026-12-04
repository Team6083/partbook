package domain

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/units"
)

// TemplateType is the type of a parameter template.
type TemplateType string

// Template types (spec section 3).
const (
	TypeNumber  TemplateType = "number"
	TypeText    TemplateType = "text"
	TypeChoice  TemplateType = "choice"
	TypeBoolean TemplateType = "boolean"
)

// Valid reports whether t is one of the four types.
func (t TemplateType) Valid() bool {
	switch t {
	case TypeNumber, TypeText, TypeChoice, TypeBoolean:
		return true
	}
	return false
}

// Template is the part of a parameter template that decides which values
// are valid. Unit is the canonical symbol ("" for none) and only applies to
// TypeNumber; Choices only to TypeChoice.
type Template struct {
	Type    TemplateType
	Unit    string
	Choices []string
}

// CheckTemplate validates the shape of t and returns it with the unit
// replaced by its canonical symbol. Field errors accumulate (fields "type",
// "unit", "choices", "choices[i]") and come back as one 400 invalid_request;
// a unit missing from the unit table is a 400 unknown_unit (reported only
// when there are no field errors).
//
// Rules: unit only for number; choices only for choice, at least one, each
// 1..200 runes without leading/trailing whitespace, no exact duplicates (the
// choice rules beyond "at least one" are a judgment call; the spec is silent).
func CheckTemplate(t Template) (Template, error) {
	var f FieldErrors
	if !t.Type.Valid() {
		f.Add("type", FieldInvalid, "must be one of number, text, choice, boolean")
	}
	if t.Unit != "" && t.Type.Valid() && t.Type != TypeNumber {
		f.Add("unit", FieldInvalid, "only allowed when type is number")
	}
	if len(t.Choices) > 0 && t.Type.Valid() && t.Type != TypeChoice {
		f.Add("choices", FieldInvalid, "only allowed when type is choice")
	}
	if t.Type == TypeChoice {
		if len(t.Choices) == 0 {
			f.Add("choices", FieldRequired, "at least one choice is required")
		}
		seen := map[string]bool{}
		for i, c := range t.Choices {
			field := fmt.Sprintf("choices[%d]", i)
			n := utf8.RuneCountInString(c)
			switch {
			case n == 0:
				f.Add(field, FieldRequired, "must not be empty")
			case n > MaxChoiceLen:
				f.Add(field, FieldTooLong, fmt.Sprintf("must be at most %d characters", MaxChoiceLen))
			case hasSurroundingSpace(c):
				f.Add(field, FieldWhitespace, "must not start or end with whitespace")
			case seen[c]:
				f.Add(field, FieldDuplicate, "duplicate choice")
			}
			seen[c] = true
		}
	}
	if err := f.Err(); err != nil {
		return Template{}, err
	}
	out := Template{Type: t.Type, Choices: slices.Clone(t.Choices)}
	if t.Unit != "" {
		u, err := units.Normalize(t.Unit)
		if err != nil {
			return Template{}, MapUnitsError(err)
		}
		out.Unit = u
	}
	return out, nil
}

// CheckValue validates one parameter value against template t (spec 4.1) and
// returns the canonical unit to store (nil when the value has no unit).
//
//   - number: value follows the number grammar (else 400 invalid_value). If
//     the template has a unit the value's unit is required and must be of the
//     same category (400 incompatible_unit when missing or different, 400
//     unknown_unit when not in the table); if the template has none, the value
//     must not carry a unit (400 incompatible_unit). Units may differ within a
//     category: 1/2 in is valid for a template in mm.
//   - text: 1..200 runes.
//   - choice: one of the template's choices.
//   - boolean: "true" or "false".
//
// Non-number values must not carry a unit (400 invalid_value).
func CheckValue(t Template, value string, unit *string) (*string, error) {
	if t.Type != TypeNumber && unit != nil {
		return nil, apierr.InvalidValue("unit is only allowed for number parameters")
	}
	switch t.Type {
	case TypeNumber:
		if _, err := units.ParseNumber(value); err != nil {
			return nil, MapUnitsError(err)
		}
		if t.Unit == "" {
			if unit != nil {
				return nil, apierr.IncompatibleUnit("this parameter has no unit; the value must not carry one")
			}
			return nil, nil
		}
		if unit == nil {
			return nil, apierr.IncompatibleUnit("a unit of the same category as " + t.Unit + " is required")
		}
		canon, err := units.Normalize(*unit)
		if err != nil {
			return nil, MapUnitsError(err)
		}
		if !units.Compatible(t.Unit, canon) {
			return nil, apierr.IncompatibleUnit(fmt.Sprintf("unit %s is not of the same category as %s", canon, t.Unit))
		}
		return &canon, nil
	case TypeText:
		if n := utf8.RuneCountInString(value); n < 1 || n > MaxTextValueLen {
			return nil, apierr.InvalidValue(fmt.Sprintf("text must be 1 to %d characters", MaxTextValueLen))
		}
	case TypeChoice:
		if !slices.Contains(t.Choices, value) {
			return nil, apierr.InvalidValue("value is not one of the choices")
		}
	case TypeBoolean:
		if value != "true" && value != "false" {
			return nil, apierr.InvalidValue(`boolean must be "true" or "false"`)
		}
	default:
		return nil, apierr.InvalidValue("unknown parameter type")
	}
	return nil, nil
}

// ValidateValue is CheckValue without the canonical unit.
func ValidateValue(t Template, value string, unit *string) error {
	_, err := CheckValue(t, value, unit)
	return err
}
