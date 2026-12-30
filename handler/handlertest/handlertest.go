// Package handlertest serves the real API on temporary stores, for tests of the
// handler and of its clients.
package handlertest

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/auth/static"
	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/disk"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/sqlite"
	"github.com/behinddwalls/scm/handler"
	"github.com/behinddwalls/scm/repo"
)

// Token may do everything in every repository.
const Token = "token"

type blobFactory func(repo string) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c.Repo) }

type refFactory func(repo string) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo) }

// Options are those of both layers. New fills in Handler.Repos.
type Options struct {
	Repo    repo.Options
	Handler handler.Options
}

// NewOptions returns options with empty stores on the local disk, which accept
// Token. A test can change them before it calls New or Start.
func NewOptions(t testing.TB) Options {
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
	return Options{
		Repo: repo.Options{
			Blobs:       blobFactory(func(repo string) (blobstore.Store, error) { return disk.New(filepath.Join(dir, "blobs", repo)) }),
			Refs:        refFactory(func(repo string) (refstore.Store, error) { return sqlite.New(db, repo), nil }),
			MaxBlobSize: 16 << 20,
		},
		Handler: handler.Options{Auth: tokens, Logger: slog.New(slog.DiscardHandler), Version: "test"},
	}
}

// New builds both layers.
func New(t testing.TB, o Options) http.Handler {
	t.Helper()
	repos, err := repo.NewService(o.Repo)
	if err != nil {
		t.Fatal(err)
	}
	o.Handler.Repos = repos
	h, err := handler.New(o.Handler)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Start serves the API until the test ends, and returns its URL.
func Start(t testing.TB, o Options) string {
	t.Helper()
	h := httptest.NewServer(New(t, o))
	t.Cleanup(h.Close)
	return h.URL
}
