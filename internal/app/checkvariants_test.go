package app_test

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/app"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

func TestCheckVariantsCommand(t *testing.T) {
	uri := testutil.NewURI(t)
	env := map[string]string{
		"OIDC_ISSUER": "http://localhost/realms/test", "OIDC_AUDIENCE": audience, "MAINTAINER_ROLES": "m", "ADMIN_ROLES": "a",
		"MONGO_URI": uri,
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	run := func() (int, string, string) {
		var out, errb bytes.Buffer
		code := app.Main([]string{"check-variants"}, lookup, &out, &errb, app.BuildInfo{})
		return code, out.String(), errb.String()
	}
	if code, out, errs := run(); code != 0 || !strings.HasPrefix(out, "0 variants") {
		t.Fatalf("empty: %d %q %q", code, out, errs)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	tmpl, variant, listed, unlisted := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	value := func(id bson.ObjectID) bson.M { return bson.M{"templateId": id, "value": "v"} }
	insert := func(coll string, docs ...any) {
		if _, err := st.DB.Collection(coll).InsertMany(ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	insert(store.ParameterTemplates, bson.M{"_id": listed, "name": "Listed"}, bson.M{"_id": unlisted, "name": "Colour"})
	insert(store.Parts,
		bson.M{"_id": tmpl, "name": "Base", "variantParameters": bson.A{listed}},
		bson.M{"_id": variant, "name": "Red", "variantOfId": tmpl, "parameters": bson.A{value(listed), value(unlisted)}},
		bson.M{"_id": bson.NewObjectID(), "name": "Fine", "variantOfId": tmpl, "parameters": bson.A{value(listed)}})
	dump := func() []bson.M {
		cur, err := st.DB.Collection(store.Parts).Find(ctx, bson.D{})
		if err != nil {
			t.Fatal(err)
		}
		var docs []bson.M
		if err := cur.All(ctx, &docs); err != nil {
			t.Fatal(err)
		}
		return docs
	}
	before := dump()
	code, out, errs := run()
	want := `variant ` + variant.Hex() + ` "Red" of template part ` + tmpl.Hex() + ` "Base": "Colour" (` + unlisted.Hex() + ")\n1 variants "
	if code != 1 || !strings.HasPrefix(out, want) {
		t.Errorf("found: %d %q %q", code, out, errs)
	}
	if !reflect.DeepEqual(before, dump()) {
		t.Error("check-variants wrote")
	}

	env["MONGO_URI"] = "mongodb://127.0.0.1:1/x?serverSelectionTimeoutMS=200"
	if code, _, _ := run(); code != 2 {
		t.Errorf("no database: %d", code)
	}
	delete(env, "MONGO_URI")
	if code, _, _ := run(); code != 2 {
		t.Errorf("bad configuration: %d", code)
	}
}
