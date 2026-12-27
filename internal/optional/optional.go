// Package optional provides Optional, a JSON field wrapper that tells an
// absent field from an explicit null, which PATCH semantics need ("only
// fields present change"; `"parentId": null` moves a category to the root).
package optional

import (
	"bytes"
	"encoding/json"
	"reflect"
)

// Optional is a JSON value that may be absent, null, or a T. The zero value
// is "absent". Use it as a struct field with a plain json tag; encoding/json
// only calls UnmarshalJSON when the key is present, so Set tells the cases
// apart:
//
//	absent       -> Set == false
//	"x": null    -> Set == true, Null == true
//	"x": value   -> Set == true, Null == false, Value == value
type Optional[T any] struct {
	Set   bool
	Null  bool
	Value T
}

// Of returns an Optional holding v (as if the field was sent with a value).
func Of[T any](v T) Optional[T] { return Optional[T]{Set: true, Value: v} }

// NullValue returns an Optional that is explicitly null.
func NullValue[T any]() Optional[T] { return Optional[T]{Set: true, Null: true} }

// HasValue reports whether the field was sent with a non-null value.
func (o Optional[T]) HasValue() bool { return o.Set && !o.Null }

// JSONValueType is the type of Value, for code that walks JSON by type.
func (Optional[T]) JSONValueType() reflect.Type { return reflect.TypeFor[T]() }

// UnmarshalJSON implements json.Unmarshaler. Fields unknown to T are errors.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	var zero T
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*o = Optional[T]{Set: true, Null: true, Value: zero}
		return nil
	}
	// The strictness of the outer decoder does not reach here.
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var v T
	if err := dec.Decode(&v); err != nil {
		return err
	}
	*o = Optional[T]{Set: true, Value: v}
	return nil
}

// MarshalJSON implements json.Marshaler (null when Null or not set).
func (o Optional[T]) MarshalJSON() ([]byte, error) {
	if !o.Set || o.Null {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}
