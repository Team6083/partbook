package api_test

import (
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

func strs(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestCompanyAliasesAndDefaultCurrency(t *testing.T) {
	e := newEnv(t)
	// Defaults: aliases is [] (never null), defaultCurrency null.
	plain := e.company("Plain", true, false)
	if !reflect.DeepEqual(plain["aliases"], []any{}) || plain["defaultCurrency"] != nil {
		t.Errorf("defaults: %v", plain)
	}
	// aliases: null on create means none.
	n := e.ok(201, "POST", "/companies", obj{"name": "NullAliases", "isSupplier": true, "aliases": nil})
	if !reflect.DeepEqual(n["aliases"], []any{}) {
		t.Errorf("null aliases on create: %v", n)
	}

	c := e.ok(201, "POST", "/companies", obj{"name": "Acme Corporation", "isSupplier": true,
		"aliases": []any{"ACME", "Acme Corp"}, "defaultCurrency": "TWD", "website": "http://acme.example"})
	if !reflect.DeepEqual(strs(c["aliases"]), []string{"ACME", "Acme Corp"}) || c["defaultCurrency"] != "TWD" || c["website"] != "http://acme.example" {
		t.Errorf("created: %v", c)
	}
	if _, has := c["nameKeys"]; has {
		t.Errorf("nameKeys leaked: %v", c)
	}
	if got := e.ok(200, "GET", path("/companies", c), nil); !reflect.DeepEqual(got, c) {
		t.Errorf("GET differs:\n%v\n%v", got, c)
	}

	// PATCH aliases replaces the whole array; the same aliases are a no-op.
	same := e.ok(200, "PATCH", path("/companies", c), obj{"version": 1, "aliases": []any{"ACME", "Acme Corp"}, "defaultCurrency": "TWD"})
	if same["version"] != float64(1) {
		t.Errorf("no-op patch bumped version: %v", same)
	}
	if got := e.auditOf("company", c); !reflect.DeepEqual(got, []string{"create"}) {
		t.Errorf("no-op patch wrote audit: %v", got)
	}
	p := e.ok(200, "PATCH", path("/companies", c), obj{"version": 1, "aliases": []any{"Acme Co"}, "defaultCurrency": "USD"})
	if p["version"] != float64(2) || !reflect.DeepEqual(strs(p["aliases"]), []string{"Acme Co"}) || p["defaultCurrency"] != "USD" {
		t.Errorf("patched: %v", p)
	}
	evs := e.audit(bson.D{{Key: "objectType", Value: "company"}, {Key: "action", Value: "update"}})
	ch := byField(evs[len(evs)-1].Changes)
	if ch["aliases[0]"] != (store.Change{Field: "aliases[0]", From: "ACME", To: "Acme Co"}) ||
		ch["aliases[1]"] != (store.Change{Field: "aliases[1]", From: "Acme Corp"}) {
		t.Errorf("audit lacks aliases: %v", ch)
	}
	if _, ok := ch["defaultCurrency"]; !ok {
		t.Errorf("audit lacks defaultCurrency: %v", ch)
	}
	// Old aliases are free again; null clears the currency; [] clears aliases.
	e.ok(201, "POST", "/companies", obj{"name": "Other", "isSupplier": true, "aliases": []any{"acme corp"}})
	p = e.ok(200, "PATCH", path("/companies", c), obj{"version": 2, "aliases": []any{}, "defaultCurrency": nil})
	if !reflect.DeepEqual(p["aliases"], []any{}) || p["defaultCurrency"] != nil || p["version"] != float64(3) {
		t.Errorf("cleared: %v", p)
	}
}

func TestCompanyAliasValidation(t *testing.T) {
	e := newEnv(t)
	many := []any{}
	for i := 0; i < 21; i++ {
		many = append(many, strings.Repeat("a", i+1))
	}
	cases := []struct {
		name  string
		body  obj
		field string
		code  string
	}{
		{"alias equals name", obj{"name": "Acme", "aliases": []any{"acme"}}, "aliases[0]", "duplicate"},
		{"aliases repeat", obj{"name": "Acme", "aliases": []any{"x", "y", "X"}}, "aliases[2]", "duplicate"},
		{"empty alias", obj{"name": "Acme", "aliases": []any{""}}, "aliases[0]", "required"},
		{"alias whitespace", obj{"name": "Acme", "aliases": []any{"x "}}, "aliases[0]", "surrounding_whitespace"},
		{"alias too long", obj{"name": "Acme", "aliases": []any{strings.Repeat("a", 101)}}, "aliases[0]", "too_long"},
		{"too many aliases", obj{"name": "Acme", "aliases": many}, "aliases", "too_long"},
		{"aliases not array", obj{"name": "Acme", "aliases": "x"}, "", ""},
		{"lowercase currency", obj{"name": "Acme", "defaultCurrency": "twd"}, "defaultCurrency", "invalid"},
		{"long currency", obj{"name": "Acme", "defaultCurrency": "TWDD"}, "defaultCurrency", "invalid"},
		{"short currency", obj{"name": "Acme", "defaultCurrency": "TW"}, "defaultCurrency", "invalid"},
		{"empty currency", obj{"name": "Acme", "defaultCurrency": ""}, "defaultCurrency", "invalid"},
		{"digit currency", obj{"name": "Acme", "defaultCurrency": "T1D"}, "defaultCurrency", "invalid"},
	}
	for _, tc := range cases {
		tc.body["isSupplier"] = true
		d := e.expectErr("POST", "/companies", tc.body, 400, "invalid_request")
		if tc.field == "" {
			continue
		}
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("%s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
	if e.count("companies") != 0 {
		t.Error("invalid companies were stored")
	}

	c := e.ok(201, "POST", "/companies", obj{"name": "Acme", "isSupplier": true, "aliases": []any{"One"}})
	for _, tc := range []struct {
		name  string
		body  obj
		field string
		code  string
	}{
		{"null aliases", obj{"version": 1, "aliases": nil}, "aliases", "required"},
		{"alias equals name", obj{"version": 1, "aliases": []any{"ACME"}}, "aliases[0]", "duplicate"},
		{"rename to an alias", obj{"version": 1, "name": "one"}, "aliases[0]", "duplicate"},
		{"bad currency", obj{"version": 1, "defaultCurrency": "usd"}, "defaultCurrency", "invalid"},
		{"duplicate aliases", obj{"version": 1, "aliases": []any{"a", "A"}}, "aliases[1]", "duplicate"},
	} {
		d := e.expectErr("PATCH", path("/companies", c), tc.body, 400, "invalid_request")
		if got := fieldCodes(d)[tc.field]; got != tc.code {
			t.Errorf("patch %s: field %s code %q, want %q (%v)", tc.name, tc.field, got, tc.code, d)
		}
	}
}

func TestCompanyNameLengthAndHTTPWebsite(t *testing.T) {
	e := newEnv(t)
	ok := e.ok(201, "POST", "/companies", obj{"name": strings.Repeat("n", 200), "isSupplier": true, "website": "http://plain.example"})
	if ok["website"] != "http://plain.example" {
		t.Errorf("http website: %v", ok)
	}
	d := e.expectErr("POST", "/companies", obj{"name": strings.Repeat("n", 201), "isSupplier": true}, 400, "invalid_request")
	if fieldCodes(d)["name"] != "too_long" {
		t.Errorf("201 chars: %v", d)
	}
	e.ok(200, "PATCH", path("/companies", ok), obj{"version": 1, "website": "https://secure.example"})
	d = e.expectErr("PATCH", path("/companies", ok), obj{"version": 2, "name": strings.Repeat("m", 201)}, 400, "invalid_request")
	if fieldCodes(d)["name"] != "too_long" {
		t.Errorf("patch 201 chars: %v", d)
	}
	e.expectErr("POST", "/companies", obj{"name": "W", "isSupplier": true, "website": ""}, 400, "invalid_request")
	// Other entities keep their limit of 100.
	e.expectErr("POST", "/categories", obj{"name": strings.Repeat("c", 101)}, 400, "invalid_request")
}

func TestCompanyAliasUniquenessAcrossCompanies(t *testing.T) {
	e := newEnv(t)
	a := e.ok(201, "POST", "/companies", obj{"name": "Alpha", "isSupplier": true, "aliases": []any{"Al"}})
	b := e.company("Beta", true, false)

	collide := func(method, p string, body obj, field, value string) {
		t.Helper()
		d := e.expectErr(method, p, body, 409, "duplicate")
		if got := fieldCodes(d)[field]; got != "duplicate" || d["value"] != value {
			t.Errorf("%v: details %v, want field %s value %s", body, d, field, value)
		}
	}
	// A new company's name equals another's alias (case-insensitively), its alias
	// equals another's name or alias.
	collide("POST", "/companies", obj{"name": "AL", "isSupplier": true}, "name", "AL")
	collide("POST", "/companies", obj{"name": "New", "isSupplier": true, "aliases": []any{"ALPHA"}}, "aliases[0]", "ALPHA")
	collide("POST", "/companies", obj{"name": "New", "isSupplier": true, "aliases": []any{"fine", "aL"}}, "aliases[1]", "aL")
	// Patches.
	collide("PATCH", path("/companies", b), obj{"version": 1, "aliases": []any{"alpha"}}, "aliases[0]", "alpha")
	collide("PATCH", path("/companies", b), obj{"version": 1, "aliases": []any{"al"}}, "aliases[0]", "al")
	collide("PATCH", path("/companies", b), obj{"version": 1, "name": "al"}, "name", "al")
	// Beta's own name as alias of Alpha.
	collide("PATCH", path("/companies", a), obj{"version": 1, "aliases": []any{"BETA"}}, "aliases[0]", "BETA")
	if got := e.count("companies"); got != 2 {
		t.Errorf("companies: %d", got)
	}
	// Free values work, and a company may keep its own values on patch.
	e.ok(200, "PATCH", path("/companies", b), obj{"version": 1, "aliases": []any{"Bee"}})
	e.ok(200, "PATCH", path("/companies", a), obj{"version": 1, "name": "Alpha", "aliases": []any{"Al", "Alp"}})
}

func TestCompanyListMatchesAliases(t *testing.T) {
	e := newEnv(t)
	e.ok(201, "POST", "/companies", obj{"name": "Yageo", "isSupplier": true, "aliases": []any{"國巨", "YAGEO Corp."}})
	e.company("Murata", true, false)
	names := func(q string) []any { return itemKeys(e.ok(200, "GET", "/companies"+q, nil), "name") }
	if got := names("?q=corp."); !reflect.DeepEqual(got, []any{"Yageo"}) {
		t.Errorf("q=corp.: %v", got)
	}
	if got := names("?q=%E5%9C%8B"); !reflect.DeepEqual(got, []any{"Yageo"}) {
		t.Errorf("q=alias: %v", got)
	}
	if got := names("?q=MURA"); !reflect.DeepEqual(got, []any{"Murata"}) {
		t.Errorf("q=name: %v", got)
	}
	if got := names("?q=."); !reflect.DeepEqual(got, []any{"Yageo"}) { // escaped: not a wildcard
		t.Errorf("q=.: %v", got)
	}
}

func TestImportCompaniesWithAliases(t *testing.T) {
	e := newEnv(t)
	ex := e.ok(201, "POST", "/companies", obj{"name": "Existing", "isSupplier": true, "aliases": []any{"Old Name"}})
	body := obj{"companies": []any{
		obj{"ref": "a", "name": "Alpha", "isSupplier": true, "aliases": []any{"Al"}, "defaultCurrency": "EUR"},
		obj{"ref": "b", "name": "Beta", "isSupplier": true, "aliases": []any{"al"}},         // alias of the item before
		obj{"ref": "c", "name": "ALPHA", "isSupplier": true},                                // name of the item before
		obj{"ref": "d", "name": "Delta", "isSupplier": true, "aliases": []any{"old name"}},  // alias of an existing company
		obj{"ref": "e", "name": "Echo", "isSupplier": true, "aliases": []any{"EXISTING"}},   // name of an existing company
		obj{"ref": "f", "name": "Foxtrot", "isSupplier": true, "aliases": []any{"Foxtrot"}}, // own name: service 400
		obj{"id": ex["id"], "version": 1, "aliases": []any{"Alpha"}},                        // alias of an earlier item
		obj{"ref": "g", "name": "Golf", "isSupplier": true, "defaultCurrency": "usd"},       // bad currency
	}}
	before := e.counts()
	rep := e.impOK("true", body)
	wantErrs(t, rep, "companies", 0)
	wantErrs(t, rep, "companies", 1, "duplicate:aliases[0]")
	wantErrs(t, rep, "companies", 2, "duplicate:name")
	wantErrs(t, rep, "companies", 3, "duplicate:aliases[0]")
	wantErrs(t, rep, "companies", 4, "duplicate:aliases[0]")
	wantErrs(t, rep, "companies", 5, "invalid_request:aliases[0]")
	wantErrs(t, rep, "companies", 6, "duplicate:aliases[0]")
	wantErrs(t, rep, "companies", 7, "invalid_request:defaultCurrency")
	e.requireUnchanged(before)

	good := obj{"companies": []any{
		obj{"ref": "a", "name": "Alpha", "isSupplier": true, "aliases": []any{"Al"}, "defaultCurrency": "EUR"},
		obj{"id": ex["id"], "version": 1, "aliases": []any{"Old Name", "Ex"}, "defaultCurrency": "JPY"},
	}}
	rep = e.impOK("false", good)
	id := rep["createdIds"].(obj)["a"].(string)
	got := e.ok(200, "GET", "/companies/"+id, nil)
	if !reflect.DeepEqual(strs(got["aliases"]), []string{"Al"}) || got["defaultCurrency"] != "EUR" {
		t.Errorf("imported: %v", got)
	}
	got = e.ok(200, "GET", path("/companies", ex), nil)
	if !reflect.DeepEqual(strs(got["aliases"]), []string{"Old Name", "Ex"}) || got["defaultCurrency"] != "JPY" || got["version"] != float64(2) {
		t.Errorf("updated: %v", got)
	}
	// Re-sending the same aliases is unchanged.
	rep = e.impOK("true", obj{"companies": []any{obj{"id": ex["id"], "version": 2, "aliases": []any{"Old Name", "Ex"}}}})
	wantAction(t, rep, "companies", 0, "unchanged")
}
