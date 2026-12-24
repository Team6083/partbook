package store

import (
	"reflect"
	"testing"
)

type view struct {
	ID          string   `json:"id"`
	Version     int      `json:"version"`
	CreatedAt   string   `json:"createdAt"`
	UpdatedBy   string   `json:"updatedBy"`
	Name        string   `json:"name"`
	ParentID    *string  `json:"parentId"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
}

func p(s string) *string { return &s }

func TestDiffCreateHasNullFromForEveryLeaf(t *testing.T) {
	got, err := Diff(nil, view{ID: "1", Version: 1, Name: "a", Tags: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Field: "description", To: ""}, {Field: "name", To: "a"}, {Field: "parentId"}, {Field: "tags[0]", To: "x"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestDiffUpdateOnlyChangedAndNoBookkeeping(t *testing.T) {
	before := view{ID: "1", Version: 1, CreatedAt: "t0", UpdatedBy: "a", Name: "a", ParentID: p("x"), Tags: []string{"x"}}
	after := view{ID: "1", Version: 2, CreatedAt: "t0", UpdatedBy: "b", Name: "b", ParentID: nil, Tags: []string{"x"}}
	got, err := Diff(before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{Field: "name", From: "a", To: "b"}, {Field: "parentId", From: "x"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
	same, _ := Diff(before, before)
	if same == nil || len(same) != 0 {
		t.Errorf("identical views gave changes %#v", same)
	}
}

func TestDiffArraysAndDelete(t *testing.T) {
	a := view{Tags: []string{"x", "y"}}
	b := view{Tags: []string{"y", "x"}}
	got, _ := Diff(a, b)
	want := []Change{{Field: "tags[0]", From: "x", To: "y"}, {Field: "tags[1]", From: "y", To: "x"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("array order change: %v", got)
	}
	del, _ := Diff(view{Name: "a", Tags: []string{}}, nil)
	want = []Change{{Field: "description", From: ""}, {Field: "name", From: "a"}, {Field: "parentId"}, {Field: "tags", From: []any{}}}
	if !reflect.DeepEqual(del, want) {
		t.Errorf("delete changes %#v", del)
	}
}

func TestDiffNestedPaths(t *testing.T) {
	param := func(v string, u any) map[string]any { return map[string]any{"value": v, "unit": u} }
	list := func(v ...any) []any { return append([]any{}, v...) }
	tests := []struct {
		name          string
		before, after map[string]any
		want          []Change
	}{
		{"leaf of an element",
			map[string]any{"parameters": list(param("1", "mm"))}, map[string]any{"parameters": list(param("2", "mm"))},
			[]Change{{Field: "parameters[0].value", From: "1", To: "2"}}},
		{"element added, with its null leaves",
			map[string]any{"parameters": list()}, map[string]any{"parameters": list(param("1", nil))},
			[]Change{{Field: "parameters[0].unit"}, {Field: "parameters[0].value", To: "1"}}},
		{"element removed",
			map[string]any{"aliases": list("a", "b")}, map[string]any{"aliases": list("a")},
			[]Change{{Field: "aliases[1]", From: "b"}}},
		{"empty list created", nil, map[string]any{"parameters": list()},
			[]Change{{Field: "parameters", To: []any{}}}},
		{"empty object deleted", map[string]any{"o": map[string]any{}}, nil,
			[]Change{{Field: "o", From: map[string]any{}}}},
		{"object keys",
			map[string]any{"o": map[string]any{"a": 1.0, "b": 2.0}}, map[string]any{"o": map[string]any{"b": 3.0, "c": nil}},
			[]Change{{Field: "o.a", From: 1.0}, {Field: "o.b", From: 2.0, To: 3.0}, {Field: "o.c"}}},
		{"null to list", map[string]any{"c": nil}, map[string]any{"c": list("a")},
			[]Change{{Field: "c[0]", To: "a"}}},
		{"list to null", map[string]any{"c": list("a")}, map[string]any{"c": nil},
			[]Change{{Field: "c[0]", From: "a"}}},
		{"scalar to list keeps the old value", map[string]any{"c": "s"}, map[string]any{"c": list("a")},
			[]Change{{Field: "c", From: "s"}, {Field: "c[0]", To: "a"}}},
		{"list to scalar keeps the new value", map[string]any{"c": list("a")}, map[string]any{"c": "s"},
			[]Change{{Field: "c", To: "s"}, {Field: "c[0]", From: "a"}}},
		{"empty list to null", map[string]any{"c": list()}, map[string]any{"c": nil},
			[]Change{{Field: "c", From: []any{}}}},
		{"bookkeeping names are only special at the top",
			map[string]any{"version": 1.0, "o": map[string]any{"version": 1.0}},
			map[string]any{"version": 2.0, "o": map[string]any{"version": 2.0}},
			[]Change{{Field: "o.version", From: 1.0, To: 2.0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DiffSnapshots(tt.before, tt.after); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestDiffIndexesAreInNumericOrder(t *testing.T) {
	tags := make([]string, 11)
	got, _ := Diff(nil, map[string]any{"tags": tags})
	if len(got) != 11 || got[2].Field != "tags[2]" || got[10].Field != "tags[10]" {
		t.Errorf("order: %v", got)
	}
}

func TestSnapshotIsDeepCopy(t *testing.T) {
	v := view{Tags: []string{"x"}}
	snap, _ := Snapshot(v)
	v.Tags[0] = "changed"
	if snap["tags"].([]any)[0] != "x" {
		t.Error("snapshot aliases the source")
	}
}
