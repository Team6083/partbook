// Package catalog implements the operations on categories, parameter
// templates and category parameter bindings: input validation (via
// internal/domain), lookups and writes (via internal/store's audited write
// layer). The HTTP handlers in internal/api only decode requests, call a
// Service method and encode the result or the error.
//
// Pattern for later entities (parts, companies, ...): one input struct per
// operation with JSON tags (so handlers decode straight into it and the batch
// import can build the same struct), validation that accumulates domain
// field errors, then store.Insert / store.Update with a store.Kind.
//
// Batch import (phase 7). Every Service method takes the ctx it should run
// with and never starts a transaction of its own when ctx already carries
// one. The import opens a single outer transaction with
// store.Store.WithTransaction, derives ctx := store.WithImport(ctx, importID)
// inside it and calls the very same methods. Audit events then get action
// "import" and the importId, lookups see the batch's uncommitted writes, and
// the whole batch commits or rolls back together.
package catalog

import (
	"errors"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/store"
)

// Service is the entry point of the catalog operations.
type Service struct{ st *store.Store }

// New returns a Service on st.
func New(st *store.Store) *Service { return &Service{st: st} }

// ParseID converts the hex form of an id; ok is false when s is not one.
func ParseID(s string) (bson.ObjectID, bool) {
	id, err := bson.ObjectIDFromHex(s)
	return id, err == nil
}

// isNotFound reports whether err is a 404 API error.
func isNotFound(err error) bool {
	var e *apierr.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func hexIDs(ids []bson.ObjectID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.Hex()
	}
	return out
}
