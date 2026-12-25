package parts

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/units"
)

var (
	tLen    = bson.NewObjectID() // number, mm
	tPlain  = bson.NewObjectID() // number, no unit
	tMat    = bson.NewObjectID() // text
	tColor  = bson.NewObjectID() // choice
	tActive = bson.NewObjectID() // boolean
)

var infos = map[bson.ObjectID]TemplateInfo{
	tLen:    {Type: domain.TypeNumber, Unit: "mm"},
	tPlain:  {Type: domain.TypeNumber},
	tMat:    {Type: domain.TypeText},
	tColor:  {Type: domain.TypeChoice},
	tActive: {Type: domain.TypeBoolean},
}

func resolve(t *testing.T, qs string) *Query {
	t.Helper()
	q, err := resolveErr(qs)
	if err != nil {
		t.Fatalf("%s: %v", qs, err)
	}
	return q
}

func resolveErr(qs string) (*Query, error) {
	vals, err := url.ParseQuery(strings.ReplaceAll(qs, "{len}", tLen.Hex()))
	if err != nil {
		panic(err)
	}
	raw, err := ParseListQuery(vals)
	if err != nil {
		return nil, err
	}
	return Resolve(raw, infos)
}

func errCode(err error) string {
	if err == nil {
		return ""
	}
	return apierr.From(err).Code
}

func cand(name, value, unit string) Candidate {
	p := &Part{Name: name}
	p.UpdatedAt = time.Now()
	p.ID = bson.NewObjectID()
	c := Candidate{Part: p, Eff: []EffectiveParameter{}}
	if value != "" {
		var u *string
		if unit != "" {
			u = &unit
		}
		c.Eff = append(c.Eff, EffectiveParameter{TemplateID: tLen.Hex(), Value: value, Unit: u, Source: SourceOwn})
	}
	return c
}

func names(cs []Candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Part.Name)
	}
	return out
}

// sel returns what q keeps of cs: sorted for a param sort, else (MongoDB does
// that sort) in the given order.
func sel(t *testing.T, q *Query, cs []Candidate) []string {
	t.Helper()
	if q.Sorter.kind != sortParam {
		out := []string{}
		for _, c := range cs {
			if q.match(c) {
				out = append(out, c.Part.Name)
			}
		}
		return out
	}
	page, next, err := q.Select(cs, 100, "")
	if err != nil || next != nil {
		t.Fatalf("select: %v next=%v", err, next)
	}
	return names(page)
}

func TestParseListQueryValidation(t *testing.T) {
	bad := []string{
		"categoryId=zzz", "variantOf=12", "isTemplate=yes", "isVirtual=1", "isPurchaseable=True",
		"missingParameters=maybe", "includeSubcategories=no", "status=deleted", "trackingMode=bulk",
		"sort=updatedAt", "sort=param.zzz", "param.zzz=1", "param.{len}.avg=1", "limit=0", "limit=x", "param.=1",
		"param." + tMat.Hex() + "=", "param." + tActive.Hex() + "=", "param.{len}.min=",
	}
	for _, qs := range bad {
		_, err := resolveErr(qs)
		if errCode(err) != "invalid_request" {
			t.Errorf("%s: %v", qs, err)
		}
	}
	// Unknown parameters are ignored; defaults.
	raw, err := ParseListQuery(url.Values{"foo": {"bar"}})
	if err != nil || raw.Status != StatusActive || !raw.IncludeSubcategories || raw.Sort != SortName || raw.Limit != 50 {
		t.Errorf("defaults: %+v %v", raw, err)
	}
	raw, err = ParseListQuery(url.Values{"limit": {"1000"}, "includeSubcategories": {"false"}, "status": {"all"}})
	if err != nil || raw.Limit != 200 || raw.IncludeSubcategories || raw.Status != StatusAll {
		t.Errorf("clamp: %+v %v", raw, err)
	}
}

func TestResolveParamFilters(t *testing.T) {
	for qs, want := range map[string]string{
		"param.{len}=12":                           "invalid_request", // template has a unit
		"param.{len}.min=5":                        "invalid_request",
		"param.{len}=12 parsecs":                   "unknown_unit",
		"param.{len}=12 kg":                        "incompatible_unit",
		"param.{len}=abc":                          "invalid_request",
		"param.{len}=12 mm":                        "",
		"param.{len}=1/2 in":                       "",
		"param.{len}.min=1 1/4 in":                 "",
		"param.{len}.max=90 deg":                   "incompatible_unit",
		"param." + tPlain.Hex() + "=3 mm":          "invalid_request", // template has none
		"param." + tPlain.Hex() + "=3":             "",
		"param." + tMat.Hex() + ".min=3":           "invalid_request",
		"param." + tMat.Hex() + "=steel":           "",
		"param." + bson.NewObjectID().Hex() + "=1": "invalid_request",
		"sort=param." + bson.NewObjectID().Hex():   "invalid_request",
	} {
		if got := errCode(func() error { _, err := resolveErr(qs); return err }()); got != want {
			t.Errorf("%s: code %q, want %q", qs, got, want)
		}
	}
}

func TestFilterExactUnitConversion(t *testing.T) {
	cs := []Candidate{cand("a", "12.7", "mm"), cand("b", "1/2", "in"), cand("c", "13", "mm"), cand("d", "", ""), cand("e", "1.27", "cm")}
	// 1/2 in finds 12.7 mm (and 1/2 in and 1.27 cm), not 13 mm.
	if got := sel(t, resolve(t, "param.{len}=1/2 in"), cs); !reflect.DeepEqual(got, []string{"a", "b", "e"}) {
		t.Errorf("eq: %v", got)
	}
	// min and max are inclusive; mixed units; 13 mm > 1/2 in.
	if got := sel(t, resolve(t, "param.{len}.min=1/2 in"), cs); !reflect.DeepEqual(got, []string{"a", "b", "c", "e"}) {
		t.Errorf("min: %v", got)
	}
	if got := sel(t, resolve(t, "param.{len}.max=12.7 mm"), cs); !reflect.DeepEqual(got, []string{"a", "b", "e"}) {
		t.Errorf("max: %v", got)
	}
	if got := sel(t, resolve(t, "param.{len}.min=1/2 in&param.{len}.max=0.5 in"), cs); !reflect.DeepEqual(got, []string{"a", "b", "e"}) {
		t.Errorf("range: %v", got)
	}
	if got := sel(t, resolve(t, "param.{len}.min=12.8 mm&param.{len}.max=13 mm"), cs); !reflect.DeepEqual(got, []string{"c"}) {
		t.Errorf("range 2: %v", got)
	}
	// A part without an effective value never matches (d above).
}

func TestFilterStringTypes(t *testing.T) {
	p1 := Candidate{Part: &Part{Name: "x"}, Eff: []EffectiveParameter{{TemplateID: tMat.Hex(), Value: "Steel"}, {TemplateID: tActive.Hex(), Value: "true"}}}
	p2 := Candidate{Part: &Part{Name: "y"}, Eff: []EffectiveParameter{{TemplateID: tMat.Hex(), Value: "steel"}}}
	p1.Part.ID, p2.Part.ID = bson.NewObjectID(), bson.NewObjectID()
	cs := []Candidate{p1, p2}
	if got := sel(t, resolve(t, "param."+tMat.Hex()+"=Steel"), cs); !reflect.DeepEqual(got, []string{"x"}) {
		t.Errorf("exact match: %v", got)
	}
	if got := sel(t, resolve(t, "param."+tActive.Hex()+"=true"), cs); !reflect.DeepEqual(got, []string{"x"}) {
		t.Errorf("boolean: %v", got)
	}
}

func TestMissingParametersFilter(t *testing.T) {
	a, b := cand("a", "1", "mm"), cand("b", "", "")
	b.Missing = []MissingParameter{{TemplateID: tLen.Hex()}}
	cs := []Candidate{a, b}
	if got := sel(t, resolve(t, "missingParameters=true"), cs); !reflect.DeepEqual(got, []string{"b"}) {
		t.Errorf("true: %v", got)
	}
	if got := sel(t, resolve(t, "missingParameters=false"), cs); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("false: %v", got)
	}
}

func TestSortParamMixedUnitsMissingLastAndTies(t *testing.T) {
	// 1/2 in = 12.7 mm < 13 mm; 12 mm is smallest. Ties (same value) by id.
	c13 := cand("13mm", "13", "mm")
	c12 := cand("12mm", "12", "mm")
	half := cand("half-in", "1/2", "in")
	tieA := cand("tie-a", "12.7", "mm") // equal to half-in: created later => larger id
	none := cand("none", "", "")
	big := cand("2cm", "2", "cm")
	cs := []Candidate{none, c13, tieA, big, half, c12}
	if got := sel(t, resolve(t, "sort=param.{len}"), cs); !reflect.DeepEqual(got, []string{"12mm", "half-in", "tie-a", "13mm", "2cm", "none"}) {
		t.Errorf("sort: %v", got)
	}
	// Text sort is by string, missing last.
	x, y, z := cand("x", "", ""), cand("y", "", ""), cand("z", "", "")
	x.Eff = []EffectiveParameter{{TemplateID: tMat.Hex(), Value: "b"}}
	y.Eff = []EffectiveParameter{{TemplateID: tMat.Hex(), Value: "a"}}
	if got := sel(t, resolve(t, "sort=param."+tMat.Hex()), []Candidate{x, z, y}); !reflect.DeepEqual(got, []string{"y", "x", "z"}) {
		t.Errorf("text sort: %v", got)
	}
}

func TestSelectKeysetPagination(t *testing.T) {
	var cs []Candidate
	for i := 0; i < 7; i++ {
		v := []string{"5", "3", "", "3", "9", "", "1"}[i]
		cs = append(cs, cand(string(rune('a'+i)), v, "mm"))
		if v == "" {
			cs[i].Eff = nil
		}
	}
	q := resolve(t, "sort=param.{len}")
	full, _, err := q.Select(cs, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	var walked []string
	cur := ""
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("too many pages")
		}
		page, next, err := q.Select(cs, 2, cur)
		if err != nil {
			t.Fatal(err)
		}
		walked = append(walked, names(page)...)
		if next == nil {
			break
		}
		cur = *next
	}
	if !reflect.DeepEqual(walked, names(full)) || len(walked) != 7 {
		t.Errorf("walked %v, full %v", walked, names(full))
	}
	// A cursor survives an insertion before it (keyset, not offset).
	_, next, _ := q.Select(cs, 3, "")
	want := names(full)[3:6]
	extra := cand("0-first", "0.5", "mm")
	page, _, err := q.Select(append([]Candidate{extra}, cs...), 3, *next)
	if err != nil || !reflect.DeepEqual(names(page), want) {
		t.Errorf("after insert: %v %v, want %v", names(page), err, want)
	}
	// A cursor of another sort, or garbage, is a 400.
	other, err := resolve(t, "sort=-updatedAt").Sorter.cursorAt(cs[0].Part)
	if err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{other, "!!!", "e30"} {
		if _, _, err := q.Select(cs, 2, cur); errCode(err) != "invalid_request" {
			t.Errorf("cursor %q: %v", cur, err)
		}
	}
}

func TestParseListQueryGroupVariants(t *testing.T) {
	id := bson.NewObjectID().Hex()
	for query, want := range map[string]bool{"": false, "groupVariants=false": false, "groupVariants=true": true,
		"groupVariants=false&variantOf=" + id: false} {
		vals, _ := url.ParseQuery(query)
		raw, err := ParseListQuery(vals)
		if err != nil || raw.GroupVariants != want {
			t.Errorf("%s: %v %v", query, raw, err)
		}
	}
	for _, query := range []string{"groupVariants=TRUE", "groupVariants=", "groupVariants=true&variantOf=" + id} {
		vals, _ := url.ParseQuery(query)
		_, err := ParseListQuery(vals)
		if errCode(err) != apierr.CodeInvalidRequest {
			t.Errorf("%s: %v", query, err)
			continue
		}
		fields, _ := apierr.From(err).Details["fields"].([]apierr.FieldError)
		if len(fields) != 1 || fields[0].Field != "groupVariants" {
			t.Errorf("%s: %+v", query, fields)
		}
	}
	raw, err := ParseVariantsQuery(url.Values{"groupVariants": {"true"}}, bson.NewObjectID())
	if err != nil || raw.GroupVariants {
		t.Errorf("variants: %v %v", raw, err)
	}
}

// The cursor of the longest values a part can hold is accepted back.
func TestParamSortCursorOfLongestValues(t *testing.T) {
	s := Sorter{raw: "param.x", kind: sortParam, typ: domain.TypeNumber}
	digits := strings.Repeat("9", units.MaxNumberLen-2)
	longest := 0
	for _, value := range []string{
		"99" + digits, "-9" + digits, "0." + digits[1:] + "7", "1/" + digits, "-1/" + digits[2:] + "7",
	} {
		v, err := units.ParseNumber(value)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		for _, u := range units.All() {
			num, err := units.ToBase(v, u.Symbol)
			if err != nil {
				t.Fatal(err)
			}
			k := sortKey{num: num, id: bson.NewObjectID().Hex()}
			longest = max(longest, len(num.RatString()))
			raw, err := s.encode(k)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.decode(raw)
			if err != nil || s.compare(got, k) != 0 {
				t.Errorf("%s %s: %+v, %v", value, u.Symbol, got, err)
			}
		}
	}
	if longest <= units.MaxNumberLen || longest > maxNumericKeyLen {
		t.Errorf("longest key %d", longest)
	}
	t.Logf("longest key %d", longest)
}
