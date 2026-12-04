package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
)

// DecodeJSON decodes the request body into v. Unknown fields and trailing
// data are rejected with 400 invalid_request; a body over the cap is 413
// payload_too_large.
func DecodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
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
