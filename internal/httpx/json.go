package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
)

// DecodeJSON decodes the request body into v. Unknown fields (each listed in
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
