package apierr_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
)

func TestConstructorsStatusAndCode(t *testing.T) {
	tests := []struct {
		err    *apierr.Error
		status int
		code   string
	}{
		{apierr.InvalidRequest("x"), 400, "invalid_request"},
		{apierr.Unauthenticated("x"), 401, "unauthenticated"},
		{apierr.Forbidden("x"), 403, "forbidden"},
		{apierr.MissingRole(), 403, "missing_role"},
		{apierr.NotFound("x"), 404, "not_found"},
		{apierr.MethodNotAllowed(), 405, "method_not_allowed"},
		{apierr.VersionConflict(3), 412, "version_conflict"},
		{apierr.IfMatchRequired("x"), 428, "if_match_required"},
		{apierr.InvalidTransition("x"), 409, "invalid_transition"},
		{apierr.PayloadTooLarge("x"), 413, "payload_too_large"},
		{apierr.RateLimited("x"), 429, "rate_limited"},
		{apierr.Internal(nil), 500, "internal_error"},
		{apierr.UpstreamUnavailable(nil), 503, "upstream_unavailable"},
		{apierr.UpstreamTimeout(nil), 504, "upstream_timeout"},
		{apierr.UnknownUnit("zz"), 400, "unknown_unit"},
		{apierr.IncompatibleUnit("x"), 400, "incompatible_unit"},
		{apierr.InvalidValue("x"), 400, "invalid_value"},
		{apierr.Duplicate("x"), 409, "duplicate"},
		{apierr.BlockedByDependency("x", nil), 409, "blocked_by_dependency"},
		{apierr.InvalidParent("x"), 409, "invalid_parent"},
		{apierr.InvalidVariant("x"), 409, "invalid_variant"},
	}
	for _, tt := range tests {
		if tt.err.Status != tt.status || tt.err.Code != tt.code {
			t.Errorf("%s: got %d %s, want %d", tt.code, tt.err.Status, tt.err.Code, tt.status)
		}
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m["error"].(map[string]any)
}

func TestWriteBody(t *testing.T) {
	rec := httptest.NewRecorder()
	apierr.Write(rec, httptest.NewRequest("GET", "/", nil), apierr.NotFound("gone"))
	e := decode(t, rec)
	if rec.Code != 404 || e["code"] != "not_found" || e["message"] != "gone" {
		t.Errorf("%d %v", rec.Code, e)
	}
	if d, ok := e["details"].(map[string]any); !ok || len(d) != 0 {
		t.Errorf("details must be an empty object, got %v", e["details"])
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("content type %q", rec.Header().Get("Content-Type"))
	}
}

func TestFieldErrorsInDetails(t *testing.T) {
	rec := httptest.NewRecorder()
	apierr.Write(rec, httptest.NewRequest("POST", "/", nil), apierr.InvalidRequest("bad",
		apierr.FieldError{Field: "name", Code: "required", Message: "must not be empty"}))
	fields := decode(t, rec)["details"].(map[string]any)["fields"].([]any)
	if len(fields) != 1 || fields[0].(map[string]any)["field"] != "name" {
		t.Errorf("%v", fields)
	}
}

func TestVersionConflictDetailsAndWithDetailsCopies(t *testing.T) {
	rec := httptest.NewRecorder()
	apierr.Write(rec, httptest.NewRequest("PATCH", "/", nil), apierr.VersionConflict(7))
	if decode(t, rec)["details"].(map[string]any)["version"] != float64(7) {
		t.Errorf("%s", rec.Body)
	}
	base := apierr.Duplicate("x")
	derived := base.WithDetails("parts", 3)
	if base.Details != nil || derived.Details["parts"] != 3 {
		t.Errorf("WithDetails mutated the original: %v / %v", base.Details, derived.Details)
	}
}

func TestInternalHidesCause(t *testing.T) {
	rec := httptest.NewRecorder()
	apierr.Write(rec, httptest.NewRequest("GET", "/", nil), apierr.From(http.ErrAbortHandler))
	if rec.Code != 500 || decode(t, rec)["message"] != "internal server error" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
