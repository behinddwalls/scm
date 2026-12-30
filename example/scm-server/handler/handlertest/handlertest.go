// Package handlertest serves the real API on temporary stores, for tests of the
// handler and of its clients.
package handlertest

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/example/scm-server/handler"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/disk"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/server/extension/refstore/sqlite"
)

// Token may do everything in every repository.
const Token = "token"

type blobFactory func(repo string) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c.Repo) }

type refFactory func(repo string) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo) }

// Options are those of the controllers and of the handler. New fills in
// Handler.Controllers.
type Options struct {
	Controller controller.Options
	Handler    handler.Options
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
	tokens, err := auth.New([]auth.Token{{
		SHA256: auth.Hash(Token), Name: "Test User", Email: "test@example.com",
		Access: auth.Import, Repos: []string{auth.AllRepos},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return Options{
		Controller: controller.Options{
			Blobs:       blobFactory(func(repo string) (blobstore.Store, error) { return disk.New(filepath.Join(dir, "blobs", repo)) }),
			Refs:        refFactory(func(repo string) (refstore.Store, error) { return sqlite.New(db, repo), nil }),
			MaxBlobSize: 16 << 20,
		},
		Handler: handler.Options{Auth: tokens, Logger: slog.New(slog.DiscardHandler), Version: "test"},
	}
}

// New builds the controllers and the handler on top.
func New(t testing.TB, o Options) http.Handler {
	t.Helper()
	c, err := controller.New(o.Controller)
	if err != nil {
		t.Fatal(err)
	}
	o.Handler.Controllers = c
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
