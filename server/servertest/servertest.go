// Package servertest runs the real server on temporary stores, for tests of
// the server and of its clients.
package servertest

import (
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/auth/static"
	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/disk"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/sqlite"
	"github.com/behinddwalls/scm/server"
)

// Token may do everything in every repository.
const Token = "token"

type blobFactory func(repo string) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c.Repo) }

type refFactory func(repo string) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo) }

// Options returns the options of a server with empty stores on the local disk,
// which accepts Token. A test can change them before it calls Start.
func Options(t testing.TB) server.Options {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "refs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	tokens, err := static.New([]static.Token{{
		SHA256: static.Hash(Token), Name: "Test User", Email: "test@example.com",
		Access: auth.Import, Repos: []string{static.AllRepos},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return server.Options{
		Blobs:       blobFactory(func(repo string) (blobstore.Store, error) { return disk.New(filepath.Join(dir, "blobs", repo)) }),
		Refs:        refFactory(func(repo string) (refstore.Store, error) { return sqlite.New(db, repo), nil }),
		Auth:        tokens,
		Logger:      slog.New(slog.DiscardHandler),
		MaxBlobSize: 16 << 20,
		Version:     "test",
	}
}

// Start runs a server until the test ends, and returns its URL.
func Start(t testing.TB, o server.Options) string {
	t.Helper()
	s, err := server.New(o)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	return h.URL
}
