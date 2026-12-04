package httpx

import (
	"net/http"
	"strconv"

	"github.com/team6083/partbook/internal/apierr"
)

// Version returns the object version a modifying request is based on
// (spec 4.5). A version in the JSON body (PATCH, PUT, POST actions) takes
// precedence over the ?version= query parameter (DELETE). A missing or
// invalid (non-integer, < 1) version is a 400 invalid_request with a field
// error on "version".
func Version(r *http.Request, body *int) (int, error) {
	if body != nil {
		if *body < 1 {
			return 0, versionError("invalid", "must be an integer >= 1")
		}
		return *body, nil
	}
	raw := r.URL.Query().Get("version")
	if raw == "" {
		return 0, versionError("required", "the current version of the object is required")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, versionError("invalid", "must be an integer >= 1")
	}
	return n, nil
}

func versionError(code, msg string) error {
	return apierr.InvalidRequest("version is required and must be the current version", apierr.FieldError{
		Field: "version", Code: code, Message: msg,
	})
}
