// Package store is the MongoDB access layer: connection, collection names,
// index migration and transactions.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
)

const (
	Categories         = "categories"
	ParameterTemplates = "parameterTemplates"
	CategoryParameters = "categoryParameters"
	Parts              = "parts"
	Companies          = "companies"
	ManufacturerParts  = "manufacturerParts"
	SupplierParts      = "supplierParts"
	AuditEvents        = "auditEvents"
	// ExternalSources holds one record per external source, by name.
	ExternalSources = "externalSources"
)

// Collections lists every collection.
var Collections = []string{
	Categories, ParameterTemplates, CategoryParameters, Parts,
	Companies, ManufacturerParts, SupplierParts, AuditEvents, ExternalSources,
}

// ConnectTimeout bounds the initial connection check in Open.
const ConnectTimeout = 10 * time.Second

// Store wraps the MongoDB client and the application database.
type Store struct {
	Client *mongo.Client
	DB     *mongo.Database
}

// DatabaseName returns the database named in the path of a MongoDB URI.
func DatabaseName(uri string) (string, error) {
	cs, err := connstring.Parse(uri)
	if err != nil {
		return "", errors.New("invalid MongoDB connection string")
	}
	if cs.Database == "" {
		return "", errors.New("MongoDB URI has no database name in its path")
	}
	return cs.Database, nil
}

// Open connects to MongoDB and verifies the connection with a ping. The
// database is the one named in the URI path.
func Open(ctx context.Context, uri string) (*Store, error) {
	dbName, err := DatabaseName(uri)
	if err != nil {
		return nil, err
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("connect to mongodb: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	if err := client.Ping(pctx, readpref.Primary()); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("ping mongodb: %w", err)
	}
	return &Store{Client: client, DB: client.Database(dbName)}, nil
}

// Ping checks that the primary is reachable.
func (s *Store) Ping(ctx context.Context) error {
	return s.Client.Ping(ctx, readpref.Primary())
}

// Close disconnects from MongoDB.
func (s *Store) Close(ctx context.Context) error {
	return s.Client.Disconnect(ctx)
}

// WithTransaction runs fn inside a MongoDB transaction (retrying transient
// errors as the driver does, so fn must be safe to run again). fn must pass
// the ctx it receives to every database call. The transaction commits when fn
// returns nil and aborts when it returns an error, which is returned
// unchanged. Requires a replica set.
//
// It is reentrant: when ctx already carries a session (an outer
// WithTransaction, as the batch import will use) fn simply runs in it with the
// same ctx, no nested transaction is opened, and commit or abort stays with
// the outermost caller. Reads inside see the transaction's own uncommitted
// writes.
func (s *Store) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if mongo.SessionFromContext(ctx) != nil {
		return fn(ctx)
	}
	sess, err := s.Client.StartSession()
	if err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	defer sess.EndSession(ctx)
	_, err = sess.WithTransaction(ctx, func(sc context.Context) (any, error) {
		return nil, fn(sc)
	})
	return err
}
