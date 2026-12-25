package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Change is the old and new value of one field in an audit event. Field is a
// JSON path such as "name", "parameters[0].value" or "aliases[1]".
type Change struct {
	Field string `bson:"field" json:"field"`
	From  any    `bson:"from" json:"from"`
	To    any    `bson:"to" json:"to"`
}

// Transition is the old and new value of a field that is audited although it
// is not part of the document's API view (such as a category's bindings).
// The values are in the generic JSON form of Snapshot.
type Transition struct{ Before, After any }

// Extra holds the Transitions of a write by field name.
type Extra map[string]Transition

// bookkeeping fields never appear in the audit changes of creates, updates and
// imports, nor in diffs of content (top level only).
var bookkeeping = map[string]bool{
	"id": true, "version": true, "createdAt": true, "updatedAt": true, "createdBy": true, "updatedBy": true,
}

// deleteBookkeeping is what a delete event leaves out: only the id, which is
// the event's objectId. The object is gone, so the event is the only record of
// who created it and of its last version.
var deleteBookkeeping = map[string]bool{"id": true}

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
// leaves, excluding bookkeeping fields (id, version, createdAt, updatedAt,
// createdBy, updatedBy). The result is never nil; it is ordered by field name,
// with array elements in index order.
//
//   - before nil (create, and imports): every leaf of after, with from null.
//   - after nil: every leaf of before, with to null. The audit event of a
//     delete is built by DiffDelete instead, which keeps more.
//   - otherwise: only what differs. Objects are compared key by key and arrays
//     index by index; a value only one side has lists every leaf of it.
//
// An empty array or object that has no counterpart is itself a leaf.
func DiffSnapshots(before, after map[string]any) []Change {
	return diffExcept(bookkeeping, before, after)
}

// DiffDelete returns the changes of a delete event: the complete content
// before the delete, so every leaf of before (the bookkeeping fields
// included, id excepted), with to null.
func DiffDelete(before map[string]any) []Change {
	return diffExcept(deleteBookkeeping, before, nil)
}

func diffExcept(skip map[string]bool, before, after map[string]any) []Change {
	d := differ{out: []Change{}}
	for _, k := range unionKeys(before, after) {
		if !skip[k] {
			d.key(k, k, before, after)
		}
	}
	return d.out
}

// Diff is Snapshot plus DiffSnapshots for two API views; pass nil for the
// missing side of a create or delete.
func Diff(before, after any) ([]Change, error) {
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

func unionKeys(a, b map[string]any) []string {
	all := map[string]any{}
	maps.Copy(all, a)
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}

type differ struct{ out []Change }

func (d *differ) add(field string, from, to any) {
	d.out = append(d.out, Change{Field: field, From: from, To: to})
}

// key compares the value of key k of two objects, found at path.
func (d *differ) key(path, k string, before, after map[string]any) {
	b, inBefore := before[k]
	a, inAfter := after[k]
	switch {
	case inBefore && inAfter:
		d.compare(path, b, a)
	case inAfter:
		d.leaves(path, a, true)
	default:
		d.leaves(path, b, false)
	}
}

// compare lists the differences between two values that both exist.
func (d *differ) compare(path string, b, a any) {
	if reflect.DeepEqual(b, a) {
		return
	}
	bm, bIsMap := b.(map[string]any)
	am, aIsMap := a.(map[string]any)
	if bIsMap && aIsMap {
		for _, k := range unionKeys(bm, am) {
			d.key(path+"."+k, k, bm, am)
		}
		return
	}
	bl, bIsList := b.([]any)
	al, aIsList := a.([]any)
	if bIsList && aIsList {
		for i := range max(len(bl), len(al)) {
			p := elem(path, i)
			switch {
			case i >= len(bl):
				d.leaves(p, al[i], true)
			case i >= len(al):
				d.leaves(p, bl[i], false)
			default:
				d.compare(p, bl[i], al[i])
			}
		}
		return
	}
	// The kind of value changed.
	bc, ac := hasElements(b), hasElements(a)
	if !bc && !ac {
		d.add(path, b, a)
		return
	}
	// One side is expanded into its leaves; keep the other side's own value.
	if !bc && b != nil {
		d.add(path, b, nil)
	}
	if !ac && a != nil {
		d.add(path, nil, a)
	}
	if bc {
		d.leaves(path, b, false)
	}
	if ac {
		d.leaves(path, a, true)
	}
}

// leaves lists every leaf of a value that exists on one side only: the new
// side when added, else the old one.
func (d *differ) leaves(path string, v any, added bool) {
	if hasElements(v) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				d.leaves(path+"."+k, x[k], added)
			}
		case []any:
			for i, e := range x {
				d.leaves(elem(path, i), e, added)
			}
		}
		return
	}
	if added {
		d.add(path, nil, v)
	} else {
		d.add(path, v, nil)
	}
}

func elem(path string, i int) string { return path + "[" + strconv.Itoa(i) + "]" }

// hasElements reports whether v is a non-empty object or array.
func hasElements(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	}
	return false
}

// Changes is the stored form of an event's changes. It decodes both the array
// of Change and the document {field: {before, after}} that events written by
// earlier versions hold, which `partbook migrate` rewrites.
type Changes []Change

// UnmarshalBSONValue implements bson.ValueUnmarshaler.
func (c *Changes) UnmarshalBSONValue(typ byte, data []byte) error {
	raw := bson.RawValue{Type: bson.Type(typ), Value: data}
	switch raw.Type {
	case bson.TypeEmbeddedDocument:
		var doc bson.D
		if err := raw.Unmarshal(&doc); err != nil {
			return fmt.Errorf("decode audit changes: %w", err)
		}
		*c = fromLegacy(doc)
	case bson.TypeArray:
		var list []Change
		if err := raw.Unmarshal(&list); err != nil {
			return fmt.Errorf("decode audit changes: %w", err)
		}
		*c = list
	case bson.TypeNull:
		*c = Changes{}
	default:
		return fmt.Errorf("decode audit changes: unexpected BSON type %s", raw.Type)
	}
	return nil
}

// fromLegacy expands {field: {before, after}} with the same rules as
// DiffSnapshots. Such an event does not mark whether a side was absent or
// null: when every before is null the object was created, and when every
// after is null it was deleted (for an update that reads the same either way).
func fromLegacy(doc bson.D) Changes {
	before, after := map[string]any{}, map[string]any{}
	created, deleted := true, true
	for _, field := range doc {
		sides, _ := JSONValue(field.Value).(map[string]any)
		before[field.Key], after[field.Key] = sides["before"], sides["after"]
		created = created && sides["before"] == nil
		deleted = deleted && sides["after"] == nil
	}
	d := differ{out: []Change{}}
	for _, k := range slices.Sorted(maps.Keys(before)) {
		switch {
		case created:
			d.leaves(k, after[k], true)
		case deleted:
			d.leaves(k, before[k], false)
		default:
			d.compare(k, before[k], after[k])
		}
	}
	return d.out
}

// JSONValue turns a value decoded from BSON into one that marshals as the
// JSON it was stored from: documents (bson.D) become maps, arrays (bson.A)
// slices.
func JSONValue(v any) any {
	switch x := v.(type) {
	case bson.D:
		m := make(map[string]any, len(x))
		for _, e := range x {
			m[e.Key] = JSONValue(e.Value)
		}
		return m
	case bson.A:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = JSONValue(e)
		}
		return out
	}
	return v
}
