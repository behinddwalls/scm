package gitimport_test

import (
	"errors"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/example/scm-server/handler/handlertest"
	"github.com/behinddwalls/scm/platform/base/object"
)

const (
	testRepo        = "project"
	testMaxBlobSize = 3 << 20
)

// server is a real scm server, behind a connection that a test can break.
type server struct {
	t      *testing.T
	client *remote.Client

	mu sync.Mutex
	// remaining is how many more calls of a method get through. Methods that
	// are not in it always do.
	remaining map[string]int
}

func newServer(t *testing.T) *server {
	t.Helper()
	o := handlertest.NewOptions(t)
	o.Controller.MaxBlobSize = testMaxBlobSize
	s := &server{t: t}
	s.client = remote.New(&http.Client{Transport: s}, handlertest.Start(t, o), handlertest.Token)
	return s
}

func (s *server) RoundTrip(r *http.Request) (*http.Response, error) {
	if !s.allow(path.Base(r.URL.Path)) {
		if r.Body != nil {
			io.Copy(io.Discard, r.Body)
			r.Body.Close()
		}
		return nil, errors.New("connection lost")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (s *server) allow(method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, limited := s.remaining[method]
	if limited && n > 0 {
		s.remaining[method]--
	}
	return !limited || n > 0
}

func (s *server) limit(remaining map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remaining = remaining
}

// refs returns the changeset that each ref points at.
func (s *server) refs() map[string]string {
	s.t.Helper()
	resp, err := s.client.Refs.ListRefs(s.t.Context(), connect.NewRequest(&scmv1.ListRefsRequest{Repo: testRepo}))
	if err != nil {
		s.t.Fatal(err)
	}
	refs := make(map[string]string)
	for _, r := range resp.Msg.Refs {
		refs[r.Name] = r.ChangesetId
	}
	return refs
}

// imported returns the changesets that git commits became. Those that were not
// imported are left out.
func (s *server) imported(commits ...string) map[string]string {
	s.t.Helper()
	resp, err := s.client.Import.FindImportedCommits(s.t.Context(), connect.NewRequest(&scmv1.FindImportedCommitsRequest{Repo: testRepo, GitCommits: commits}))
	if err != nil {
		s.t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, c := range resp.Msg.Commits {
		ids[c.GitCommit] = c.ChangesetId
	}
	return ids
}

func (s *server) changeset(revision string) *scmv1.Changeset {
	s.t.Helper()
	resp, err := s.client.Changesets.GetChangeset(s.t.Context(), connect.NewRequest(&scmv1.GetChangesetRequest{Repo: testRepo, Revision: revision}))
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.Msg.Changeset
}

// files returns every file of a changeset, by path.
func (s *server) files(c *scmv1.Changeset) map[string]remote.File {
	s.t.Helper()
	tree, err := object.ParseID(c.TreeId)
	if err != nil {
		s.t.Fatal(err)
	}
	files, err := s.client.ListFiles(s.t.Context(), testRepo, tree, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return files
}

// land changes a file on main without git.
func (s *server) land(path, content string) {
	s.t.Helper()
	ctx := s.t.Context()
	id := object.Sum(object.KindBlob, []byte(content))
	err := s.client.Upload(ctx, testRepo, []remote.Blob{{
		ID: id, Size: int64(len(content)), Name: path,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil },
	}})
	if err != nil {
		s.t.Fatal(err)
	}
	created, err := s.client.Changesets.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{
		Repo: testRepo, BaseId: s.refs()["main"], Message: "Edit here",
		Changes: []*scmv1.Change{{Path: path, Mode: scmv1.Mode_MODE_FILE, BlobId: id.String()}},
	}))
	if err != nil {
		s.t.Fatal(err)
	}
	landed, err := s.client.Refs.Land(ctx, connect.NewRequest(&scmv1.LandRequest{
		Repo: testRepo, Ref: "main", ChangesetId: created.Msg.Changeset.Id, RequestId: "land",
	}))
	if err != nil || landed.Msg.GetLanded() == nil {
		s.t.Fatalf("landing gave %v, %v", landed, err)
	}
}
