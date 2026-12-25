package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"unicode"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
)

// DecodeJSON decodes the request body into v. Unknown fields (each listed in
// details.fields), values of the wrong JSON type (the first one, in
// details.fields) and trailing data are rejected with 400 invalid_request; a
// body over the cap is 413 payload_too_large.
func DecodeJSON(r *http.Request, v any) error {
	// The whole body is kept so that unknown fields can be located in it.
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return bodyError(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if paths, ok := UnknownFields(err, raw, v); ok {
			fields := make([]apierr.FieldError, len(paths))
			for i, p := range paths {
				fields[i] = apierr.FieldError{Field: p, Code: domain.FieldUnknown, Message: "unknown field"}
			}
			return apierr.InvalidRequest("the request has unknown fields", fields...)
		}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return typeError(te)
		}
		return bodyError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return apierr.InvalidRequest("request body must contain a single JSON value")
		}
		return bodyError(err)
	}
	return nil
}

func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return apierr.PayloadTooLarge("request body too large")
	}
	if errors.Is(err, io.EOF) {
		return apierr.InvalidRequest("request body is empty")
	}
	return apierr.InvalidRequest("malformed JSON body: " + err.Error())
}

// typeError describes a value of the wrong JSON type in the terms of the API:
// the decoder's own message names Go types.
func typeError(te *json.UnmarshalTypeError) error {
	message := "must be " + jsonTypeName(te)
	// The path holds JSON names, which are camelCase, between the Go names of
	// embedded structs, which are not part of the body. It has no list indexes,
	// as the decoder does not give them.
	var path []string
	for _, seg := range strings.Split(te.Field, ".") {
		if seg != "" && !unicode.IsUpper([]rune(seg)[0]) {
			path = append(path, seg)
		}
	}
	if len(path) == 0 {
		return apierr.InvalidRequest("the request body " + message)
	}
	return apierr.InvalidRequest("the request has invalid fields",
		apierr.FieldError{Field: strings.Join(path, "."), Code: domain.FieldInvalid, Message: message})
}

// jsonTypeName names the JSON value that te expected.
func jsonTypeName(te *json.UnmarshalTypeError) string {
	switch te.Type.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		// "number 1.5": a number, but not one the field can hold.
		if strings.HasPrefix(te.Value, "number") {
			return "a whole number"
		}
		return "a number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Struct, reflect.Map:
		return "an object"
	}
	return "of another type"
}
