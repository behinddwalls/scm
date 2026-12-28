package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/object"
)

// fakeServer stands in for the real server until there is one to test with. It
// keeps one repository, "project", in memory, and accepts the token "secret".
type fakeServer struct {
	scmv1connect.UnimplementedServerServiceHandler
	scmv1connect.UnimplementedBlobServiceHandler
	scmv1connect.UnimplementedFileServiceHandler
	scmv1connect.UnimplementedChangesetServiceHandler
	scmv1connect.UnimplementedRefServiceHandler
	scmv1connect.UnimplementedImportServiceHandler

	mu         sync.Mutex
	blobs      map[string][]byte
	trees      map[string]*scmv1.Tree
	changesets map[string]*fakeChangeset
	refs       map[string]string // changeset by ref
	landed     map[string]string // new head by request ID
	copyOf     map[string]string // the original of a rebased changeset
	imported   map[string]string // changeset by git commit

	failWith connect.Code // if set, the next change to a ref gets this for a reply
}

type fakeChangeset struct {
	parent  string
	message string
	changes []*scmv1.Change
	files   map[string]*scmv1.Change // all of them, by path
}

func startServer(t *testing.T) (*fakeServer, string) {
	f := &fakeServer{
		blobs:      make(map[string][]byte),
		trees:      make(map[string]*scmv1.Tree),
		changesets: make(map[string]*fakeChangeset),
		refs:       make(map[string]string),
		landed:     make(map[string]string),
		copyOf:     make(map[string]string),
		imported:   make(map[string]string),
	}
	mux := http.NewServeMux()
	mux.Handle(scmv1connect.NewServerServiceHandler(f))
	mux.Handle(scmv1connect.NewBlobServiceHandler(f))
	mux.Handle(scmv1connect.NewFileServiceHandler(f))
	mux.Handle(scmv1connect.NewChangesetServiceHandler(f))
	mux.Handle(scmv1connect.NewRefServiceHandler(f))
	mux.Handle(scmv1connect.NewImportServiceHandler(f))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"code":"unauthenticated","message":"unknown token"}`)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// loseReply makes the next change to a ref look like a failure to the client,
// though it takes effect.
func (f *fakeServer) loseReply(as connect.Code) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failWith = as
}

// messages returns those of the changesets on main, newest first.
func (f *fakeServer) messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for id := f.refs["main"]; id != ""; id = f.changesets[id].parent {
		all = append(all, f.changesets[id].message)
	}
	return all
}

func (f *fakeServer) GetInfo(context.Context, *connect.Request[scmv1.GetInfoRequest]) (*connect.Response[scmv1.GetInfoResponse], error) {
	return connect.NewResponse(&scmv1.GetInfoResponse{MaxBlobSize: 100 << 20, UserName: "Ada", UserEmail: "ada@example.com"}), nil
}

func (f *fakeServer) FindMissingBlobs(_ context.Context, r *connect.Request[scmv1.FindMissingBlobsRequest]) (*connect.Response[scmv1.FindMissingBlobsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &scmv1.FindMissingBlobsResponse{}
	for _, id := range r.Msg.Ids {
		if _, ok := f.blobs[id]; !ok {
			resp.MissingIds = append(resp.MissingIds, id)
		}
	}
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) UploadBlobs(_ context.Context, r *connect.Request[scmv1.UploadBlobsRequest]) (*connect.Response[scmv1.UploadBlobsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range r.Msg.Contents {
		f.blobs[object.Sum(object.KindBlob, b).String()] = b
	}
	return connect.NewResponse(&scmv1.UploadBlobsResponse{}), nil
}

func (f *fakeServer) DownloadBlobs(_ context.Context, r *connect.Request[scmv1.DownloadBlobsRequest], s *connect.ServerStream[scmv1.DownloadBlobsResponse]) error {
	for i, id := range r.Msg.Ids {
		f.mu.Lock()
		b, ok := f.blobs[id]
		f.mu.Unlock()
		if !ok {
			return connect.NewError(connect.CodeNotFound, errors.New("no such blob"))
		}
		if err := s.Send(&scmv1.DownloadBlobsResponse{Index: int32(i), Size: int64(len(b)), Data: b, Last: true}); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeServer) GetTrees(_ context.Context, r *connect.Request[scmv1.GetTreesRequest]) (*connect.Response[scmv1.GetTreesResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &scmv1.GetTreesResponse{}
	for _, id := range r.Msg.Ids {
		resp.Trees = append(resp.Trees, f.trees[id])
	}
	return connect.NewResponse(resp), nil
}

// tree stores the tree of a folder, whose path ends in a slash unless it is
// the top one, and returns its ID.
func (f *fakeServer) tree(files map[string]*scmv1.Change, folder string) string {
	entries := make(map[string]*scmv1.TreeEntry)
	for path, file := range files {
		rest, ok := strings.CutPrefix(path, folder)
		if !ok {
			continue
		}
		name, _, isFolder := strings.Cut(rest, "/")
		switch {
		case !isFolder:
			entries[name] = &scmv1.TreeEntry{Name: name, Mode: file.Mode, Id: file.BlobId}
		case entries[name] == nil:
			entries[name] = &scmv1.TreeEntry{Name: name, Mode: scmv1.Mode_MODE_DIRECTORY, Id: f.tree(files, folder+name+"/")}
		}
	}
	t := &scmv1.Tree{}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		t.Entries = append(t.Entries, entries[name])
	}
	t.Id = object.Sum(object.KindTree, []byte(fmt.Sprint(t.Entries))).String()
	f.trees[t.Id] = t
	return t.Id
}

func (f *fakeServer) addChangeset(parent string, changes []*scmv1.Change, message string) string {
	files := make(map[string]*scmv1.Change)
	if parent != "" {
		maps.Copy(files, f.changesets[parent].files)
	}
	for _, c := range changes {
		if c.Deleted {
			delete(files, c.Path)
		} else {
			files[c.Path] = c
		}
	}
	id := object.Sum(object.KindChangeset, fmt.Append(nil, len(f.changesets))).String()
	f.changesets[id] = &fakeChangeset{parent: parent, message: message, changes: changes, files: files}
	return id
}

func (f *fakeServer) changeset(id string) *scmv1.Changeset {
	c := f.changesets[id]
	return &scmv1.Changeset{
		Id: id, TreeId: f.tree(c.files, ""), Changes: c.changes, Message: c.message,
		Author: &scmv1.Signature{Name: "Ada", Email: "ada@example.com", UnixSeconds: 1e9, OffsetMinutes: 120},
	}
}

// resolve finds the changeset that a ref or an ID stands for.
func (f *fakeServer) resolve(revision string) (string, error) {
	if id, ok := f.refs[revision]; ok {
		return id, nil
	}
	if _, ok := f.changesets[revision]; ok {
		return revision, nil
	}
	return "", connect.NewError(connect.CodeNotFound, fmt.Errorf("there is no revision %q", revision))
}

func (f *fakeServer) CreateChangeset(_ context.Context, r *connect.Request[scmv1.CreateChangesetRequest]) (*connect.Response[scmv1.CreateChangesetResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.addChangeset(r.Msg.BaseId, r.Msg.Changes, r.Msg.Message)
	return connect.NewResponse(&scmv1.CreateChangesetResponse{Changeset: f.changeset(id)}), nil
}

func (f *fakeServer) GetChangeset(_ context.Context, r *connect.Request[scmv1.GetChangesetRequest]) (*connect.Response[scmv1.GetChangesetResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.resolve(r.Msg.Revision)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.GetChangesetResponse{Changeset: f.changeset(id)}), nil
}

// ListHistory returns two changesets at a time, so that callers meet a second
// page.
func (f *fakeServer) ListHistory(_ context.Context, r *connect.Request[scmv1.ListHistoryRequest]) (*connect.Response[scmv1.ListHistoryResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.Msg.PageToken
	if id == "" {
		var err error
		if id, err = f.resolve(r.Msg.Revision); err != nil {
			return nil, err
		}
	}
	resp := &scmv1.ListHistoryResponse{}
	for ; id != "" && len(resp.Changesets) < min(2, int(r.Msg.PageSize)); id = f.changesets[id].parent {
		resp.Changesets = append(resp.Changesets, f.changeset(id))
	}
	resp.NextPageToken = id
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) ReadFile(_ context.Context, r *connect.Request[scmv1.ReadFileRequest], s *connect.ServerStream[scmv1.ReadFileResponse]) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.resolve(r.Msg.Revision)
	if err != nil {
		return err
	}
	file, ok := f.changesets[id].files[r.Msg.Path]
	if !ok {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("there is no file %q", r.Msg.Path))
	}
	b := f.blobs[file.BlobId]
	return s.Send(&scmv1.ReadFileResponse{BlobId: file.BlobId, Size: int64(len(b)), Data: b})
}

func (f *fakeServer) GetRef(_ context.Context, r *connect.Request[scmv1.GetRefRequest]) (*connect.Response[scmv1.GetRefResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.refs[r.Msg.Name]
	if !ok || r.Msg.Repo != "project" {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such ref"))
	}
	return connect.NewResponse(&scmv1.GetRefResponse{Ref: &scmv1.Ref{Name: r.Msg.Name, ChangesetId: id}}), nil
}

func (f *fakeServer) ListRefs(_ context.Context, r *connect.Request[scmv1.ListRefsRequest]) (*connect.Response[scmv1.ListRefsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &scmv1.ListRefsResponse{}
	if r.Msg.Repo == "project" {
		for _, name := range slices.Sorted(maps.Keys(f.refs)) {
			resp.Refs = append(resp.Refs, &scmv1.Ref{Name: name, ChangesetId: f.refs[name]})
		}
	}
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) CreateRef(_ context.Context, r *connect.Request[scmv1.CreateRefRequest]) (*connect.Response[scmv1.CreateRefResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.refs[r.Msg.Name]; ok {
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("the ref exists"))
	}
	f.refs[r.Msg.Name] = r.Msg.ChangesetId
	return reply(f, &scmv1.CreateRefResponse{})
}

func (f *fakeServer) Land(_ context.Context, r *connect.Request[scmv1.LandRequest]) (*connect.Response[scmv1.LandResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	head, done := f.landed[r.Msg.RequestId]
	if !done {
		var conflicts []string
		var err error
		head, conflicts, err = f.rebase(r.Msg.ChangesetId, f.refs[r.Msg.Ref])
		if err != nil {
			return nil, err
		}
		if conflicts != nil {
			return connect.NewResponse(&scmv1.LandResponse{Result: &scmv1.LandResponse_Conflict{
				Conflict: &scmv1.LandConflict{Paths: conflicts},
			}}), nil
		}
		f.refs[r.Msg.Ref], f.landed[r.Msg.RequestId] = head, head
	}
	return reply(f, &scmv1.LandResponse{Result: &scmv1.LandResponse_Landed{Landed: &scmv1.Landed{ChangesetId: head}}})
}

// rebase puts a changeset, and those before it that head lacks, on top of head.
// It returns the new head, or the paths that both sides changed.
func (f *fakeServer) rebase(id, head string) (newHead string, conflicts []string, err error) {
	has := make(map[string]bool)
	for h := head; h != ""; h = f.changesets[h].parent {
		has[h] = true
		if original, ok := f.copyOf[h]; ok {
			has[original] = true
		}
	}
	var missing []string // newest first
	base := id
	for ; !has[base]; base = f.changesets[base].parent {
		if base == "" {
			return "", nil, connect.NewError(connect.CodeInvalidArgument, errors.New("they share no history"))
		}
		missing = append(missing, base)
	}
	if base == head {
		return id, nil, nil
	}
	for _, id := range slices.Backward(missing) {
		c := f.changesets[id]
		for _, change := range c.changes {
			if f.changesets[c.parent].files[change.Path].GetBlobId() != f.changesets[head].files[change.Path].GetBlobId() {
				conflicts = append(conflicts, change.Path)
			}
		}
		if conflicts != nil {
			return "", conflicts, nil
		}
		head = f.addChangeset(head, c.changes, c.message)
		f.copyOf[head] = id
	}
	return head, nil, nil
}

func reply[T any](f *fakeServer, msg *T) (*connect.Response[T], error) {
	if code := f.failWith; code != 0 {
		f.failWith = 0
		return nil, connect.NewError(code, errors.New("the reply was lost"))
	}
	return connect.NewResponse(msg), nil
}
