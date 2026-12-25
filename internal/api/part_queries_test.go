package api_test

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// badField asserts a 400 invalid_request with one field error, on field.
func (e *env) badField(path, field string) {
	e.t.Helper()
	code, out := e.call("GET", path, "bob", nil)
	errObj, _ := out["error"].(obj)
	if code != 400 || errObj["code"] != "invalid_request" {
		e.t.Errorf("GET %.120s: %d %.200v, want 400 invalid_request", path, code, out)
		return
	}
	if got := fieldCodes(errObj["details"].(obj)); len(got) != 1 || got[field] == "" {
		e.t.Errorf("GET %.120s: fields %v, want %s", path, got, field)
	}
}

func TestPartFilterValueSyntaxAndLength(t *testing.T) {
	e := newEnv(t)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	param := "param." + idOf(length)
	for _, v := range []string{"12 ", "12  mm", "3 mm ", "1/0 mm"} {
		for _, key := range []string{param, param + ".min", param + ".max"} {
			e.badField("/parts?"+url.Values{key: {v}}.Encode(), key)
		}
	}
	// A unit that is only unknown stays unknown_unit.
	code, out := e.call("GET", "/parts?"+url.Values{param: {"12 parsec"}}.Encode(), "bob", nil)
	errBody(t, code, 400, "unknown_unit", out)

	// 96 characters are read (and here end in an unknown unit), 97 are not.
	at := "1 " + strings.Repeat("x", 94)
	code, out = e.call("GET", "/parts?"+url.Values{param: {at}}.Encode(), "bob", nil)
	errBody(t, code, 400, "unknown_unit", out)
	e.badField("/parts?"+url.Values{param: {at + "x"}}.Encode(), param)
}

func TestTextQueryParameters(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	for _, tc := range []struct {
		path, key string
		max       int
	}{
		{"/parts?", "q", 200},
		{"/companies?", "q", 200},
		{"/manufacturer-parts?", "mpn", 100},
		{"/supplier-parts?", "sku", 100},
		{"/audit-events?", "actor", 255},
		{"/audit-events?objectType=part&", "objectId", 255},
		{"/audit-events?", "importId", 255},
	} {
		for _, bad := range []string{"\xff", "a\x00b", strings.Repeat("a", tc.max+1), strings.Repeat("a", 40000)} {
			e.badField(tc.path+url.Values{tc.key: {bad}}.Encode(), tc.key)
		}
		// The limit counts characters, not bytes.
		e.ok(200, "GET", tc.path+url.Values{tc.key: {strings.Repeat("螺", tc.max)}}.Encode(), nil)
	}
	// The longest name is found by the whole of it.
	long := strings.Repeat("螺", 200)
	e.ok(200, "PATCH", partPath(part), obj{"version": 1, "name": long})
	if got := itemNames(e.list("?" + url.Values{"q": {long}}.Encode())); !reflect.DeepEqual(got, []string{long}) {
		t.Errorf("q of a whole name: %v", got)
	}
}

func TestPartCursorNumericKey(t *testing.T) {
	e := newEnv(t)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	sortBy := "param." + idOf(length)
	cursor := func(key string) string {
		b, err := json.Marshal(obj{"s": sortBy, "k": key, "id": bson.NewObjectID().Hex()})
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	for _, key := range []string{
		"1e3", "1e100000000", "0x10", "0b1", "1_000", "1.5", "+1", " 1", "1/0", "1/-2", "1/02",
		strings.Repeat("9", 100000), "1/" + strings.Repeat("9", 100000),
	} {
		e.badField("/parts?sort="+sortBy+"&cursor="+cursor(key), "cursor")
	}
	for _, key := range []string{"0", "-7", "3/4"} {
		e.ok(200, "GET", "/parts?sort="+sortBy+"&cursor="+cursor(key), nil)
	}
}

func TestPartInheritedValuesInFiltersAndParameterSort(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	val := func(v, unit string) []obj {
		return []obj{{"templateId": length["id"], "value": v, "unit": unit}}
	}
	tmpl := e.newPart("a template", cat, obj{"isTemplate": true, "parameters": val("10", "mm")})
	e.newPart("b inherits", cat, obj{"variantOfId": tmpl["id"]})
	e.oldValue(e.newPart("c overrides", cat, obj{"variantOfId": tmpl["id"]}), length, "1", "in") // old data
	e.newPart("d own", cat, obj{"parameters": val("20", "mm")})
	e.newPart("e none", cat, nil)

	id := "param." + idOf(length)
	for query, want := range map[string][]string{
		id + "=10mm":                        {"a template", "b inherits"},
		id + "=1in":                         {"c overrides"},
		id + ".min=11mm":                    {"c overrides", "d own"},
		id + ".max=10mm":                    {"a template", "b inherits"},
		id + ".min=10mm&" + id + ".max=1in": {"a template", "b inherits", "c overrides", "d own"},
		// a and b tie on 10 mm (by id); 20 mm comes before 1 in.
		"sort=" + id: {"a template", "b inherits", "d own", "c overrides", "e none"},
	} {
		got := itemNames(e.list("?" + query))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
		if walked, _ := e.walk("/parts?"+query, 1, "name"); !reflect.DeepEqual(toStrings(walked), want) {
			t.Errorf("%s: walked %v, want %v", query, walked, want)
		}
	}
}

func TestPutParameterAliasUnitChangesNothing(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	p := e.newPart("p", cat, obj{"parameters": []obj{{"templateId": length["id"], "value": "2", "unit": "in"}}})
	before := len(e.auditOf("part", p))
	got := e.ok(200, "PUT", paramPath(p, length), obj{"version": 1, "value": "2", "unit": "inch"})
	if ver(got) != 1 || got["updatedAt"] != p["updatedAt"] {
		t.Errorf("version %v, updatedAt %v", got["version"], got["updatedAt"])
	}
	if unit := got["parameters"].([]any)[0].(obj)["unit"]; unit != "in" {
		t.Errorf("unit %v", unit)
	}
	if after := len(e.auditOf("part", p)); after != before {
		t.Errorf("audit events %d, was %d", after, before)
	}
}

func TestPatchVariantOfTogetherWithIsTemplate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	tmpl := e.newPart("tmpl", cat, obj{"isTemplate": true})
	other := e.newPart("other", cat, obj{"isTemplate": true})

	// isTemplate null is refused and nothing is written.
	code, out := e.call("PATCH", partPath(other), "bob", obj{"version": 1, "variantOfId": tmpl["id"], "isTemplate": nil})
	details := errBody(t, code, 400, "invalid_request", out)
	if got := fieldCodes(details); len(got) != 1 || got["isTemplate"] != "required" {
		t.Errorf("fields %v", got)
	}
	if got := e.ok(200, "GET", partPath(other), nil); ver(got) != 1 || got["variantOfId"] != nil || got["isTemplate"] != true {
		t.Errorf("after the refused patch: %v", got)
	}

	// Alone, variantOfId is refused for a template part; with isTemplate false
	// the final state is checked, and it is valid.
	code, out = e.call("PATCH", partPath(other), "bob", obj{"version": 1, "variantOfId": tmpl["id"]})
	errBody(t, code, 409, "invalid_variant", out)
	got := e.ok(200, "PATCH", partPath(other), obj{"version": 1, "variantOfId": tmpl["id"], "isTemplate": false})
	if got["variantOfId"] != tmpl["id"] || got["isTemplate"] != false {
		t.Errorf("patched: %v", got)
	}

	// A template that still has variants cannot do the same.
	third := e.newPart("third", cat, obj{"isTemplate": true})
	code, out = e.call("PATCH", partPath(tmpl), "bob", obj{"version": 1, "variantOfId": third["id"], "isTemplate": false})
	errBody(t, code, 409, "invalid_variant", out)
}
