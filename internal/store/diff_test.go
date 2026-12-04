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

func TestDiffCreateHasNullBeforeForEveryField(t *testing.T) {
	got, err := Diff(nil, view{ID: "1", Version: 1, Name: "a", Tags: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Change{
		"name": {After: "a"}, "parentId": {After: nil}, "tags": {After: []any{"x"}}, "description": {After: ""},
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
	want := map[string]Change{"name": {Before: "a", After: "b"}, "parentId": {Before: "x", After: nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
	same, _ := Diff(before, before)
	if len(same) != 0 {
		t.Errorf("identical views gave changes %v", same)
	}
}

func TestDiffArraysAndDelete(t *testing.T) {
	a := view{Tags: []string{"x", "y"}}
	b := view{Tags: []string{"y", "x"}}
	got, _ := Diff(a, b)
	if _, ok := got["tags"]; !ok || len(got) != 1 {
		t.Errorf("array order change not detected: %v", got)
	}
	del, _ := Diff(view{Name: "a"}, nil)
	if c := del["name"]; c.Before != "a" || c.After != nil {
		t.Errorf("delete change %v", c)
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
