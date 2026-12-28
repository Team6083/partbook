package parts_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }

// seed creates a category requiring a number parameter and one part per value,
// named p00, p01, ...; an empty value leaves the parameter missing.
func seed(t *testing.T, values []string) (svc *parts.Service, category, template bson.ObjectID) {
	t.Helper()
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	category, template = bson.NewObjectID(), bson.NewObjectID()
	insert := func(coll string, doc any) {
		if _, err := st.DB.Collection(coll).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	insert(store.Categories, bson.D{{Key: "_id", Value: category}, {Key: "name", Value: "c"}, {Key: "ancestorIds", Value: bson.A{}}})
	insert(store.ParameterTemplates, bson.D{{Key: "_id", Value: template}, {Key: "name", Value: "n"}, {Key: "type", Value: "number"}})
	insert(store.CategoryParameters, bson.D{{Key: "categoryId", Value: category}, {Key: "templateId", Value: template}, {Key: "required", Value: true}})
	for i, v := range values {
		p := &parts.Part{Name: fmt.Sprintf("p%02d", i), CategoryID: category, Status: parts.StatusActive}
		p.SearchText = p.Name
		p.ID, p.UpdatedAt = bson.NewObjectID(), time.UnixMilli(int64(1000-i))
		if v != "" {
			p.Parameters = []parts.Parameter{{TemplateID: template, Value: v}}
		}
		insert(store.Parts, p)
	}
	return parts.New(st), category, template
}

// walk follows nextCursor and returns the names of every page.
func walk(t *testing.T, svc *parts.Service, query url.Values, limit int) [][]string {
	t.Helper()
	var pages [][]string
	v := url.Values{"limit": {strconv.Itoa(limit)}}
	for k, x := range query {
		v[k] = x
	}
	for {
		page, err := svc.List(context.Background(), v)
		if err != nil {
			t.Fatalf("%v: %v", v, err)
		}
		names := []string{}
		for _, it := range page.Items {
			names = append(names, it.Name)
		}
		pages = append(pages, names)
		if page.NextCursor == nil {
			return pages
		}
		if len(pages) > 100 {
			t.Fatal("pagination does not end")
		}
		v.Set("cursor", *page.NextCursor)
	}
}

// chunk is want cut into pages of size n; no matches is one empty page.
func chunk(want []string, n int) [][]string {
	out := [][]string{}
	for len(want) > n {
		out, want = append(out, want[:n]), want[n:]
	}
	return append(out, append([]string{}, want...))
}

func TestListFiltersAcrossBatches(t *testing.T) {
	// Matches sit on and around the edges of small batches, and the last part
	// does not match, so that the end is found only after reading past it.
	values := []string{"1", "", "1", "1", "", "", "", "1", "2", "1", "1", ""}
	svc, _, template := seed(t, values)
	ones := []string{"p00", "p02", "p03", "p07", "p09", "p10"}
	missing := []string{"p01", "p04", "p05", "p06", "p11"}
	for _, batch := range []int{1, 2, 3, 500} {
		parts.SetListLimits(svc, batch, 20000)
		for _, sortBy := range []string{"name", "-updatedAt"} { // same order here
			for query, want := range map[string][]string{
				"param." + template.Hex() + "=1": ones,
				"param." + template.Hex() + "=9": {},
				"missingParameters=true":         missing,
			} {
				vals, _ := url.ParseQuery(query + "&sort=" + sortBy)
				// limit len(want) is the case of exactly limit matches.
				for _, limit := range []int{1, 2, max(len(want), 1), len(want) + 1} {
					if got := walk(t, svc, vals, limit); !reflect.DeepEqual(got, chunk(want, limit)) {
						t.Errorf("batch %d, %s, sort %s, limit %d: %v", batch, query, sortBy, limit, got)
					}
				}
			}
		}
	}
}

// A part renamed between two batches moves ahead in the name index, so the
// cursor returns it again.
func TestListRenamedPartIsListedOnce(t *testing.T) {
	// renameFirst renames p00 when the first part was read, to a name behind
	// the parts that MongoDB has already sent.
	renameFirst := func(svc *parts.Service, name string) *bool {
		renamed := new(bool)
		parts.SetPartRead(svc, func() {
			if *renamed {
				return
			}
			*renamed = true
			res, err := parts.StoreOf(svc).DB.Collection(store.Parts).UpdateOne(context.Background(),
				bson.D{{Key: "name", Value: "p00"}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: name}}}})
			if err != nil || res.ModifiedCount != 1 {
				t.Errorf("rename: %+v, %v", res, err)
			}
		})
		return renamed
	}

	t.Run("filtered", func(t *testing.T) {
		svc, _, template := seed(t, []string{"1", "1", "1", "1", "1", "1"})
		parts.SetListLimits(svc, 2, 20000)
		renamed := renameFirst(svc, "p99")
		got := walk(t, svc, url.Values{"param." + template.Hex(): {"1"}}, 20)
		if want := [][]string{{"p00", "p01", "p02", "p03", "p04", "p05"}}; !*renamed || !reflect.DeepEqual(got, want) {
			t.Errorf("renamed %v: %v, want %v", *renamed, got, want)
		}
	})

	// MongoDB sends 101 parts first, so the rest of a page of 120 is read
	// after the rename. The repeated part must not end the paging.
	t.Run("page of several batches", func(t *testing.T) {
		svc, _, _ := seed(t, make([]string, 150))
		renamed := renameFirst(svc, "p55x")
		got := walk(t, svc, url.Values{}, 120)
		if !*renamed || len(got) != 2 {
			t.Fatalf("renamed %v, %d pages, want 2", *renamed, len(got))
		}
		seen := map[string]int{}
		for _, page := range got {
			for _, name := range page {
				seen[name]++
			}
		}
		// 121 rows are read and one of them is repeated.
		if len(got[0]) != 120 {
			t.Errorf("first page has %d parts, want 120", len(got[0]))
		}
		if len(seen) != 150 || seen["p00"] != 1 || seen["p55x"] != 0 {
			t.Errorf("%d parts, p00 %d times, p55x %d times", len(seen), seen["p00"], seen["p55x"])
		}
	})
}

// A search that fails reports the failure, not an error decoding its result.
func TestSearchFailureKeepsItsCause(t *testing.T) {
	svc, _, _ := seed(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Only the barcode lookup of a GTIN queries the database by itself.
	if err := parts.Search(ctx, svc, "012345678905"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the context error", err)
	}
}

func TestListParamSortCap(t *testing.T) {
	svc, category, template := seed(t, []string{"3", "1", "2", "", "4"})
	sortBy := url.Values{"sort": {"param." + template.Hex()}}
	parts.SetListLimits(svc, 500, 5)
	if got := walk(t, svc, sortBy, 2); !reflect.DeepEqual(got, [][]string{{"p01", "p02"}, {"p00", "p04"}, {"p03"}}) {
		t.Errorf("at the cap: %v", got)
	}

	parts.SetListLimits(svc, 500, 4)
	_, err := svc.List(context.Background(), sortBy)
	var ae *apierr.Error
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != apierr.CodeInvalidRequest {
		t.Fatalf("over the cap: %v", err)
	}
	fields, _ := ae.Details["fields"].([]apierr.FieldError)
	if len(fields) != 1 || fields[0].Field != "sort" || fields[0].Code != domain.FieldOutOfRange {
		t.Errorf("fields: %+v", ae.Details)
	}
	// The cap counts candidates of the database filter; narrowing lifts it,
	// and the other sorts have none.
	narrowed := url.Values{"sort": sortBy["sort"], "q": {"p0"}, "categoryId": {category.Hex()}}
	if _, err := svc.List(context.Background(), narrowed); err == nil {
		t.Error("a filter that keeps every part must not lift the cap")
	}
	narrowed.Set("q", "p01")
	if got := walk(t, svc, narrowed, 10); !reflect.DeepEqual(got, [][]string{{"p01"}}) {
		t.Errorf("narrowed: %v", got)
	}
	if got := walk(t, svc, url.Values{}, 10); len(got[0]) != 5 {
		t.Errorf("name sort: %v", got)
	}
}

// In a grouped list the variants are read in batches, and the param sort cap
// counts the rows only.
func TestListGroupVariantsLimits(t *testing.T) {
	svc, category, template := seed(t, []string{"1", ""})
	ctx := context.Background()
	page, err := svc.List(ctx, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	of, err := bson.ObjectIDFromHex(page.Items[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	st := parts.StoreOf(svc)
	if _, err := st.DB.Collection(store.Parts).UpdateByID(ctx, of,
		bson.D{{Key: "$set", Value: bson.D{{Key: "isTemplate", Value: true}}}}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		p := &parts.Part{Name: fmt.Sprintf("v%d", i), CategoryID: category, Status: parts.StatusActive, VariantOfID: &of,
			Parameters: []parts.Parameter{{TemplateID: template, Value: "2"}}}
		p.ID = bson.NewObjectID()
		if _, err := st.DB.Collection(store.Parts).InsertOne(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, sortBy := range []string{"name", "param." + template.Hex()} {
		parts.SetListLimits(svc, 2, 2)
		page, err := svc.List(ctx, url.Values{"groupVariants": {"true"}, "sort": {sortBy}, "param." + template.Hex(): {"2"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].Name != "p01" ||
			*page.Items[0].VariantCounts != (parts.VariantCounts{Total: 5, Matching: 5}) {
			t.Errorf("%s: %+v", sortBy, page.Items)
		}
	}
}
