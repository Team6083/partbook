package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestDatabaseName(t *testing.T) {
	if n, err := store.DatabaseName("mongodb://u:p@h:27017/partbook?replicaSet=rs0"); err != nil || n != "partbook" {
		t.Fatalf("%q %v", n, err)
	}
	for _, bad := range []string{"mongodb://h:27017", "mongodb://h:27017/", "http://x/y", ""} {
		if _, err := store.DatabaseName(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func isDuplicateKey(err error) bool { return mongo.IsDuplicateKeyError(err) }

func TestMigrateIdempotentAndCaseInsensitiveUniqueness(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)

	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	names, err := st.DB.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, c := range store.Collections {
		if !have[c] {
			t.Errorf("collection %s missing after migrate", c)
		}
	}

	// Case-insensitive unique company name.
	companies := st.DB.Collection(store.Companies)
	if _, err := companies.InsertOne(ctx, bson.D{{Key: "name", Value: "Acme"}, {Key: "nameKeys", Value: bson.A{"Acme"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := companies.InsertOne(ctx, bson.D{{Key: "name", Value: "ACME"}, {Key: "nameKeys", Value: bson.A{"ACME"}}}); !isDuplicateKey(err) {
		t.Fatalf("case-insensitive duplicate: want duplicate key error, got %v", err)
	}
	if _, err := companies.InsertOne(ctx, bson.D{{Key: "name", Value: "Other"}, {Key: "nameKeys", Value: bson.A{"Other"}}}); err != nil {
		t.Fatal(err)
	}

	// Same name under different parents is fine; same parent differs by case only is not.
	cats := st.DB.Collection(store.Categories)
	for _, d := range []bson.D{
		{{Key: "parentId", Value: nil}, {Key: "name", Value: "Screws"}},
		{{Key: "parentId", Value: "p1"}, {Key: "name", Value: "Screws"}},
	} {
		if _, err := cats.InsertOne(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cats.InsertOne(ctx, bson.D{{Key: "parentId", Value: nil}, {Key: "name", Value: "sCREWS"}}); !isDuplicateKey(err) {
		t.Fatalf("category duplicate: %v", err)
	}

	act := func(d bson.D, status string) bson.D { return append(d, bson.E{Key: "status", Value: status}) }

	// supplierParts (companyId, sku): case-insensitive, only among active
	// documents that have a string sku.
	sp := st.DB.Collection(store.SupplierParts)
	if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "sku", Value: "ab-1"}}, "active")); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "sku", Value: "AB-1"}}, "active")); !isDuplicateKey(err) {
		t.Fatalf("sku duplicate: %v", err)
	}
	if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c2"}, {Key: "sku", Value: "AB-1"}}, "active")); err != nil {
		t.Fatalf("same sku other company: %v", err)
	}
	for i := range 2 { // inactive duplicates are allowed (future part revisions)
		if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "sku", Value: "AB-1"}, {Key: "n", Value: i}}, "inactive")); err != nil {
			t.Fatalf("inactive duplicate sku #%d: %v", i, err)
		}
	}
	for i := range 2 { // several parts without sku (null / missing) must not collide
		if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "sku", Value: nil}, {Key: "n", Value: i}}, "active")); err != nil {
			t.Fatalf("null sku #%d: %v", i, err)
		}
		if _, err := sp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "n", Value: i}}, "active")); err != nil {
			t.Fatalf("missing sku #%d: %v", i, err)
		}
	}

	// manufacturerParts (companyId, mpn): case-insensitive, only among active.
	mp := st.DB.Collection(store.ManufacturerParts)
	if _, err := mp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "mpn", Value: "LM358"}}, "active")); err != nil {
		t.Fatal(err)
	}
	if _, err := mp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "mpn", Value: "lm358"}}, "active")); !isDuplicateKey(err) {
		t.Fatalf("mpn duplicate: %v", err)
	}
	for i := range 2 {
		if _, err := mp.InsertOne(ctx, act(bson.D{{Key: "companyId", Value: "c1"}, {Key: "mpn", Value: "lm358"}, {Key: "n", Value: i}}, "inactive")); err != nil {
			t.Fatalf("inactive duplicate mpn #%d: %v", i, err)
		}
	}

	// parameterTemplates name, categoryParameters pair.
	pt := st.DB.Collection(store.ParameterTemplates)
	_, _ = pt.InsertOne(ctx, bson.D{{Key: "name", Value: "Length"}})
	if _, err := pt.InsertOne(ctx, bson.D{{Key: "name", Value: "length"}}); !isDuplicateKey(err) {
		t.Fatalf("template duplicate: %v", err)
	}
	cp := st.DB.Collection(store.CategoryParameters)
	_, _ = cp.InsertOne(ctx, bson.D{{Key: "categoryId", Value: "c"}, {Key: "templateId", Value: "t"}})
	if _, err := cp.InsertOne(ctx, bson.D{{Key: "categoryId", Value: "c"}, {Key: "templateId", Value: "t"}}); !isDuplicateKey(err) {
		t.Fatalf("binding duplicate: %v", err)
	}
}

func TestMigrateIndexNames(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ coll, index string }{
		{store.AuditEvents, "objectType_objectId_at"},
		{store.AuditEvents, "at_id"},
		{store.AuditEvents, "objectType_at_id"},
		{store.AuditEvents, "objectType_objectId_at_id"},
		{store.AuditEvents, "importId_at_id"},
		{store.AuditEvents, "actor.id_at_id"},
		{store.SupplierParts, "companyId_sku_ci_active_unique"},
		{store.Parts, "status_name_id_ci"},
		{store.Parts, "name_id_ci"},
	} {
		cur, err := st.DB.Collection(tc.coll).Indexes().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var specs []bson.M
		if err := cur.All(ctx, &specs); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range specs {
			if s["name"] == tc.index {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: index %s missing", tc.coll, tc.index)
		}
	}
}

func TestMigrateReplacesDescendingAuditIndex(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	indexes := st.DB.Collection(store.AuditEvents).Indexes()
	_, err := indexes.CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "at", Value: -1}, {Key: "_id", Value: -1}}, Options: options.Index().SetName("at_id_desc")})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(ctx, st.DB); err != nil {
			t.Fatal(err)
		}
	}
	specs, err := indexes.ListSpecifications(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range specs {
		if s.Name == "at_id_desc" {
			t.Error("at_id_desc was not dropped")
		}
	}
}

func TestWithTransaction(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil { // collections must exist before a transaction writes to them
		t.Fatal(err)
	}
	coll := st.DB.Collection(store.Companies)
	count := func() int64 {
		n, err := coll.CountDocuments(ctx, bson.D{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Commit.
	err := st.WithTransaction(ctx, func(ctx context.Context) error {
		_, err := coll.InsertOne(ctx, bson.D{{Key: "name", Value: "committed"}, {Key: "nameKeys", Value: bson.A{"committed"}}})
		return err
	})
	if err != nil || count() != 1 {
		t.Fatalf("commit: err=%v count=%d", err, count())
	}

	// Abort: the callback error is returned and the write is rolled back.
	boom := errors.New("boom")
	err = st.WithTransaction(ctx, func(ctx context.Context) error {
		if _, err := coll.InsertOne(ctx, bson.D{{Key: "name", Value: "rolled back"}, {Key: "nameKeys", Value: bson.A{"rolled back"}}}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("abort: err=%v", err)
	}
	if count() != 1 {
		t.Fatalf("abort: count=%d, want 1", count())
	}

	// A failing write inside the transaction (duplicate key) aborts earlier writes too.
	err = st.WithTransaction(ctx, func(ctx context.Context) error {
		if _, err := coll.InsertOne(ctx, bson.D{{Key: "name", Value: "second"}, {Key: "nameKeys", Value: bson.A{"second"}}}); err != nil {
			return err
		}
		_, err := coll.InsertOne(ctx, bson.D{{Key: "name", Value: "SECOND"}, {Key: "nameKeys", Value: bson.A{"SECOND"}}})
		return err
	})
	if !isDuplicateKey(err) || count() != 1 {
		t.Fatalf("dup in tx: err=%v count=%d", err, count())
	}
}

// Companies written before aliases existed get aliases [], nameKeys [name]
// and defaultCurrency null from the migration, before the unique nameKeys
// index exists, without a version bump or audit events; running it again
// changes nothing.
func TestMigrateBackfillsCompanies(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	companies := st.DB.Collection(store.Companies)
	for _, name := range []string{"Old A", "Old B", "Old C"} {
		if _, err := companies.InsertOne(ctx, bson.D{{Key: "name", Value: name}, {Key: "version", Value: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	// A document that already has the new fields keeps them.
	if _, err := companies.InsertOne(ctx, bson.D{{Key: "name", Value: "New"}, {Key: "version", Value: 3},
		{Key: "aliases", Value: bson.A{"Nu"}}, {Key: "nameKeys", Value: bson.A{"New", "Nu"}}, {Key: "defaultCurrency", Value: "TWD"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := store.Migrate(ctx, st.DB); err != nil {
			t.Fatalf("migrate %d: %v", i+1, err)
		}
	}
	var docs []bson.M
	cur, err := companies.Find(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	if err := cur.All(ctx, &docs); err != nil {
		t.Fatal(err)
	}
	if len(docs) != 4 {
		t.Fatalf("docs: %v", docs)
	}
	for _, d := range docs {
		name := d["name"].(string)
		aliases, _ := d["aliases"].(bson.A)
		keys, _ := d["nameKeys"].(bson.A)
		cur, hasCur := d["defaultCurrency"]
		if name == "New" {
			if d["version"] != int32(3) || len(aliases) != 1 || len(keys) != 2 || cur != "TWD" {
				t.Errorf("existing fields changed: %v", d)
			}
			continue
		}
		if d["version"] != int32(1) || aliases == nil || len(aliases) != 0 || len(keys) != 1 || keys[0] != name || !hasCur || cur != nil {
			t.Errorf("backfill of %s: %v", name, d)
		}
	}
	if n, err := st.DB.Collection(store.AuditEvents).CountDocuments(ctx, bson.D{}); err != nil || n != 0 {
		t.Errorf("audit events: %d %v", n, err)
	}
	// The index enforces uniqueness across names and aliases, case-insensitively.
	_, err = companies.InsertOne(ctx, bson.D{{Key: "name", Value: "Other"}, {Key: "nameKeys", Value: bson.A{"Other", "NU"}}})
	if !isDuplicateKey(err) {
		t.Fatalf("alias collision: want duplicate key, got %v", err)
	}
	_, err = companies.InsertOne(ctx, bson.D{{Key: "name", Value: "Other"}, {Key: "nameKeys", Value: bson.A{"Other", "old a"}}})
	if !isDuplicateKey(err) {
		t.Fatalf("name collision: want duplicate key, got %v", err)
	}
}

// (source, key) is unique per collection among managed documents only.
func TestMigrateManagedByUnique(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	for _, coll := range []string{
		store.Categories, store.ParameterTemplates, store.Parts,
		store.Companies, store.ManufacturerParts, store.SupplierParts,
	} {
		for i, c := range []struct {
			by  *store.ManagedBy
			dup bool
		}{
			{by: &store.ManagedBy{Source: "repo", Key: "a"}},
			{by: &store.ManagedBy{Source: "repo", Key: "a", Path: "other"}, dup: true},
			{by: &store.ManagedBy{Source: "repo", Key: "A"}},
			{by: &store.ManagedBy{Source: "other", Key: "a"}},
			{}, {},
		} {
			// Distinct values for the other unique indexes.
			name := fmt.Sprintf("n%d", i)
			m := store.Meta{ID: bson.NewObjectID(), ManagedBy: c.by}
			_, err := st.DB.Collection(coll).InsertOne(ctx, struct {
				store.Meta `bson:",inline"`
				Name       string   `bson:"name"`
				NameKeys   []string `bson:"nameKeys"`
			}{m, name, []string{name}})
			if got := mongo.IsDuplicateKeyError(err); got != c.dup || (!c.dup && err != nil) {
				t.Errorf("%s case %d: %v", coll, i, err)
			}
		}
	}
}

// indexDocs returns the index documents of every collection by
// "collection/name".
func indexDocs(t *testing.T, db *mongo.Database) map[string]bson.M {
	t.Helper()
	ctx := context.Background()
	out := map[string]bson.M{}
	for _, coll := range store.Collections {
		cur, err := db.Collection(coll).Indexes().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var docs []bson.M
		if err := cur.All(ctx, &docs); err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			out[coll+"/"+d["name"].(string)] = d
		}
	}
	return out
}

func replaceIndex(t *testing.T, db *mongo.Database, coll, name string, keys bson.D, opts *options.IndexOptionsBuilder) {
	t.Helper()
	ctx := context.Background()
	indexes := db.Collection(coll).Indexes()
	if err := indexes.DropOne(ctx, name); err != nil {
		t.Fatal(err)
	}
	if _, err := indexes.CreateOne(ctx, mongo.IndexModel{Keys: keys, Options: opts.SetName(name)}); err != nil {
		t.Fatal(err)
	}
}

// logs captures what is logged while the test runs.
func logs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestMigrateRebuildsChangedIndex(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	wanted := indexDocs(t, st.DB)
	buf := logs(t)

	// One change of each compared part, on indexes that are not unique.
	replaceIndex(t, st.DB, store.Parts, "categoryId", bson.D{{Key: "categoryId", Value: -1}}, options.Index())
	replaceIndex(t, st.DB, store.Parts, "name_id_ci", bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}},
		options.Index().SetCollation(&options.Collation{Locale: "en", Strength: 2, NumericOrdering: true}))
	replaceIndex(t, st.DB, store.AuditEvents, "importId_at_id",
		bson.D{{Key: "importId", Value: 1}, {Key: "at", Value: 1}, {Key: "_id", Value: 1}}, options.Index())
	replaceIndex(t, st.DB, store.Parts, "status", bson.D{{Key: "status", Value: 1}},
		options.Index().SetExpireAfterSeconds(3600))
	// Unique where it must not be.
	replaceIndex(t, st.DB, store.SupplierParts, "partId", bson.D{{Key: "partId", Value: 1}}, options.Index().SetUnique(true))
	// An index partbook does not know.
	if _, err := st.DB.Collection(store.Parts).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "description", Value: 1}}, Options: options.Index().SetName("operators_own")}); err != nil {
		t.Fatal(err)
	}

	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	got := indexDocs(t, st.DB)
	if got["parts/operators_own"] == nil {
		t.Error("an unknown index was dropped")
	}
	delete(got, "parts/operators_own")
	if !reflect.DeepEqual(got, wanted) {
		t.Errorf("indexes:\n got %v\nwant %v", got, wanted)
	}
	for _, name := range []string{"categoryId", "name_id_ci", "importId_at_id", "status", "partId"} {
		if !strings.Contains(buf.String(), "index="+name+"\n") {
			t.Errorf("no log line for %s: %s", name, buf)
		}
	}
	if n := strings.Count(buf.String(), "rebuilding"); n != 5 {
		t.Errorf("%d rebuilds, want 5: %s", n, buf)
	}

	// Nothing differs any more, whatever defaults the server filled in.
	buf.Reset()
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("second run: %s", buf)
	}
}

// Two runs that both find an index to rebuild: only one may drop it, as the
// other would drop the new, unique one while servers write.
func TestMigrateConcurrentRebuild(t *testing.T) {
	const name = "managedBy_source_key_unique"
	for _, tt := range []struct {
		during string // the command of the first run at which the second starts
		wait   time.Duration
	}{
		{"createIndexes", time.Minute}, // after the first run looked; the second completes
		{"dropIndexes", time.Second},   // just before the first run drops; the second has to wait
	} {
		t.Run(tt.during, func(t *testing.T) {
			ctx := context.Background()
			uri := testutil.NewURI(t)
			dbName, err := store.DatabaseName(uri)
			if err != nil {
				t.Fatal(err)
			}
			var drops atomic.Int32
			connect := func(started func(command string)) *mongo.Database {
				client, err := mongo.Connect(options.Client().ApplyURI(uri).SetMonitor(&event.CommandMonitor{
					Started: func(_ context.Context, ev *event.CommandStartedEvent) {
						if ev.CommandName == "dropIndexes" {
							drops.Add(1)
						}
						started(ev.CommandName)
					}}))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = client.Disconnect(ctx) })
				return client.Database(dbName)
			}
			second := connect(func(string) {})
			if err := store.Migrate(ctx, second); err != nil {
				t.Fatal(err)
			}
			wanted := indexDocs(t, second)
			replaceIndex(t, second, store.Parts, name,
				bson.D{{Key: "managedBy.source", Value: 1}, {Key: "managedBy.key", Value: 1}}, options.Index())
			drops.Store(0)

			var once sync.Once
			done := make(chan error, 1)
			first := connect(func(command string) {
				if command != tt.during {
					return
				}
				once.Do(func() {
					finished := make(chan struct{})
					go func() { done <- store.Migrate(ctx, second); close(finished) }()
					select {
					case <-finished:
					case <-time.After(tt.wait):
					}
				})
			})
			if err := store.Migrate(ctx, first); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if n := drops.Load(); n != 1 {
				t.Errorf("%d drops, want 1", n)
			}
			if got := indexDocs(t, second); !reflect.DeepEqual(got, wanted) {
				t.Errorf("indexes:\n got %v\nwant %v", got, wanted)
			}
		})
	}
}

func TestMigrateRefusesChangedUniqueIndex(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	// Case-sensitive instead of case-insensitive, and another filter.
	replaceIndex(t, st.DB, store.Companies, "name_ci_unique", bson.D{{Key: "name", Value: 1}}, options.Index().SetUnique(true))
	replaceIndex(t, st.DB, store.ManufacturerParts, "companyId_mpn_ci_active_unique",
		bson.D{{Key: "companyId", Value: 1}, {Key: "mpn", Value: 1}},
		options.Index().SetUnique(true).SetCollation(store.CICollation()))
	// A change that could be made waits for the refused ones.
	replaceIndex(t, st.DB, store.Parts, "categoryId", bson.D{{Key: "categoryId", Value: -1}}, options.Index())
	before := indexDocs(t, st.DB)

	err := store.Migrate(ctx, st.DB)
	if err == nil {
		t.Fatal("migrate succeeded")
	}
	for _, want := range []string{
		`unique index "name_ci_unique" on companies`, "(collation differs)", `db.getCollection("companies").dropIndex("name_ci_unique")`,
		`unique index "companyId_mpn_ci_active_unique" on manufacturerParts`, "(partial filter differs)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if !reflect.DeepEqual(indexDocs(t, st.DB), before) {
		t.Error("indexes were changed")
	}

	// What the message says to do works.
	for coll, name := range map[string]string{store.Companies: "name_ci_unique", store.ManufacturerParts: "companyId_mpn_ci_active_unique"} {
		if err := st.DB.Collection(coll).Indexes().DropOne(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateDropsRetiredIndexes(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewStore(t)
	// As the first versions created them.
	for coll, models := range map[string][]mongo.IndexModel{
		store.ManufacturerParts: {{Keys: bson.D{{Key: "companyId", Value: 1}, {Key: "mpn", Value: 1}},
			Options: options.Index().SetName("companyId_mpn_ci_unique").SetUnique(true).SetCollation(store.CICollation())}},
		store.SupplierParts: {{Keys: bson.D{{Key: "companyId", Value: 1}, {Key: "sku", Value: 1}},
			Options: options.Index().SetName("companyId_sku_ci_unique").SetUnique(true).SetCollation(store.CICollation()).
				SetPartialFilterExpression(bson.D{{Key: "sku", Value: bson.D{{Key: "$type", Value: "string"}}}})}},
		store.AuditEvents: {
			{Keys: bson.D{{Key: "at", Value: -1}}, Options: options.Index().SetName("at_desc")},
			{Keys: bson.D{{Key: "importId", Value: 1}, {Key: "at", Value: 1}}, Options: options.Index().SetName("importId_at")},
			{Keys: bson.D{{Key: "actor.id", Value: 1}, {Key: "at", Value: -1}}, Options: options.Index().SetName("actor.id_at")},
		},
	} {
		if _, err := st.DB.Collection(coll).Indexes().CreateMany(ctx, models); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	got := indexDocs(t, st.DB)
	for _, gone := range []string{
		"manufacturerParts/companyId_mpn_ci_unique", "supplierParts/companyId_sku_ci_unique",
		"auditEvents/at_desc", "auditEvents/importId_at", "auditEvents/actor.id_at",
	} {
		if got[gone] != nil {
			t.Errorf("%s was not dropped", gone)
		}
	}
}

// Migrating a migrated database must not wait for the writes of a running
// server, nor make them wait: it takes no exclusive lock on a collection.
func TestMigrateAgainDoesNotLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st := testutil.NewStore(t)
	if err := store.Migrate(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	err := st.WithTransaction(ctx, func(tx context.Context) error {
		for _, coll := range store.Collections {
			if _, err := st.DB.Collection(coll).InsertOne(tx, bson.D{{Key: "name", Value: "held"}}); err != nil {
				return err
			}
		}
		again, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return store.Migrate(again, st.DB) // not part of the transaction
	})
	if err != nil {
		t.Fatalf("migrate during a transaction: %v", err)
	}
}
