// Package apierr defines the API error type and the standard error body
// {"error":{"code","message","details"}}.
package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/team6083/partbook/internal/requestid"
)

// Standard codes.
const (
	CodeInvalidRequest     = "invalid_request"
	CodeUnauthenticated    = "unauthenticated"
	CodeForbidden          = "forbidden"
	CodeMissingRole        = "missing_role"
	CodeNotFound           = "not_found"
	CodeMethodNotAllowed   = "method_not_allowed"
	CodeVersionConflict    = "version_conflict"
	CodeIfMatchRequired    = "if_match_required"
	CodeInvalidTransition  = "invalid_transition"
	CodePayloadTooLarge    = "payload_too_large"
	CodeRateLimited        = "rate_limited"
	CodeInternal           = "internal_error"
	CodeUpstreamUnavail    = "upstream_unavailable"
	CodeUpstreamTimeout    = "upstream_timeout"
	CodeUnknownUnit        = "unknown_unit"
	CodeIncompatibleUnit   = "incompatible_unit"
	CodeInvalidValue       = "invalid_value"
	CodeDuplicate          = "duplicate"
	CodeBlocked            = "blocked_by_dependency"
	CodeInvalidParent      = "invalid_parent"
	CodeInvalidVariant     = "invalid_variant"
	CodeManagedExternally  = "managed_externally"
	CodeTooManyRemovals    = "too_many_removals"
	internalPublicMessage  = "internal server error"
	defaultUpstreamMessage = "upstream service unavailable"
)

// Error is an API error: an HTTP status, a stable machine-readable code, an
// English fallback message and optional structured details.
type Error struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
	// Cause is logged but never sent to the client.
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

// Unwrap exposes the internal cause for errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// WithDetails returns a copy of e with key set in details.
func (e *Error) WithDetails(key string, value any) *Error {
	c := *e
	c.Details = make(map[string]any, len(e.Details)+1)
	for k, v := range e.Details {
		c.Details[k] = v
	}
	c.Details[key] = value
	return &c
}

// FieldError describes one invalid field.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// New builds an Error.
func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// InvalidRequest is a 400 with optional field errors in details.fields.
func InvalidRequest(message string, fields ...FieldError) *Error {
	e := New(http.StatusBadRequest, CodeInvalidRequest, message)
	if len(fields) > 0 {
		e.Details = map[string]any{"fields": fields}
	}
	return e
}

// Unauthenticated is a 401.
func Unauthenticated(message string) *Error {
	return New(http.StatusUnauthorized, CodeUnauthenticated, message)
}

// Forbidden is a 403 forbidden (lacks the role required by the route).
func Forbidden(message string) *Error {
	return New(http.StatusForbidden, CodeForbidden, message)
}

// MissingRole is a 403 missing_role (lacks every role in ALLOWED_ROLES).
func MissingRole() *Error {
	return New(http.StatusForbidden, CodeMissingRole, "the token has none of the roles allowed to use this service")
}

// NotFound is a 404.
func NotFound(message string) *Error { return New(http.StatusNotFound, CodeNotFound, message) }

// MethodNotAllowed is a 405.
func MethodNotAllowed() *Error {
	return New(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "method not allowed for this resource")
}

// VersionConflict is a 412 (If-Match does not match); current is the object's
// current version.
func VersionConflict(current int) *Error {
	e := New(http.StatusPreconditionFailed, CodeVersionConflict, "the object was modified by someone else")
	e.Details = map[string]any{"version": current}
	return e
}

// IfMatchRequired is a 428: the request had to carry If-Match (or, in a batch
// import, a version) and did not.
func IfMatchRequired(message string) *Error {
	return New(http.StatusPreconditionRequired, CodeIfMatchRequired, message)
}

// InvalidTransition is a 409.
func InvalidTransition(message string) *Error {
	return New(http.StatusConflict, CodeInvalidTransition, message)
}

// PayloadTooLarge is a 413.
func PayloadTooLarge(message string) *Error {
	return New(http.StatusRequestEntityTooLarge, CodePayloadTooLarge, message)
}

// RateLimited is a 429.
func RateLimited(message string) *Error {
	return New(http.StatusTooManyRequests, CodeRateLimited, message)
}

// Internal is a 500. cause is logged, never sent.
func Internal(cause error) *Error {
	return &Error{Status: http.StatusInternalServerError, Code: CodeInternal, Message: internalPublicMessage, Cause: cause}
}

// UpstreamUnavailable is a 503. cause is logged, never sent.
func UpstreamUnavailable(cause error) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: CodeUpstreamUnavail, Message: defaultUpstreamMessage, Cause: cause}
}

// UpstreamTimeout is a 504. cause is logged, never sent.
func UpstreamTimeout(cause error) *Error {
	return &Error{Status: http.StatusGatewayTimeout, Code: CodeUpstreamTimeout, Message: "upstream service timed out", Cause: cause}
}

func UnknownUnit(unit string) *Error {
	return New(http.StatusBadRequest, CodeUnknownUnit, "unknown unit").WithDetails("unit", unit)
}
func IncompatibleUnit(message string) *Error {
	return New(http.StatusBadRequest, CodeIncompatibleUnit, message)
}
func InvalidValue(message string) *Error {
	return New(http.StatusBadRequest, CodeInvalidValue, message)
}
func Duplicate(message string) *Error { return New(http.StatusConflict, CodeDuplicate, message) }
func InvalidParent(message string) *Error {
	return New(http.StatusConflict, CodeInvalidParent, message)
}
func InvalidVariant(message string) *Error {
	return New(http.StatusConflict, CodeInvalidVariant, message)
}

// ManagedExternally is a 409: an external source manages the object named
// label, so it is changed there. managedBy ({source, key, path}) goes into
// details.managedBy.
func ManagedExternally(label string, managedBy any) *Error {
	message := "the " + label + " is managed by an external source and must be changed at its source"
	return New(http.StatusConflict, CodeManagedExternally, message).WithDetails("managedBy", managedBy)
}

// TooManyRemovals is a 409: applying a source's state would deactivate and
// delete more records than the caller allowed.
func TooManyRemovals(removals, maxRemovals int) *Error {
	message := "the state would remove more records than maxRemovals allows; nothing was written"
	return New(http.StatusConflict, CodeTooManyRemovals, message).
		WithDetails("removals", removals).WithDetails("maxRemovals", maxRemovals)
}

// Blocker is one type of object that keeps a delete or modification from
// happening, as listed in details.blockers of 409 blocked_by_dependency.
type Blocker struct {
	// ObjectType uses the audit log's object types.
	ObjectType string `json:"objectType"`
	// Count is the total number of blocking objects of this type.
	Count int `json:"count"`
	// Sample holds the first few of them, ordered by id; never null.
	Sample []BlockerSample `json:"sample"`
}

// BlockerSample identifies one blocking object for a person to recognize.
type BlockerSample struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// BlockedByDependency is a 409: other objects depend on the object in a way
// that the delete or modification would break.
func BlockedByDependency(message string, blockers []Blocker) *Error {
	return New(http.StatusConflict, CodeBlocked, message).WithDetails("blockers", blockers)
}

type body struct {
	Error bodyError `json:"error"`
}

type bodyError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

// From converts any error into an *Error; unknown errors become Internal.
func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Internal(err)
}

// Write writes err as the standard error body. Server-side (5xx) errors have
// their cause logged with the request id; the client only sees the generic
// message. A 5xx that only says the client gave up (the request's own context
// is cancelled and the cause is that cancellation) is not a server error and
// is logged at WARN: during an outage impatient clients may be all that shows.
// A nil Details is sent as {}.
func Write(w http.ResponseWriter, r *http.Request, err error) {
	e := From(err)
	if e.Status >= 500 {
		attrs := []any{"code", e.Code, "status", e.Status, "request_id", requestid.From(r.Context())}
		if e.Cause != nil {
			attrs = append(attrs, "error", e.Cause.Error())
		}
		// Both conditions: a real failure stays an error even when the client
		// has also left, and so does a timeout.
		level, msg := slog.LevelError, "request failed"
		if errors.Is(r.Context().Err(), context.Canceled) && errors.Is(e.Cause, context.Canceled) {
			level, msg = slog.LevelWarn, "request cancelled before it was answered"
		}
		slog.Default().Log(r.Context(), level, msg, attrs...)
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	WriteJSON(w, e.Status, body{Error: bodyError{Code: e.Code, Message: e.Message, Details: details}})
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	buf, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal_error","message":"internal server error","details":{}}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(buf, '\n'))
}
