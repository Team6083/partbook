package external

// Tests of unexported parts. TestMain is in external_test.go.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

// The comparison keys against a unique index of the database.
func TestFoldAgreesWithMongoDB(t *testing.T) {
	st := testutil.NewStore(t)
	ctx := context.Background()
	coll := st.DB.Collection("pairs")
	_, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "v", Value: 1}},
		Options: options.Index().SetUnique(true).SetCollation(store.CICollation()),
	})
	if err != nil {
		t.Fatal(err)
	}
	const equal, unequal = true, false
	// onlyDB and onlyFold are the known disagreements, see folder.
	const onlyDB, onlyFold = 1, 2
	f := newFolder()
	for _, c := range []struct {
		a, b     string
		db       bool
		disagree int
	}{
		{"abc", "ABC", equal, 0}, {"É", "é", equal, 0}, {"é", "e", unequal, 0}, {"é", "e\u0301", equal, 0},
		{"電阻（mm）", "電阻(mm)", equal, 0}, {"LM358－N", "LM358-N", equal, 0}, {"LM358-N", "LM358N", unequal, 0},
		{"LM358–N", "LM358-N", unequal, 0}, {"１０ｋ", "10K", equal, 0}, {"ｱ", "ア", equal, 0}, {"か", "が", unequal, 0},
		{"ı", "i", unequal, 0}, {"İ", "i", unequal, 0}, {"I", "i", equal, 0},
		{"ß", "ss", unequal, 0}, {"ß", "ẞ", equal, 0}, {"æ", "ae", unequal, 0}, {"Æ", "æ", equal, 0}, {"ø", "o", unequal, 0},
		{"電阻", "電阻", equal, 0}, {"電阻", "電容", unequal, 0}, {"台", "臺", unequal, 0}, {"一", "⼀", equal, 0},
		{"1", "１", equal, 0}, {"2", "²", equal, 0}, {"2", "②", equal, 0}, {"½", "1/2", unequal, 0},
		{"01", "1", unequal, 0}, {"007", "7", unequal, 0},
		{"a b", "a\u00a0b", equal, 0}, {"a b", "a\u3000b", equal, 0}, {"a b", "ab", unequal, 0}, {"a b", "a\tb", unequal, 0},
		{"ab", "a\u200bb", equal, 0}, {"ab", "a\u200db", equal, 0}, {"ab", "a\ufeffb", equal, 0}, {"ab", "a\u00adb", equal, 0},
		{"ệ", "e\u0323\u0302", equal, 0}, {"µ", "μ", equal, 0}, {"Ω", "\u2126", equal, 0}, {"σ", "ς", equal, 0},
		{"\u13a0", "\uab70", equal, onlyDB}, // a case pair newer than Unicode 6.2
		// Newer than MongoDB's Unicode too: lowercasing first would equate them.
		{"\u10d0", "\u1c90", unequal, 0},
		{"5", "\u0665", equal, onlyDB}, // Arabic-Indic five
		{"0", "〇", equal, onlyDB},
		{"q\u0307\u0323", "q\u0323\u0307", unequal, onlyFold}, // combining marks out of order
		{"ệ", "e\u0302\u0323", unequal, onlyFold},
	} {
		if _, err := coll.DeleteMany(ctx, bson.D{}); err != nil {
			t.Fatal(err)
		}
		if _, err := coll.InsertOne(ctx, bson.D{{Key: "v", Value: c.a}}); err != nil {
			t.Fatal(err)
		}
		_, err := coll.InsertOne(ctx, bson.D{{Key: "v", Value: c.b}})
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			t.Fatal(err)
		}
		if got := err != nil; got != c.db {
			t.Errorf("%+q %+q: database equal %v, want %v", c.a, c.b, got, c.db)
		}
		want := c.disagree == onlyFold || c.db && c.disagree != onlyDB
		if got := f.fold(c.a) == f.fold(c.b); got != want {
			t.Errorf("%+q %+q: fold equal %v, want %v", c.a, c.b, got, want)
		}
	}
}

func TestStopsWhenTheContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, s := range map[string]State{
		"categories": {Categories: []Category{{Key: "a", Path: "a", Name: "a"}}},
		"templates":  {ParameterTemplates: []ParameterTemplate{{Key: "a", Path: "a", Name: "a", Type: "text"}}},
		"companies":  {Companies: []Company{{Key: "a", Path: "a", Name: "a"}}},
		"parts": {Parts: []Part{{Key: "a", Path: "a", Name: "a",
			ManufacturerParts: []ManufacturerPart{{Key: "m", MPN: "m"}}}}},
	} {
		if err := newRun(nil, store.Actor{}, "repo").build(ctx, s); !errors.Is(err, context.Canceled) {
			t.Errorf("build, %s: %v", name, err)
		}
		r := newRun(nil, store.Actor{}, "repo")
		if err := r.build(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if err := r.checkState(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("checkState, %s: %v", name, err)
		}
	}
}

// Far more values than a part may have, so that sorting after each of them
// shows.
func TestPartValuesAreSortedOnce(t *testing.T) {
	p := &partObj{object: &object{}, doc: &parts.Part{}}
	ids := make([]bson.ObjectID, 100_000)
	for i := range ids {
		ids[i] = bson.NewObjectID()
	}
	for i, id := range slices.Backward(ids) {
		p.specs = append(p.specs, parts.ParameterSpec{Index: i, TemplateID: id, Value: "x"})
	}
	start := time.Now()
	newRun(nil, store.Actor{}, "repo").checkPartValues(p, nil)
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
	got := p.doc.Parameters
	if len(got) != len(ids) || !slices.IsSortedFunc(got, func(a, b parts.Parameter) int { return compareIDs(a.TemplateID, b.TemplateID) }) {
		t.Errorf("%d parameters, not sorted by template", len(got))
	}
}
