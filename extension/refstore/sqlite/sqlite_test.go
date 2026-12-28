package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/refstoretest"
	"github.com/behinddwalls/scm/extension/refstore/sqlite"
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

func open(t *testing.T, path string) func(repo string) refstore.Store {
	t.Helper()
	db, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return func(repo string) refstore.Store { return sqlite.New(db, repo) }
}
