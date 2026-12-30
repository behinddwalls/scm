package postgres_test

import (
	"context"
	"crypto/rand"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/postgres"
	"github.com/behinddwalls/scm/extension/refstore/refstoretest"
	"github.com/behinddwalls/scm/internal/testtools/testservers"
)

func TestMain(m *testing.M) { testservers.Main(m) }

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
	// An old table, with a column that has since gone.
	if _, err := db.Exec(t.Context(), `
		CREATE TABLE refs (repo TEXT COLLATE "C" NOT NULL, name TEXT COLLATE "C" NOT NULL, version BIGINT NOT NULL, changeset TEXT NOT NULL,
			deleted BOOLEAN NOT NULL, entry BYTEA NOT NULL, PRIMARY KEY (repo, name));
		INSERT INTO refs VALUES ('repo', 'old', 7, '', FALSE, 'entry')`); err != nil {
		t.Fatal(err)
	}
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
	for name, version := range map[string]int64{"old": 7, "main": 1} {
		if got, err := s.Get(t.Context(), name); err != nil || got.Version != version {
			t.Errorf("got %+v, %v, want version %d", got, err, version)
		}
	}
}

// connect returns connections to a schema that is empty, and gone after the
// test.
func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(testservers.StartPostgres(t))
	if err != nil {
		t.Fatal(err)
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
