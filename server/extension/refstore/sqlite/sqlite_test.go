package sqlite_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/server/extension/refstore/refstoretest"
	"github.com/behinddwalls/scm/server/extension/refstore/sqlite"
)

func TestContract(t *testing.T) {
	refstoretest.Run(t, func(t *testing.T) func(repo string) refstore.Store {
		return open(t, filepath.Join(t.TempDir(), "refs.db"))
	})
}

func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "odd name?#%20.db")
	want := refstore.Ref{Name: "main", Version: 1}
	if err := open(t, path)("repo").Create(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if got, err := open(t, path)("repo").Get(t.Context(), "main"); err != nil || got.Version != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
	if found, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.db")); len(found) != 1 || found[0] != path {
		t.Errorf("database files are %q, want only %q", found, path)
	}
}

// TestOpenOldDatabase checks that refs survive the removal of a column.
func TestOpenOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refs.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `
		CREATE TABLE refs (repo TEXT NOT NULL, name TEXT NOT NULL, version INTEGER NOT NULL, changeset TEXT NOT NULL,
			deleted INTEGER NOT NULL, entry BLOB NOT NULL, PRIMARY KEY (repo, name)) WITHOUT ROWID;
		INSERT INTO refs VALUES ('repo', 'main', 7, '', 0, 'entry')`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s := open(t, path)("repo")
		if got, err := s.Get(t.Context(), "main"); err != nil || got.Version != 7 || string(got.Entry) != "entry" {
			t.Errorf("got %+v, %v", got, err)
		}
	}
	if err := open(t, path)("repo").Create(t.Context(), refstore.Ref{Name: "other", Version: 1}); err != nil {
		t.Error(err)
	}
}

func open(t *testing.T, path string) func(repo string) refstore.Store {
	t.Helper()
	db, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return func(repo string) refstore.Store { return sqlite.New(db, repo) }
}
