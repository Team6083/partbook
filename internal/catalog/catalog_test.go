package catalog_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }

var actor = store.Actor{ID: "sub-imp", Name: "Importer"}

func setup(t *testing.T) (*store.Store, *catalog.Service) {
	t.Helper()
	st := testutil.NewStore(t)
	if err := store.Migrate(context.Background(), st.DB); err != nil {
		t.Fatal(err)
	}
	return st, catalog.New(st)
}

func count(t *testing.T, ctx context.Context, st *store.Store, coll string) int64 {
	t.Helper()
	n, err := st.DB.Collection(coll).CountDocuments(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// batch is what the phase 7 import does: one outer transaction, import audit
// context, the regular operations, lookups seeing uncommitted writes.
func batch(ctx context.Context, st *store.Store, svc *catalog.Service, tail func(context.Context) error) error {
	return st.WithTransaction(ctx, func(ctx context.Context) error {
		ctx = store.WithImport(ctx, "imp-1")
		parent, err := svc.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "parent"})
		if err != nil {
			return err
		}
		pid := parent.ID.Hex()
		// The parent is not committed yet; the child's lookup must see it.
		child, err := svc.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "child", ParentID: &pid})
		if err != nil {
			return err
		}
		if n := countCategories(context.Background(), st); n != 0 {
			return errors.New("uncommitted writes are visible outside the transaction")
		}
		tpl, err := svc.CreateTemplate(ctx, actor, catalog.TemplateCreate{Name: "Len", Type: "number", Unit: ptr("mm")})
		if err != nil {
			return err
		}
		req := true
		params := []catalog.BindingInput{{TemplateID: tpl.ID.Hex(), Required: &req}}
		v := child.Version
		if _, err := svc.SetBindings(ctx, actor, child.ID.Hex(), v, catalog.BindingsPut{Version: &v, Parameters: &params}); err != nil {
			return err
		}
		return tail(ctx)
	})
}

func ptr[T any](v T) *T { return &v }

func TestImportStyleOuterTransactionCommits(t *testing.T) {
	st, svc := setup(t)
	ctx := context.Background()
	if err := batch(ctx, st, svc, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := count(t, ctx, st, store.Categories); n != 2 {
		t.Errorf("%d categories", n)
	}
	cur, err := st.DB.Collection(store.AuditEvents).Find(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	var evs []store.AuditEvent
	if err := cur.All(ctx, &evs); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 { // parent, child, template, child bindings
		t.Fatalf("%d audit events, want 4", len(evs))
	}
	for _, ev := range evs {
		if ev.Action != "import" || ev.ImportID == nil || *ev.ImportID != "imp-1" || ev.Actor != actor {
			t.Errorf("event %+v", ev)
		}
	}
}

func TestImportStyleOuterTransactionRollsBackEverything(t *testing.T) {
	st, svc := setup(t)
	ctx := context.Background()
	boom := errors.New("boom")
	if err := batch(ctx, st, svc, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	for _, c := range store.Collections {
		if n := count(t, ctx, st, c); n != 0 {
			t.Errorf("%s has %d documents after rollback", c, n)
		}
	}
	// A failure of a regular operation (duplicate) inside the batch aborts it all.
	err := batch(ctx, st, svc, func(ctx context.Context) error {
		_, err := svc.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "PARENT"})
		return err
	})
	var ae *apierr.Error
	if !errors.As(err, &ae) || ae.Code != apierr.CodeDuplicate {
		t.Fatalf("err = %v, want duplicate", err)
	}
	for _, c := range store.Collections {
		if n := count(t, ctx, st, c); n != 0 {
			t.Errorf("%s has %d documents after duplicate", c, n)
		}
	}
}

func TestWithTransactionDoesNotNest(t *testing.T) {
	st, _ := setup(t)
	ctx := context.Background()
	err := st.WithTransaction(ctx, func(ctx context.Context) error {
		return st.WithTransaction(ctx, func(ctx context.Context) error {
			_, err := st.DB.Collection(store.Companies).InsertOne(ctx, bson.M{"name": "x"})
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inner error aborts the outer transaction.
	boom := errors.New("boom")
	err = st.WithTransaction(ctx, func(ctx context.Context) error {
		_ = st.WithTransaction(ctx, func(ctx context.Context) error {
			_, err := st.DB.Collection(store.Companies).InsertOne(ctx, bson.M{"name": "y"})
			return err
		})
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if n := count(t, ctx, st, store.Companies); n != 1 {
		t.Errorf("%d companies, want 1", n)
	}
}

func countCategories(ctx context.Context, st *store.Store) int64 {
	n, _ := st.DB.Collection(store.Categories).CountDocuments(ctx, bson.D{})
	return n
}
