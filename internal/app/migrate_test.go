package app_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/app"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestMigrateRebuildsSearchText(t *testing.T) {
	uri := testutil.NewURI(t)
	env := map[string]string{
		"OIDC_ISSUER": "http://localhost/realms/test", "OIDC_AUDIENCE": audience, "MAINTAINER_ROLES": "m", "ADMIN_ROLES": "a",
		"MONGO_URI": uri,
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	migrate := func(changed int) {
		t.Helper()
		var out, errb bytes.Buffer
		if code := app.Main([]string{"migrate"}, lookup, &out, &errb, app.BuildInfo{}); code != 0 {
			t.Fatalf("migrate: %d %q %q", code, out.String(), errb.String())
		}
		if want := fmt.Sprintf(`"changed":%d`, changed); !strings.Contains(out.String(), want) {
			t.Errorf("migrate: no %s in %s", want, out.String())
		}
	}

	ctx := context.Background()
	st, err := store.Open(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	insert := func(coll string, docs ...any) {
		t.Helper()
		if _, err := st.DB.Collection(coll).InsertMany(ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	// Data of a version without searchText, and one part with a stale text.
	tmpl, variant, stale, company, template := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	insert(store.Companies, bson.M{"_id": company, "name": "Acme Co", "aliases": bson.A{"AC"}, "nameKeys": bson.A{"Acme Co", "AC"}})
	insert(store.Parts,
		bson.M{"_id": tmpl, "name": "Base", "version": 3, "parameters": bson.A{bson.M{"templateId": template, "value": "5", "unit": "mm"}}},
		bson.M{"_id": variant, "name": "Red One", "variantOfId": tmpl, "version": 1},
		bson.M{"_id": stale, "name": "Stale", "searchText": "old", "version": 1})
	insert(store.ManufacturerParts, bson.M{"_id": bson.NewObjectID(), "partId": variant, "companyId": company, "mpn": "MPN-1", "status": "inactive"})
	// More parts than one batch takes.
	const more = 600
	many := make([]any, more)
	for i := range many {
		many[i] = bson.M{"_id": bson.NewObjectID(), "name": fmt.Sprintf("Part %d", i), "version": 1}
	}
	insert(store.Parts, many...)

	migrate(more + 3)
	for id, want := range map[bson.ObjectID]string{
		tmpl: "base\n5mm", variant: "redone\n5mm\nmpn1\nacmeco\nac", stale: "stale",
	} {
		var doc struct {
			SearchText string `bson:"searchText"`
			Version    int    `bson:"version"`
		}
		if err := st.DB.Collection(store.Parts).FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		if doc.SearchText != want || doc.Version == 0 || (id == tmpl && doc.Version != 3) {
			t.Errorf("text %q, version %d, want %q", doc.SearchText, doc.Version, want)
		}
	}
	migrate(0)
}
