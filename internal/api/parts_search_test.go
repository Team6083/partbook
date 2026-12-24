package api_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/store"
)

func TestPartSearchByPartNumber(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	other := e.category("other", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	maker := e.company("maker", true, false)
	shop := e.company("shop", false, true)
	val := func(v string) obj {
		return obj{"parameters": []obj{{"templateId": length["id"], "value": v, "unit": "mm"}}}
	}

	byMPN := e.newPart("alpha", cat, val("1"))
	e.mpart(byMPN, maker, "LM358-DR", nil)
	bySKU := e.newPart("bravo", cat, val("2"))
	e.spart(bySKU, shop, obj{"sku": "296-1395-ND"})
	all := e.newPart("lm358 board", other, val("1"))
	e.mpart(all, maker, "LM358-A", nil)
	e.mpart(all, maker, "LM358-B", nil)
	e.spart(all, shop, obj{"sku": "LM358-SKU"})
	old := e.newPart("charlie", cat, nil)
	mp := e.mpart(old, maker, "OLD.(9)*", nil)
	e.ok(200, "POST", "/manufacturer-parts/"+idOf(mp)+"/deactivate", obj{"version": 1})
	sp := e.spart(old, shop, obj{"sku": "GONE-77"})
	e.ok(200, "POST", "/supplier-parts/"+idOf(sp)+"/deactivate", obj{"version": 1})
	retired := e.newPart("delta", cat, nil)
	e.mpart(retired, maker, "LM358-OLD", nil)
	e.setStatus(retired, "inactive")
	e.newPart("echo", cat, nil)

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"q=358-d", []string{"alpha"}}, // partial mpn, other case
		{"q=1395-n", []string{"bravo"}},
		{"q=lM358", []string{"alpha", "lm358 board"}}, // once per part
		{"q=lm358&status=all", []string{"alpha", "delta", "lm358 board"}},
		{"q=lm358&status=inactive", []string{"delta"}},
		{"q=" + url.QueryEscape("d.(9)*"), []string{"charlie"}}, // inactive manufacturer part, literal
		{"q=gone-7", []string{"charlie"}},                       // inactive supplier part
		{"q=" + url.QueryEscape("lm.58"), []string{}},
		{"q=" + url.QueryEscape(".*"), []string{}},
		{"q=nothing", []string{}},
		{"q=", []string{"alpha", "bravo", "charlie", "echo", "lm358 board"}},
		{"q=lm358&categoryId=" + idOf(cat), []string{"alpha"}},
		{"q=lm358&param." + idOf(length) + "=1mm&categoryId=" + idOf(other), []string{"lm358 board"}},
		{"q=9&param." + idOf(length) + ".min=2mm", []string{"bravo"}},
		{"q=lm358&sort=param." + idOf(length), []string{"alpha", "lm358 board"}},
		{"q=lm358&sort=-updatedAt&categoryId=" + idOf(cat), []string{"alpha"}},
	} {
		page := e.list("?" + tc.query)
		if got := itemNames(page); !reflect.DeepEqual(got, tc.want) || page["nextCursor"] != nil {
			t.Errorf("%s: %v, want %v", tc.query, got, tc.want)
		}
		got, _ := e.walk("/parts?"+tc.query, 1, "name")
		if len(tc.want) > 0 && !reflect.DeepEqual(toStrings(got), tc.want) {
			t.Errorf("%s: walked %v, want %v", tc.query, got, tc.want)
		}
	}
}

func toStrings(in []any) []string {
	out := []string{}
	for _, v := range in {
		out = append(out, v.(string))
	}
	return out
}

// setUpdatedAt writes updatedAt directly, as ties cannot be made over HTTP.
func (e *env) setUpdatedAt(p obj, at time.Time) {
	e.t.Helper()
	oid, _ := bson.ObjectIDFromHex(idOf(p))
	_, err := e.st.DB.Collection(store.Parts).UpdateOne(context.Background(), bson.D{{Key: "_id", Value: oid}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: at}}}})
	if err != nil {
		e.t.Fatal(err)
	}
}

// The missingParameters filter agrees with the returned parts for every sort,
// also for a template part, which never misses any.
func TestMissingParametersOfTemplatePartInEverySort(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+idOf(cat)+"/parameters", obj{"version": 1, "parameters": []obj{{"templateId": length["id"], "required": true}}})
	tmpl := e.newPart("a template", cat, obj{"isTemplate": true})
	e.newPart("b variant", cat, obj{"variantOfId": tmpl["id"]})
	for _, sortBy := range []string{"name", "-updatedAt", "param." + idOf(length)} {
		for filter, want := range map[string][]string{"true": {"b variant"}, "false": {"a template"}} {
			if got := itemNames(e.list("?sort=" + sortBy + "&missingParameters=" + filter)); !reflect.DeepEqual(got, want) {
				t.Errorf("sort=%s missingParameters=%s: %v, want %v", sortBy, filter, got, want)
			}
		}
	}
}

func TestPartSortOrderAndWalk(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	e.ok(200, "PUT", "/categories/"+idOf(cat)+"/parameters", obj{"version": 1, "parameters": []obj{{"templateId": length["id"], "required": true}}})

	// In creation (so id) order: name, parameter value, updatedAt second.
	rows := []struct {
		name, value string
		second      int
	}{
		{"zebra", "5", 3}, {"Apple", "", 1}, {"eclair", "5", 3}, {"螺絲 M3", "1", 2}, {"apple", "2", 3},
		{"9mm", "", 1}, {"éclair", "5", 2}, {"APPLE", "5", 2}, {"10mm", "3", 1}, {"fig", "", 3},
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, r := range rows {
		var extra obj
		if r.value != "" {
			extra = obj{"parameters": []obj{{"templateId": length["id"], "value": r.value, "unit": "mm"}}}
		}
		e.setUpdatedAt(e.newPart(r.name, cat, extra), base.Add(time.Duration(r.second)*time.Second))
	}
	param := "param." + idOf(length)
	wants := map[string][]string{
		// Case is ignored (ties by id), accents are not; digits come before
		// Latin letters, which come before Chinese.
		"name":       {"10mm", "9mm", "Apple", "apple", "APPLE", "eclair", "éclair", "fig", "zebra", "螺絲 M3"},
		"-updatedAt": {"zebra", "eclair", "apple", "fig", "螺絲 M3", "éclair", "APPLE", "Apple", "9mm", "10mm"},
		param:        {"螺絲 M3", "apple", "10mm", "zebra", "eclair", "éclair", "APPLE", "Apple", "9mm", "fig"},
	}
	filters := map[string]func(value string) bool{
		"":                                     func(string) bool { return true },
		"&param." + idOf(length) + ".min=3 mm": func(v string) bool { return v == "3" || v == "5" },
		"&missingParameters=true":              func(v string) bool { return v == "" },
		"&missingParameters=false":             func(v string) bool { return v != "" },
	}
	values := map[string]string{}
	for _, r := range rows {
		values[r.name] = r.value
	}
	for sortBy, order := range wants {
		for filter, keep := range filters {
			query := "sort=" + url.QueryEscape(sortBy) + strings.ReplaceAll(filter, " ", "%20")
			want := []string{}
			for _, n := range order {
				if keep(values[n]) {
					want = append(want, n)
				}
			}
			page := e.list("?limit=200&" + query)
			if got := itemNames(page); !reflect.DeepEqual(got, want) || page["nextCursor"] != nil {
				t.Errorf("%s: %v, want %v", query, got, want)
			}
			got, pages := e.walk("/parts?"+query, 1, "name")
			if !reflect.DeepEqual(toStrings(got), want) || pages != len(want) {
				t.Errorf("%s: walked %v in %d pages, want %v", query, got, pages, want)
			}
			if exact := e.list(fmt.Sprintf("?limit=%d&%s", len(want), query)); exact["nextCursor"] != nil {
				t.Errorf("%s: cursor after exactly limit matches", query)
			}
		}
	}
}

func TestPartWalkSurvivesChangesAndCursorFormats(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	length := e.template(obj{"name": "Length", "type": "number", "unit": "mm"})
	made := map[string]obj{}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, n := range []string{"b", "D", "f", "h", "j"} {
		made[n] = e.newPart(n, cat, obj{"parameters": []obj{{"templateId": length["id"], "value": fmt.Sprint(10 * (i + 1)), "unit": "mm"}}})
		e.setUpdatedAt(made[n], base.Add(-time.Duration(i)*time.Second))
	}
	sorts := []string{"name", "-updatedAt", "param." + idOf(length)}
	cursors := map[string]string{}
	for _, s := range sorts {
		page := e.list("?limit=2&sort=" + s)
		if got := itemNames(page); !reflect.DeepEqual(got, []string{"b", "D"}) {
			t.Fatalf("%s: %v", s, got)
		}
		cursors[s] = page["nextCursor"].(string)
	}
	// The last item of the page and one after it go; parts appear before and
	// after the cursor.
	e.setStatus(made["D"], "inactive")
	e.setStatus(made["h"], "inactive")
	add := func(name, value string, at time.Time) {
		p := e.newPart(name, cat, obj{"parameters": []obj{{"templateId": length["id"], "value": value, "unit": "mm"}}})
		e.setUpdatedAt(p, at)
	}
	add("a", "5", base.Add(time.Second))
	add("g", "35", base.Add(-2500*time.Millisecond))
	for _, s := range sorts {
		got := itemNames(e.list("?sort=" + s + "&cursor=" + cursors[s]))
		if !reflect.DeepEqual(got, []string{"f", "g", "j"}) {
			t.Errorf("%s: after changes: %v", s, got)
		}
	}

	enc := func(json string) string { return base64.RawURLEncoding.EncodeToString([]byte(json)) }
	id := idOf(made["D"])
	// Cursors of the previous version: a lowercased name and the milliseconds
	// as a string.
	ms := base.Add(-time.Second).UnixMilli()
	for query, cursor := range map[string]string{
		"sort=name":       fmt.Sprintf(`{"s":"name","k":"d","id":%q}`, id),
		"sort=-updatedAt": fmt.Sprintf(`{"s":"-updatedAt","k":"%d","id":%q}`, ms, id),
	} {
		if got := itemNames(e.list("?" + query + "&cursor=" + enc(cursor))); !reflect.DeepEqual(got, []string{"f", "g", "j"}) {
			t.Errorf("old %s cursor: %v", query, got)
		}
	}
	for query, cursor := range map[string]string{
		"sort=name":                         `{"s":"name","k":"d","id":"nope"}`,
		"sort=name&q=a":                     `{"s":"name","k":"d"}`,
		"sort=name&limit=1":                 fmt.Sprintf(`{"s":"name","m":true,"k":"d","id":%q}`, id),
		"sort=-updatedAt":                   fmt.Sprintf(`{"s":"-updatedAt","k":"1.5","id":%q}`, id),
		"sort=-updatedAt&a":                 fmt.Sprintf(`{"s":"-updatedAt","k":"3/1","id":%q}`, id),
		"sort=-updatedAt&b":                 fmt.Sprintf(`{"s":"-updatedAt","k":"soon","id":%q}`, id),
		"sort=-updatedAt&c":                 fmt.Sprintf(`{"s":"name","k":"1","id":%q}`, id),
		"sort=" + sorts[2]:                  fmt.Sprintf(`{"s":%q,"k":"1","id":"nope"}`, sorts[2]),
		"missingParameters=false&sort=name": fmt.Sprintf(`{"s":"-updatedAt","k":"1","id":%q}`, id),
	} {
		details := e.expectErr("GET", "/parts?"+query+"&cursor="+enc(cursor), nil, 400, "invalid_request")
		if got := fieldCodes(details); got["cursor"] != "invalid" {
			t.Errorf("%s %s: %v", query, cursor, got)
		}
	}
}

// The default listing must be answered in index order, from the cursor on.
func TestPartListUsesNameIndex(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cat := e.category("c", nil)
	for i := range 40 {
		e.newPart(fmt.Sprintf("part %02d", i), cat, nil)
	}
	cursor := e.list("?limit=30")["nextCursor"].(string)
	for query, index := range map[string]string{
		"?limit=5":                         "status_name_id_ci",
		"?limit=5&cursor=" + cursor:        "status_name_id_ci",
		"?limit=5&status=all":              "name_id_ci",
		"?limit=5&missingParameters=false": "status_name_id_ci",
	} {
		// The profiler is off here, which dropping its collection requires.
		if err := e.st.DB.Collection("system.profile").Drop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.st.DB.RunCommand(ctx, bson.D{{Key: "profile", Value: 2}}).Err(); err != nil {
			t.Fatal(err)
		}
		e.list(query)
		var op struct {
			PlanSummary  string `bson:"planSummary"`
			HasSortStage bool   `bson:"hasSortStage"`
			KeysExamined int    `bson:"keysExamined"`
		}
		err := e.st.DB.Collection("system.profile").FindOne(ctx,
			bson.D{{Key: "op", Value: "query"}, {Key: "ns", Value: e.st.DB.Name() + "." + store.Parts}},
			options.FindOne().SetSort(bson.D{{Key: "$natural", Value: 1}})).Decode(&op)
		if err != nil {
			t.Fatal(err)
		}
		keys := "name: 1, _id: 1"
		if index == "status_name_id_ci" {
			keys = "status: 1, " + keys
		}
		if op.HasSortStage || !strings.Contains(op.PlanSummary, "IXSCAN { "+keys+" }") {
			t.Errorf("%s: plan %q, sort stage %v", query, op.PlanSummary, op.HasSortStage)
		}
		// Not from the start of the index: a page reads about its own size.
		if !strings.Contains(query, "missing") && op.KeysExamined > 10 {
			t.Errorf("%s: %d keys examined", query, op.KeysExamined)
		}
		if err := e.st.DB.RunCommand(ctx, bson.D{{Key: "profile", Value: 0}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
}
