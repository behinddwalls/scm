package gitimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/object"
)

const (
	testRepo        = "project"
	testMaxBlobSize = 3 << 20
)

// file is what the test server knows about one path.
type file struct {
	mode scmv1.Mode
	blob string
}

// server implements the calls an import makes and keeps everything in memory.
// It is stricter than the real server, so that a sloppy import fails here.
type server struct {
	scmv1connect.UnimplementedServerServiceHandler
	scmv1connect.UnimplementedBlobServiceHandler
	scmv1connect.UnimplementedRefServiceHandler
	scmv1connect.UnimplementedImportServiceHandler

	Server // clients that call this server

	mu      sync.Mutex
	blobs   map[string]bool
	commits map[string]*scmv1.GitCommit
	files   map[string]map[string]file // every file, by git commit
	refs    map[string]string          // holds git commits
	landed  bool                       // something was landed on main

	failAfter int // fail once this many commits are recorded
	failPut   bool
}

func newServer(t *testing.T) *server {
	s := &server{
		blobs:   make(map[string]bool),
		commits: make(map[string]*scmv1.GitCommit),
		files:   make(map[string]map[string]file),
		refs:    make(map[string]string),
	}
	mux := http.NewServeMux()
	mux.Handle(scmv1connect.NewServerServiceHandler(s))
	mux.Handle(scmv1connect.NewBlobServiceHandler(s))
	mux.Handle(scmv1connect.NewRefServiceHandler(s))
	mux.Handle(scmv1connect.NewImportServiceHandler(s))
	h := httptest.NewServer(mux)
	t.Cleanup(h.Close)
	s.Server = Server{
		Info:    scmv1connect.NewServerServiceClient(h.Client(), h.URL),
		Blobs:   scmv1connect.NewBlobServiceClient(h.Client(), h.URL),
		Refs:    scmv1connect.NewRefServiceClient(h.Client(), h.URL),
		Imports: scmv1connect.NewImportServiceClient(h.Client(), h.URL),
	}
	return s
}

func invalid(format string, args ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, args...))
}

func (s *server) GetInfo(context.Context, *connect.Request[scmv1.GetInfoRequest]) (*connect.Response[scmv1.GetInfoResponse], error) {
	return connect.NewResponse(&scmv1.GetInfoResponse{MaxBlobSize: testMaxBlobSize}), nil
}

func (s *server) FindMissingBlobs(_ context.Context, req *connect.Request[scmv1.FindMissingBlobsRequest]) (*connect.Response[scmv1.FindMissingBlobsResponse], error) {
	if len(req.Msg.Ids) > maxItems {
		return nil, invalid("too many IDs")
	}
	resp := &scmv1.FindMissingBlobsResponse{}
	for _, id := range req.Msg.Ids {
		if !s.blobs[id] {
			resp.MissingIds = append(resp.MissingIds, id)
		}
	}
	return connect.NewResponse(resp), nil
}

func (s *server) store(content []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := object.Sum(object.KindBlob, content).String()
	if s.blobs[id] {
		return "", invalid("blob %s was uploaded twice", id)
	}
	s.blobs[id] = true
	return id, nil
}

func (s *server) UploadBlobs(_ context.Context, req *connect.Request[scmv1.UploadBlobsRequest]) (*connect.Response[scmv1.UploadBlobsResponse], error) {
	if s.failPut {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("disk full"))
	}
	resp := &scmv1.UploadBlobsResponse{}
	for _, content := range req.Msg.Contents {
		if len(content) > 1<<20 {
			return nil, invalid("blob is too large to upload with others")
		}
		id, err := s.store(content)
		if err != nil {
			return nil, err
		}
		resp.Ids = append(resp.Ids, id)
	}
	return connect.NewResponse(resp), nil
}

func (s *server) UploadBlob(_ context.Context, stream *connect.ClientStream[scmv1.UploadBlobRequest]) (*connect.Response[scmv1.UploadBlobResponse], error) {
	var first *scmv1.UploadBlobRequest
	var content bytes.Buffer
	for stream.Receive() {
		if first == nil {
			first = stream.Msg()
		}
		if len(stream.Msg().Data) > 1<<20 {
			return nil, invalid("piece is too large")
		}
		content.Write(stream.Msg().Data)
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	id, err := s.store(content.Bytes())
	if err != nil {
		return nil, err
	}
	if id != first.Id || int64(content.Len()) != first.Size {
		return nil, invalid("content does not match its ID or size")
	}
	return connect.NewResponse(&scmv1.UploadBlobResponse{}), nil
}

func (s *server) FindImportedCommits(_ context.Context, req *connect.Request[scmv1.FindImportedCommitsRequest]) (*connect.Response[scmv1.FindImportedCommitsResponse], error) {
	if len(req.Msg.GitCommits) > maxItems {
		return nil, invalid("too many commits")
	}
	resp := &scmv1.FindImportedCommitsResponse{}
	for _, c := range req.Msg.GitCommits {
		if s.commits[c] != nil {
			resp.Commits = append(resp.Commits, &scmv1.ImportedCommit{GitCommit: c, ChangesetId: "cs-" + c})
		}
	}
	return connect.NewResponse(resp), nil
}

func (s *server) ImportCommits(_ context.Context, req *connect.Request[scmv1.ImportCommitsRequest]) (*connect.Response[scmv1.ImportCommitsResponse], error) {
	resp := &scmv1.ImportCommitsResponse{}
	for _, c := range req.Msg.Commits {
		if s.failAfter > 0 && len(s.commits) == s.failAfter {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("server went away"))
		}
		if err := s.importCommit(c); err != nil {
			return nil, err
		}
		resp.Commits = append(resp.Commits, &scmv1.ImportedCommit{GitCommit: c.GitCommit, ChangesetId: "cs-" + c.GitCommit})
	}
	return connect.NewResponse(resp), nil
}

func (s *server) importCommit(c *scmv1.GitCommit) error {
	if s.commits[c.GitCommit] != nil {
		return invalid("commit %s was sent twice", c.GitCommit)
	}
	files := make(map[string]file)
	for i, p := range c.ParentGitCommits {
		if s.commits[p] == nil {
			return invalid("parent %s is unknown", p)
		}
		if i == 0 {
			maps.Copy(files, s.files[p])
		}
	}
	for _, ch := range c.Changes {
		before, existed := files[ch.Path]
		after := file{ch.Mode, ch.BlobId}
		switch {
		case ch.Deleted && !existed:
			return invalid("%q is deleted but does not exist", ch.Path)
		case ch.Deleted:
			delete(files, ch.Path)
		case !s.blobs[ch.BlobId]:
			return invalid("%q names a missing blob", ch.Path)
		case before == after:
			return invalid("%q did not change", ch.Path)
		default:
			files[ch.Path] = after
		}
	}
	for path := range files {
		for i, r := range path {
			if _, ok := files[path[:i]]; ok && r == '/' {
				return invalid("%q is inside a file", path)
			}
		}
	}
	s.commits[c.GitCommit], s.files[c.GitCommit] = c, files
	return nil
}

func (s *server) GetRef(_ context.Context, req *connect.Request[scmv1.GetRefRequest]) (*connect.Response[scmv1.GetRefResponse], error) {
	commit, ok := s.refs[req.Msg.Name]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such ref"))
	}
	return connect.NewResponse(&scmv1.GetRefResponse{Ref: &scmv1.Ref{Name: req.Msg.Name, ChangesetId: "cs-" + commit}}), nil
}

func (s *server) FinishImport(_ context.Context, req *connect.Request[scmv1.FinishImportRequest]) (*connect.Response[scmv1.FinishImportResponse], error) {
	head := req.Msg.HeadGitCommit
	if s.commits[head] == nil || strings.HasPrefix(req.Msg.Branch, "refs/") {
		return nil, invalid("bad head or branch")
	}
	if req.Msg.UpdateMain && !s.landed {
		s.refs["main"] = head
	}
	s.refs["git/"+req.Msg.Branch] = head
	return connect.NewResponse(&scmv1.FinishImportResponse{
		GitRef:      &scmv1.Ref{Name: "git/" + req.Msg.Branch, ChangesetId: "cs-" + head},
		MainUpdated: !s.landed && s.refs["main"] == head,
	}), nil
}
