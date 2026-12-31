// Package testutil starts a real MongoDB (single-node replica set, via
// testcontainers) for integration tests and hands every test a fresh
// database.
//
// Usage, once per test package:
//
//	func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }
//
// and in tests:
//
//	st := testutil.NewStore(t)
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/team6083/partbook/internal/store"
	"github.com/testcontainers/testcontainers-go"
	tcmongo "github.com/testcontainers/testcontainers-go/modules/mongodb"
)

// Image is the MongoDB image used by tests; keep it equal to the version
// used by examples/docker-compose.yml.
const Image = "mongo:8"

// EnvMongoURI, when set, points the tests at an existing replica set
// (a URI without database path) instead of starting a container.
const EnvMongoURI = "PARTBOOK_TEST_MONGO_URI"

var (
	mu      sync.Mutex
	baseURI string
)

// Main starts MongoDB, runs the package tests and tears MongoDB down. It
// returns the exit code for os.Exit.
func Main(m *testing.M) int {
	ctx := context.Background()
	if uri := os.Getenv(EnvMongoURI); uri != "" {
		baseURI = uri
		return m.Run()
	}
	ctr, err := tcmongo.Run(ctx, Image, tcmongo.WithReplicaSet("rs0"),
		// Creating and dropping a database per test is mostly waiting for the
		// disk. The data does not outlive the container, so keep it in memory.
		testcontainers.WithTmpfs(map[string]string{"/data/db": "rw"}),
		// Every test creates a database (8 collections, ~25 index files). With
		// Docker's default soft limit of 1024 open files, WiredTiger panics
		// ("Too many open files") after a few dozen tests. MongoDB recommends
		// at least 64000.
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Ulimits = append(hc.Ulimits, &container.Ulimit{Name: "nofile", Soft: 64000, Hard: 64000})
		}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "testutil: start mongodb container:", err)
		if ctr != nil {
			_ = testcontainers.TerminateContainer(ctr)
		}
		return 1
	}
	defer func() { _ = testcontainers.TerminateContainer(ctr) }()
	baseURI, err = ctr.ConnectionString(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testutil: connection string:", err)
		return 1
	}
	return m.Run()
}

// NewURI returns a connection URI whose database is new and unique. The
// database is dropped when the test ends.
func NewURI(t testing.TB) string {
	t.Helper()
	mu.Lock()
	base := baseURI
	mu.Unlock()
	if base == "" {
		t.Fatal("testutil.Main was not used in TestMain")
	}
	var r [6]byte
	_, _ = rand.Read(r[:])
	name := "test_" + hex.EncodeToString(r[:])
	uri := withDatabase(base, name)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if st, err := store.Open(ctx, uri); err == nil {
			_ = st.DB.Drop(ctx)
			_ = st.Close(ctx)
		}
	})
	return uri
}

// NewStore opens a store on a fresh database.
func NewStore(t testing.TB) *store.Store {
	t.Helper()
	uri := NewURI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.Open(ctx, uri)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

// withDatabase inserts db as the path of a database-less MongoDB URI.
func withDatabase(uri, db string) string {
	scheme, rest, _ := strings.Cut(uri, "://")
	authority, query, hasQuery := strings.Cut(rest, "?")
	authority = strings.TrimSuffix(authority, "/")
	out := scheme + "://" + authority + "/" + db
	if hasQuery {
		out += "?" + query
	}
	return out
}
