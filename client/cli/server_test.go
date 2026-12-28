package cli

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/client/remote"
	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/auth/static"
	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/disk"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/sqlite"
	"github.com/behinddwalls/scm/server"
)

type blobFactory func(blobstore.Config) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c) }

type refFactory func(refstore.Config) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c) }

// testServer is a real server that can lose its replies.
type testServer struct {
	t   *testing.T
	url string

	mu       sync.Mutex
	failWith connect.Code // if set, the next change gets this for a reply
}

// startServer runs a server. It accepts the token "secret", which is Ada's and
// allows everything, and "writer", which does not allow imports.
func startServer(t *testing.T) (*testServer, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "refs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	tokens, err := static.New([]static.Token{
		{SHA256: static.Hash("secret"), Name: "Ada", Email: "ada@example.com", Access: auth.Import, Repos: []string{static.AllRepos}},
		{SHA256: static.Hash("writer"), Name: "Will", Access: auth.Write, Repos: []string{static.AllRepos}},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.New(server.Options{
		Blobs:  blobFactory(func(c blobstore.Config) (blobstore.Store, error) { return disk.New(filepath.Join(dir, c.Repo)) }),
		Refs:   refFactory(func(c refstore.Config) (refstore.Store, error) { return sqlite.New(db, c.Repo), nil }),
		Auth:   tokens,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{t: t}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := s.lost(r.URL.Path); code != 0 {
			handler.ServeHTTP(httptest.NewRecorder(), r)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, `{"code":%q,"message":"the reply was lost"}`, code)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s, srv.URL
}

// loseReply makes the next change to a ref, or the next import of commits, look
// like a failure to the client, though it takes effect.
func (s *testServer) loseReply(as connect.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWith = as
}

func (s *testServer) lost(path string) connect.Code {
	switch path {
	case scmv1connect.RefServiceCreateRefProcedure, scmv1connect.RefServiceLandProcedure,
		scmv1connect.ImportServiceImportCommitsProcedure:
	default:
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	code := s.failWith
	s.failWith = 0
	return code
}

func (s *testServer) client() *remote.Client {
	return remote.New(http.DefaultClient, s.url, "secret")
}

// ref returns the changeset that a ref of the project points to.
func (s *testServer) ref(name string) string {
	s.t.Helper()
	resp, err := s.client().Refs.GetRef(s.t.Context(), connect.NewRequest(&scmv1.GetRefRequest{Repo: "project", Name: name}))
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.Msg.Ref.ChangesetId
}

// messages returns those of the changesets on the project's main, newest first.
func (s *testServer) messages() []string {
	s.t.Helper()
	resp, err := s.client().Changesets.ListHistory(s.t.Context(), connect.NewRequest(&scmv1.ListHistoryRequest{
		Repo: "project", Revision: "main", PageSize: 1000,
	}))
	if err != nil {
		s.t.Fatal(err)
	}
	var all []string
	for _, c := range resp.Msg.Changesets {
		all = append(all, c.Message)
	}
	return all
}
