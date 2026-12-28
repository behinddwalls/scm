package postgres_test

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/postgres"
	"github.com/behinddwalls/scm/extension/refstore/refstoretest"
)

// urlVar names the database to test against. Each test works in a schema of its
// own, which it drops at the end. If it is unset, the tests fail in CI and are
// skipped elsewhere.
const urlVar = "SCM_TEST_POSTGRES_URL"

func TestContract(t *testing.T) {
	refstoretest.Run(t, func(t *testing.T) func(repo string) refstore.Store {
		db := connect(t)
		if err := postgres.Migrate(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		return func(repo string) refstore.Store { return postgres.New(db, repo) }
	})
}

func TestMigrateConcurrently(t *testing.T) {
	db := connect(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := postgres.Migrate(t.Context(), db); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestMigrateKeepsRefs(t *testing.T) {
	db := connect(t)
	if err := postgres.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	s := postgres.New(db, "repo")
	if err := s.Create(t.Context(), refstore.Ref{Name: "main", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t.Context(), "main"); err != nil || got.Version != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// connect returns connections to an empty schema.
func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(urlVar)
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s must be set in CI", urlVar)
		}
		t.Skipf("%s is not set", urlVar)
	}
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("%s: %v", urlVar, err)
	}
	schema := "test_" + strings.ToLower(rand.Text())
	config.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The test's own context has ended by now.
		if _, err := db.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return db
}
