package api_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
)

// groupData is a category requiring a length, with template parts and
// ordinary parts:
//
//	M3 screw  variants of 6, 8 and (inactive) 10 mm
//	M4 screw  variants of 10 and 12 mm
//	M5 screw  inactive, with an active variant of 10 mm
//	Nut       template part without variants
//	Rail      template part of 10 mm, one variant inheriting it, one of 20 mm
//	Spacer    ordinary part without a length
//	Washer    ordinary part of 10 mm
type groupData struct {
	e                *env
	cat, length      obj
	maker, shop      obj
	m3, m4, m5, rail obj
	m3x8             obj
}

func newGroupData(t *testing.T) groupData {
	t.Helper()
	e := newEnv(t)
	d := groupData{e: e}
	d.cat = e.category("c", nil)
	d.length = e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+idOf(d.cat)+"/parameters",
		obj{"version": 1, "parameters": []obj{{"templateId": d.length["id"], "required": true}}})
	d.maker = e.company("Maker", true, false)
	d.shop = e.company("Shop", false, true)

	// Few distinct times, so that -updatedAt has ties.
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	second := 0
	part := func(name, length string, extra obj) obj {
		if length != "" {
			extra["parameters"] = []obj{{"templateId": d.length["id"], "value": length, "unit": "mm"}}
		}
		p := e.newPart(name, d.cat, extra)
		second++
		e.setUpdatedAt(p, base.Add(time.Duration(second%4)*time.Second))
		return p
	}
	// A template part without a length leaves it to its variants.
	tmpl := func(name, length string) obj {
		list := []any{}
		if length == "" {
			list = append(list, d.length["id"])
		}
		return part(name, length, obj{"isTemplate": true, "variantParameters": list})
	}
	variant := func(of obj, name, length string) obj { return part(name, length, obj{"variantOfId": of["id"]}) }

	d.m3 = tmpl("M3 screw", "")
	variant(d.m3, "M3x6", "6")
	d.m3x8 = variant(d.m3, "M3x8", "8")
	e.setStatus(variant(d.m3, "M3x10", "10"), "inactive")
	d.m4 = tmpl("M4 screw", "")
	variant(d.m4, "M4x10", "10")
	variant(d.m4, "M4x12", "12")
	d.m5 = tmpl("M5 screw", "")
	variant(d.m5, "M5x10", "10")
	e.setStatus(d.m5, "inactive")
	tmpl("Nut", "")
	d.rail = tmpl("Rail", "10")
	variant(d.rail, "Rail A", "")
	e.oldValue(variant(d.rail, "Rail B", ""), d.length, "20", "mm") // overrides: old data
	part("Spacer", "", obj{})
	part("Washer", "10", obj{})
	return d
}

// allPages walks GET /parts with the query and page size and returns the
// items, checking that only the last page is short and that none repeats.
func (e *env) allPages(query string, limit int) []obj {
	e.t.Helper()
	var out []obj
	seen := map[any]bool{}
	for cursor := ""; ; {
		u := fmt.Sprintf("?%s&limit=%d", query, limit)
		if cursor != "" {
			u += "&cursor=" + cursor
		}
		page := e.list(u)
		items := page["items"].([]any)
		for _, it := range items {
			if seen[it.(obj)["id"]] {
				e.t.Fatalf("%s: %v twice", u, it.(obj)["name"])
			}
			seen[it.(obj)["id"]] = true
			out = append(out, it.(obj))
		}
		cursor, _ = page["nextCursor"].(string)
		if cursor == "" {
			if len(items) == 0 && len(out) > 0 {
				e.t.Fatalf("%s: empty last page", u)
			}
			return out
		}
		if len(items) != limit {
			e.t.Fatalf("%s: %d items on a page that has a next one", u, len(items))
		}
	}
}

// rows describes items as their names, template parts with matching/total.
func rows(items []obj) []string {
	out := []string{}
	for _, it := range items {
		s := it["name"].(string)
		if c, ok := it["variantCounts"].(obj); ok {
			s += fmt.Sprintf(" %v/%v", c["matching"], c["total"])
		}
		out = append(out, s)
	}
	return out
}

func TestGroupVariants(t *testing.T) {
	d := newGroupData(t)
	e := d.e
	e.mpart(d.m3x8, d.maker, "DIN912-8", nil)
	e.spart(d.m3x8, d.shop, obj{"sku": "SKU-777"})
	length := "param." + idOf(d.length)

	for query, want := range map[string][]string{
		// M5 screw is inactive but its variant is not.
		"": {"M3 screw 2/2", "M4 screw 2/2", "M5 screw 1/1", "Nut 0/0", "Rail 2/2", "Spacer", "Washer"},
		// Only variants match.
		length + "=8mm":      {"M3 screw 1/2"},
		length + "=10mm":     {"M4 screw 1/2", "M5 screw 1/1", "Rail 1/2", "Washer"},
		length + ".min=12mm": {"M4 screw 1/2", "Rail 1/2"},
		"q=x6":               {"M3 screw 1/2"},
		"q=din912":           {"M3 screw 1/2"},
		"q=sku-77":           {"M3 screw 1/2"},
		"q=screw":            {"M3 screw 0/2", "M4 screw 0/2"}, // M5 is inactive, its variant is M5x10
		"q=rail":             {"Rail 2/2"},
		"q=washer":           {"Washer"},
		"q=nothing":          {},
		"status=inactive":    {"M3 screw 1/1", "M5 screw 0/0"},
		"status=all":         {"M3 screw 3/3", "M4 screw 2/2", "M5 screw 1/1", "Nut 0/0", "Rail 2/2", "Spacer", "Washer"},
		// Template parts are never missing parameters.
		"missingParameters=true":  {"Spacer"},
		"missingParameters=false": {"M3 screw 2/2", "M4 screw 2/2", "M5 screw 1/1", "Nut 0/0", "Rail 2/2", "Washer"},
		"isTemplate=true":         {"M3 screw 0/2", "M4 screw 0/2", "Nut 0/0", "Rail 0/2"},
		"isTemplate=false":        {"M3 screw 2/2", "M4 screw 2/2", "M5 screw 1/1", "Rail 2/2", "Spacer", "Washer"},
		// Rows sort by their own value; those without one come last, by id.
		"sort=" + length: {"Rail 2/2", "Washer", "M3 screw 2/2", "M4 screw 2/2", "M5 screw 1/1", "Nut 0/0", "Spacer"},
		"sort=" + length + "&missingParameters=true": {"Spacer"},
	} {
		if got := rows(e.allPages("groupVariants=true&"+query, 200)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
}

// Whatever the filters, the rows are the parts that are no variant and match
// or have a matching variant, in the order their own fields give, and matching
// is the size of the expansion.
func TestGroupVariantsAgainstPlainList(t *testing.T) {
	d := newGroupData(t)
	e := d.e
	length := "param." + idOf(d.length)
	ids := func(items []obj) []any {
		out := []any{}
		for _, it := range items {
			out = append(out, it["id"])
		}
		return out
	}

	for _, status := range []string{"active", "inactive", "all"} {
		total := map[any]int{}
		for _, p := range e.allPages("status=all", 200) {
			if of := p["variantOfId"]; of != nil && (status == "all" || p["status"] == status) {
				total[of]++
			}
		}
		for _, filter := range []string{
			"", "q=screw", "q=x1", "q=a", "isTemplate=true", "isTemplate=false", "categoryId=" + idOf(d.cat),
			"trackingMode=quantity", "isVirtual=true",
			length + "=10mm", length + ".min=8mm&" + length + ".max=12mm", length + "=10mm&q=screw",
			"missingParameters=true", "missingParameters=false",
		} {
			filter += "&status=" + status
			isRow, matching := map[any]bool{}, map[any]int{}
			for _, p := range e.allPages(filter, 200) {
				if of := p["variantOfId"]; of != nil {
					isRow[of] = true
					matching[of]++
				} else {
					isRow[p["id"]] = true
				}
			}
			for of, n := range matching {
				if got := len(e.allPages(filter+"&variantOf="+of.(string), 1)); got != n {
					t.Fatalf("%s variantOf: %d, want %d", filter, got, n)
				}
			}
			for _, sortBy := range []string{"name", "-updatedAt", length} {
				query := "groupVariants=true&" + filter + "&sort=" + sortBy
				want := []any{}
				for _, id := range ids(e.allPages("status=all&sort="+sortBy, 200)) {
					if isRow[id] {
						want = append(want, id)
					}
				}
				for _, limit := range []int{1, 2, 3, max(len(want), 1), 200} {
					items := e.allPages(query, limit)
					if got := ids(items); !reflect.DeepEqual(got, want) {
						t.Fatalf("%s limit %d: %v", query, limit, rows(items))
					}
					for _, it := range items {
						var counts any
						if it["isTemplate"] == true {
							counts = obj{"total": float64(total[it["id"]]), "matching": float64(matching[it["id"]])}
						}
						if !reflect.DeepEqual(it["variantCounts"], counts) {
							t.Fatalf("%s %v: counts %v, want %v", query, it["name"], it["variantCounts"], counts)
						}
					}
				}
			}
		}
	}
}

func TestGroupVariantsInclude(t *testing.T) {
	d := newGroupData(t)
	e := d.e
	own := e.mpart(d.rail, d.maker, "R-1", nil)
	e.mpart(d.m3x8, d.maker, "M-8", nil)
	for _, query := range []string{"?groupVariants=true", "?groupVariants=true&sort=param." + idOf(d.length)} {
		items := itemsBy(e.list(query+"&include=manufacturerParts"), "name")
		if got, want := items["Rail"]["manufacturerParts"], []any{summary(own, d.maker)}; !reflect.DeepEqual(got, want) {
			t.Errorf("Rail: %v, want %v", got, want)
		}
		// The variant's are not the row's.
		if got := items["M3 screw"]["manufacturerParts"]; !reflect.DeepEqual(got, []any{}) {
			t.Errorf("M3 screw: %v", got)
		}
		if items["M3 screw"]["variantCounts"] == nil {
			t.Error("no variantCounts with include")
		}
	}
}

func TestGroupVariantsValidation(t *testing.T) {
	d := newGroupData(t)
	e := d.e
	for _, query := range []string{
		"groupVariants=yes", "groupVariants=", "groupVariants=1", "groupVariants=true&variantOf=" + idOf(d.m3),
	} {
		details := e.expectErr("GET", "/parts?"+query, nil, 400, "invalid_request")
		if got := fieldCodes(details); !reflect.DeepEqual(got, map[string]string{"groupVariants": "invalid"}) {
			t.Errorf("%s: %v", query, got)
		}
	}
	// false is the plain list, and the variants list does not know it.
	for plain, with := range map[string]string{
		"/parts":                         "/parts?groupVariants=false",
		"/parts?variantOf=" + idOf(d.m3): "/parts?groupVariants=false&variantOf=" + idOf(d.m3),
		partPath(d.m3) + "/variants":     partPath(d.m3) + "/variants?groupVariants=true",
	} {
		want := e.ok(200, "GET", plain, nil)
		if got := e.ok(200, "GET", with, nil); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", with, got, want)
		}
		for _, it := range want["items"].([]any) {
			if _, ok := it.(obj)["variantCounts"]; ok {
				t.Errorf("%s: variantCounts", plain)
			}
		}
	}
}

// operations runs a GET and counts the reads and aggregations it made per
// collection and profiler op.
func (e *env) operations(path string) map[string]int {
	e.t.Helper()
	ctx := context.Background()
	db := e.st.DB
	// The profiler is off here, which dropping its collection requires.
	if err := db.Collection("system.profile").Drop(ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: 2}}).Err(); err != nil {
		e.t.Fatal(err)
	}
	e.ok(200, "GET", path, nil)
	if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: 0}}).Err(); err != nil {
		e.t.Fatal(err)
	}
	cur, err := db.Collection("system.profile").Find(ctx, bson.D{})
	if err != nil {
		e.t.Fatal(err)
	}
	var ops []struct {
		Op string `bson:"op"`
		NS string `bson:"ns"`
	}
	if err := cur.All(ctx, &ops); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]int{}
	for _, o := range ops {
		coll := strings.TrimPrefix(o.NS, db.Name()+".")
		if slices.Contains([]string{store.Parts, store.Categories, store.CategoryParameters, store.ManufacturerParts, store.SupplierParts}, coll) {
			out[o.Op+" "+coll]++
		}
	}
	return out
}

func TestGroupVariantsQueryCount(t *testing.T) {
	d := newGroupData(t)
	e := d.e
	length := "param." + idOf(d.length)
	queries := []string{"", "&q=M3", "&" + length + "=10mm", "&missingParameters=false", "&sort=" + length, "&sort=-updatedAt"}
	before := map[string]map[string]int{}
	for _, q := range queries {
		plain := e.operations("/parts?x=1" + q)
		if got := e.operations("/parts?groupVariants=false" + q); !reflect.DeepEqual(got, plain) {
			t.Errorf("%s: groupVariants=false: %v, want %v", q, got, plain)
		}
		// Only the relevance sort, the default with q, takes an aggregation.
		want := 0
		if strings.Contains(q, "q=") {
			want = 1
		}
		if n := plain["command "+store.Parts]; n != want {
			t.Errorf("%s: the plain list aggregates %d times, want %d", q, n, want)
		}
		before[q] = e.operations("/parts?groupVariants=true" + q)
	}
	// Browsing: the variant counts and the totals.
	if got := before[""]["command "+store.Parts]; got != 2 {
		t.Errorf("aggregations: %d (%v)", got, before[""])
	}
	for i := range 5 {
		of := e.tmplPart(fmt.Sprintf("M3 more %d", i), d.cat, d.length)
		for j := range 3 {
			e.newPart(fmt.Sprintf("M3 more %d-%d", i, j), d.cat, obj{"variantOfId": of["id"],
				"parameters": []obj{{"templateId": d.length["id"], "value": "10", "unit": "mm"}}})
		}
	}
	for _, q := range queries {
		if got := e.operations("/parts?groupVariants=true" + q); !reflect.DeepEqual(got, before[q]) {
			t.Errorf("%s: more rows: %v, want %v", q, got, before[q])
		}
	}
}
