package optional_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/optional"
)

type patch struct {
	Name   optional.Optional[string]   `json:"name"`
	Parent optional.Optional[string]   `json:"parentId"`
	Tags   optional.Optional[[]string] `json:"tags"`
}

func TestAbsentNullValue(t *testing.T) {
	var p patch
	if err := json.Unmarshal([]byte(`{"parentId":null,"name":"x","tags":["a"]}`), &p); err != nil {
		t.Fatal(err)
	}
	if !p.Parent.Set || !p.Parent.Null || p.Parent.HasValue() {
		t.Errorf("parentId: %+v", p.Parent)
	}
	if !p.Name.HasValue() || p.Name.Value != "x" {
		t.Errorf("name: %+v", p.Name)
	}
	if !p.Tags.HasValue() || len(p.Tags.Value) != 1 {
		t.Errorf("tags: %+v", p.Tags)
	}
	var q patch
	if err := json.Unmarshal([]byte(`{}`), &q); err != nil {
		t.Fatal(err)
	}
	if q.Name.Set || q.Parent.Set || q.Tags.Set {
		t.Errorf("absent fields marked set: %+v", q)
	}
}

func TestWrongTypeIsAnError(t *testing.T) {
	var p patch
	if err := json.Unmarshal([]byte(`{"name":5}`), &p); err == nil {
		t.Error("number accepted for a string field")
	}
}

func TestStrictDecoderStillRejectsUnknownFields(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"nope":1}`))
	dec.DisallowUnknownFields()
	var p patch
	if err := dec.Decode(&p); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestMarshal(t *testing.T) {
	b, _ := json.Marshal(struct {
		A optional.Optional[string]
		B optional.Optional[string]
	}{A: optional.Of("v"), B: optional.NullValue[string]()})
	if string(b) != `{"A":"v","B":null}` {
		t.Errorf("got %s", b)
	}
}

func TestOptionalRejectsUnknownFields(t *testing.T) {
	var v struct {
		List optional.Optional[[]struct {
			A int `json:"a"`
		}] `json:"list"`
	}
	if err := json.Unmarshal([]byte(`{"list":[{"a":1,"b":2}]}`), &v); err == nil {
		t.Error("accepted")
	}
}
