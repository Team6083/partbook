package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
)

func fieldsOf(t *testing.T, err error) map[string]string {
	t.Helper()
	var ae *apierr.Error
	if !errors.As(err, &ae) || ae.Code != apierr.CodeInvalidRequest {
		t.Fatalf("not an invalid_request: %v", err)
	}
	out := map[string]string{}
	for _, fe := range ae.Details["fields"].([]apierr.FieldError) {
		out[fe.Field] = fe.Code
	}
	return out
}

func code(err error) string {
	var ae *apierr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	if err == nil {
		return ""
	}
	return "other:" + err.Error()
}

func TestNameValidator(t *testing.T) {
	tests := []struct {
		name, in, want string
		max            int
	}{
		{"ok", "Resistor", "", 100},
		{"ok inner space", "M3 screw", "", 100},
		{"exactly max runes", strings.Repeat("電", 100), "", 100},
		{"too long in runes", strings.Repeat("電", 101), FieldTooLong, 100},
		{"100 runes is over 100 bytes but fine", strings.Repeat("é", 100), "", 100},
		{"empty", "", FieldRequired, 100},
		{"leading space", " x", FieldWhitespace, 100},
		{"trailing space", "x ", FieldWhitespace, 100},
		{"trailing tab", "x\t", FieldWhitespace, 100},
		{"trailing newline", "x\n", FieldWhitespace, 100},
		{"leading nbsp", " x", FieldWhitespace, 100},
		{"leading ideographic space", "　x", FieldWhitespace, 100},
		{"only spaces", "  ", FieldWhitespace, 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var f FieldErrors
			Name(&f, "name", tt.in, tt.max)
			got := ""
			if !f.Empty() {
				got = fieldsOf(t, f.Err())["name"]
			}
			if got != tt.want {
				t.Errorf("code %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFieldErrorsAccumulate(t *testing.T) {
	var f FieldErrors
	if f.Err() != nil {
		t.Fatal("empty FieldErrors must give a nil error")
	}
	Name(&f, "name", "", 100)
	Description(&f, "description", strings.Repeat("x", 2001), MaxDescriptionLen)
	Description(&f, "ok", strings.Repeat("電", 2000), MaxDescriptionLen)
	got := fieldsOf(t, f.Err())
	want := map[string]string{"name": FieldRequired, "description": FieldTooLong}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func s(v string) *string { return &v }

func TestCheckValue(t *testing.T) {
	num := Template{Type: TypeNumber}
	mm := Template{Type: TypeNumber, Unit: "mm"}
	ch := Template{Type: TypeChoice, Choices: []string{"red", "Green"}}
	tests := []struct {
		name  string
		t     Template
		value string
		unit  *string
		want  string // error code, "" for valid
		canon string // expected canonical unit
	}{
		{"number plain", num, "12.7", nil, "", ""},
		{"number negative", num, "-3", nil, "", ""},
		{"number fraction", num, "1/2", nil, "", ""},
		{"number mixed", num, "1 1/4", nil, "", ""},
		{"number bad", num, "1e3", nil, apierr.CodeInvalidValue, ""},
		{"number empty", num, "", nil, apierr.CodeInvalidValue, ""},
		{"number zero denominator", num, "1/0", nil, apierr.CodeInvalidValue, ""},
		{"number with unit but template has none", num, "5", s("mm"), apierr.CodeIncompatibleUnit, ""},
		{"unit present", mm, "12.7", s("mm"), "", "mm"},
		{"unit alias normalized", mm, "1/2", s("inch"), "", "in"},
		{"unit same category", mm, "1", s("ft"), "", "ft"},
		{"unit absent", mm, "12", nil, apierr.CodeIncompatibleUnit, ""},
		{"unit incompatible", mm, "12", s("g"), apierr.CodeIncompatibleUnit, ""},
		{"unit unknown", mm, "12", s("parsec"), apierr.CodeUnknownUnit, ""},
		{"unit empty string is unknown", mm, "12", s(""), apierr.CodeUnknownUnit, ""},
		{"unit case sensitive", mm, "12", s("MM"), apierr.CodeUnknownUnit, ""},
		{"text", Template{Type: TypeText}, "hello", nil, "", ""},
		{"text empty", Template{Type: TypeText}, "", nil, apierr.CodeInvalidValue, ""},
		{"text 200 runes", Template{Type: TypeText}, strings.Repeat("電", 200), nil, "", ""},
		{"text 201 runes", Template{Type: TypeText}, strings.Repeat("電", 201), nil, apierr.CodeInvalidValue, ""},
		{"text with unit", Template{Type: TypeText}, "x", s("mm"), apierr.CodeInvalidValue, ""},
		{"choice ok", ch, "Green", nil, "", ""},
		{"choice case sensitive", ch, "green", nil, apierr.CodeInvalidValue, ""},
		{"choice other", ch, "blue", nil, apierr.CodeInvalidValue, ""},
		{"bool true", Template{Type: TypeBoolean}, "true", nil, "", ""},
		{"bool false", Template{Type: TypeBoolean}, "false", nil, "", ""},
		{"bool other", Template{Type: TypeBoolean}, "True", nil, apierr.CodeInvalidValue, ""},
		{"bool with unit", Template{Type: TypeBoolean}, "true", s("mm"), apierr.CodeInvalidValue, ""},
		{"unknown type", Template{Type: "weird"}, "x", nil, apierr.CodeInvalidValue, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			canon, err := CheckValue(tt.t, tt.value, tt.unit)
			if code(err) != tt.want {
				t.Fatalf("error %v, want code %q", err, tt.want)
			}
			if err == nil {
				got := ""
				if canon != nil {
					got = *canon
				}
				if got != tt.canon {
					t.Errorf("canonical unit %q, want %q", got, tt.canon)
				}
			}
			if (ValidateValue(tt.t, tt.value, tt.unit) == nil) != (tt.want == "") {
				t.Error("ValidateValue disagrees with CheckValue")
			}
		})
	}
}

func TestCheckTemplate(t *testing.T) {
	long := strings.Repeat("x", 201)
	tests := []struct {
		name   string
		in     Template
		fields map[string]string // expected field errors
		code   string            // expected non-field error code
		unit   string            // expected canonical unit
	}{
		{name: "number no unit", in: Template{Type: TypeNumber}},
		{name: "number alias unit", in: Template{Type: TypeNumber, Unit: "ohm"}, unit: "Ω"},
		{name: "number unknown unit", in: Template{Type: TypeNumber, Unit: "parsec"}, code: apierr.CodeUnknownUnit},
		{name: "text", in: Template{Type: TypeText}},
		{name: "boolean", in: Template{Type: TypeBoolean}},
		{name: "choice ok", in: Template{Type: TypeChoice, Choices: []string{"a", "b"}}},
		{name: "bad type", in: Template{Type: "x"}, fields: map[string]string{"type": FieldInvalid}},
		{name: "empty type", in: Template{}, fields: map[string]string{"type": FieldInvalid}},
		{name: "unit on text", in: Template{Type: TypeText, Unit: "mm"}, fields: map[string]string{"unit": FieldInvalid}},
		{name: "choices on number", in: Template{Type: TypeNumber, Choices: []string{"a"}}, fields: map[string]string{"choices": FieldInvalid}},
		{name: "choice without choices", in: Template{Type: TypeChoice}, fields: map[string]string{"choices": FieldRequired}},
		{name: "empty choice", in: Template{Type: TypeChoice, Choices: []string{"a", ""}}, fields: map[string]string{"choices[1]": FieldRequired}},
		{name: "long choice", in: Template{Type: TypeChoice, Choices: []string{long}}, fields: map[string]string{"choices[0]": FieldTooLong}},
		{name: "choice whitespace", in: Template{Type: TypeChoice, Choices: []string{"a", " b"}}, fields: map[string]string{"choices[1]": FieldWhitespace}},
		{name: "duplicate choice", in: Template{Type: TypeChoice, Choices: []string{"a", "b", "a"}}, fields: map[string]string{"choices[2]": FieldDuplicate}},
		{name: "case differs is not duplicate", in: Template{Type: TypeChoice, Choices: []string{"a", "A"}}},
		{name: "all reported at once", in: Template{Type: TypeChoice, Unit: "mm", Choices: []string{"a", "a", ""}},
			fields: map[string]string{"unit": FieldInvalid, "choices[1]": FieldDuplicate, "choices[2]": FieldRequired}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := CheckTemplate(tt.in)
			switch {
			case tt.fields != nil:
				if f := fieldsOf(t, err); !reflect.DeepEqual(f, tt.fields) {
					t.Errorf("fields %v, want %v", f, tt.fields)
				}
			case tt.code != "":
				if code(err) != tt.code {
					t.Errorf("error %v, want %s", err, tt.code)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if got.Unit != tt.unit {
					t.Errorf("unit %q, want %q", got.Unit, tt.unit)
				}
			}
		})
	}
}

func TestURLValidator(t *testing.T) {
	tests := []struct {
		in        string
		allowHTTP bool
		want      string // field error code, "" when valid
	}{
		{"https://example.com", false, ""},
		{"https://example.com/a/b?q=1#x", false, ""},
		{"HTTPS://Example.com", false, ""},
		{"http://example.com", false, FieldInvalid},
		{"http://example.com", true, ""},
		{"https://example.com", true, ""},
		{"ftp://example.com", true, FieldInvalid},
		{"example.com", true, FieldInvalid},
		{"//example.com", true, FieldInvalid},
		{"https://", true, FieldInvalid},
		{"https:///path", true, FieldInvalid},
		{"https://exa mple.com", true, FieldInvalid},
		{"https://example.com/a b", true, FieldInvalid},
		{"https://example.com/\n", true, FieldInvalid},
		{"javascript:alert(1)", true, FieldInvalid},
		{"", true, FieldRequired},
		{"https://example.com/" + strings.Repeat("a", MaxURLLen), true, FieldTooLong},
	}
	for _, tt := range tests {
		var f FieldErrors
		URL(&f, "url", tt.in, tt.allowHTTP)
		got := ""
		if !f.Empty() {
			got = fieldsOf(t, f.Err())["url"]
		}
		if got != tt.want {
			t.Errorf("URL(%q, allowHTTP=%v) = %q, want %q", tt.in, tt.allowHTTP, got, tt.want)
		}
	}
}
