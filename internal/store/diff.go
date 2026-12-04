package store

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// Change is the before and after value of one field in an audit event.
type Change struct {
	Before any `bson:"before" json:"before"`
	After  any `bson:"after" json:"after"`
}

// bookkeeping fields never appear in audit changes.
var bookkeeping = map[string]bool{
	"id": true, "version": true, "createdAt": true, "updatedAt": true, "createdBy": true, "updatedBy": true,
}

// Snapshot converts v (normally an API view struct) into the generic JSON
// form used for diffing: maps, slices, strings, float64, bool, nil. Because it
// is a deep copy, later changes to v do not affect the snapshot.
func Snapshot(v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return m, nil
}

// DiffSnapshots compares two snapshots (see Snapshot) and returns the changed
// fields as {before, after}, excluding bookkeeping fields (id, version,
// createdAt, updatedAt, createdBy, updatedBy).
//
//   - before nil (create, and imports): every field of after, with before null.
//   - after nil (delete): every field of before, with after null.
//   - otherwise: only fields whose value differs.
func DiffSnapshots(before, after map[string]any) map[string]Change {
	out := map[string]Change{}
	for k, a := range after {
		if bookkeeping[k] {
			continue
		}
		if before == nil {
			out[k] = Change{After: a}
			continue
		}
		if b, ok := before[k]; !ok || !reflect.DeepEqual(b, a) {
			out[k] = Change{Before: before[k], After: a}
		}
	}
	for k, b := range before {
		if bookkeeping[k] {
			continue
		}
		if _, ok := after[k]; !ok {
			out[k] = Change{Before: b}
		}
	}
	return out
}

// Diff is Snapshot plus DiffSnapshots for two API views; pass nil for the
// missing side of a create or delete.
func Diff(before, after any) (map[string]Change, error) {
	b, err := Snapshot(before)
	if err != nil {
		return nil, err
	}
	a, err := Snapshot(after)
	if err != nil {
		return nil, err
	}
	return DiffSnapshots(b, a), nil
}
