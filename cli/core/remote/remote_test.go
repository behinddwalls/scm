package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/behinddwalls/scm/platform/base/object"
)

const testMaxBlob = 5 << 20

// fakeServer keeps blobs and trees in memory, and counts requests.
type fakeServer struct {
	scmv1connect.UnimplementedServerServiceHandler
	scmv1connect.UnimplementedBlobServiceHandler
	scmv1connect.UnimplementedFileServiceHandler

	mu       sync.Mutex
	blobs    map[string][]byte
	trees    map[string]*scmv1.Tree
	calls    map[string]int
	truncate bool                                 // end downloads early
	files    map[string][]*scmv1.ReadFileResponse // what ReadFile sends, by path
}

func (f *fakeServer) count(call string) func() {
	f.mu.Lock()
	f.calls[call]++
	return f.mu.Unlock
}

func (f *fakeServer) GetInfo(context.Context, *connect.Request[scmv1.GetInfoRequest]) (*connect.Response[scmv1.GetInfoResponse], error) {
	return connect.NewResponse(&scmv1.GetInfoResponse{MaxBlobSize: testMaxBlob}), nil
}

func (f *fakeServer) FindMissingBlobs(_ context.Context, req *connect.Request[scmv1.FindMissingBlobsRequest]) (*connect.Response[scmv1.FindMissingBlobsResponse], error) {
	defer f.count("find")()
	if len(req.Msg.Ids) > 1000 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("too many IDs"))
	}
	resp := &scmv1.FindMissingBlobsResponse{}
	for _, id := range req.Msg.Ids {
		if _, ok := f.blobs[id]; !ok {
			resp.MissingIds = append(resp.MissingIds, id)
		}
	}
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) UploadBlobs(_ context.Context, req *connect.Request[scmv1.UploadBlobsRequest]) (*connect.Response[scmv1.UploadBlobsResponse], error) {
	defer f.count("small")()
	for _, b := range req.Msg.Contents {
		f.blobs[object.Sum(object.KindBlob, b).String()] = b
	}
	return connect.NewResponse(&scmv1.UploadBlobsResponse{}), nil
}

func (f *fakeServer) UploadBlob(_ context.Context, stream *connect.ClientStream[scmv1.UploadBlobRequest]) (*connect.Response[scmv1.UploadBlobResponse], error) {
	var id string
	var content []byte
	for first := true; stream.Receive(); first = false {
		if first {
			id = stream.Msg().Id
		}
		content = append(content, stream.Msg().Data...)
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if object.Sum(object.KindBlob, content).String() != id {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("wrong content"))
	}
	defer f.count("large")()
	f.blobs[id] = content
	return connect.NewResponse(&scmv1.UploadBlobResponse{}), nil
}

func (f *fakeServer) DownloadBlobs(_ context.Context, req *connect.Request[scmv1.DownloadBlobsRequest], stream *connect.ServerStream[scmv1.DownloadBlobsResponse]) error {
	for i, id := range req.Msg.Ids {
		f.mu.Lock()
		content, ok := f.blobs[id]
		truncate := f.truncate
		f.mu.Unlock()
		if !ok {
			return connect.NewError(connect.CodeNotFound, fmt.Errorf("no blob %s", id))
		}
		if truncate && i == 1 {
			return nil
		}
		half := len(content) / 2
		for _, m := range []*scmv1.DownloadBlobsResponse{
			{Index: int32(i), Size: int64(len(content)), Data: content[:half]},
			{Index: int32(i), Data: content[half:], Last: true},
		} {
			if err := stream.Send(m); err != nil {
				return err
			}
		}
	}
	return nil
}

// GetTrees sends at most two trees, as a server may.
func (f *fakeServer) GetTrees(_ context.Context, req *connect.Request[scmv1.GetTreesRequest]) (*connect.Response[scmv1.GetTreesResponse], error) {
	defer f.count("trees")()
	resp := &scmv1.GetTreesResponse{}
	for _, id := range req.Msg.Ids[:min(2, len(req.Msg.Ids))] {
		resp.Trees = append(resp.Trees, f.trees[id])
	}
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) ReadFile(_ context.Context, req *connect.Request[scmv1.ReadFileRequest], stream *connect.ServerStream[scmv1.ReadFileResponse]) error {
	defer f.count("file")()
	for _, m := range f.files[req.Msg.Path] {
		if err := stream.Send(m); err != nil {
			return err
		}
	}
	return nil
}

func start(t *testing.T) (*fakeServer, *Client) {
	t.Helper()
	f := &fakeServer{blobs: map[string][]byte{}, trees: map[string]*scmv1.Tree{}, calls: map[string]int{}}
	mux := http.NewServeMux()
	mux.Handle(scmv1connect.NewServerServiceHandler(f))
	mux.Handle(scmv1connect.NewBlobServiceHandler(f))
	mux.Handle(scmv1connect.NewFileServiceHandler(f))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, New(srv.Client(), srv.URL, "secret")
}

func blob(name, content string) Blob {
	return Blob{
		ID:   object.Sum(object.KindBlob, []byte(content)),
		Size: int64(len(content)),
		Name: name,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil },
	}
}

func TestTokenIsNeeded(t *testing.T) {
	_, c := start(t)
	if _, err := c.GetInfo(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.Server = scmv1connect.NewServerServiceClient(http.DefaultClient, "http://127.0.0.1:1")
	if _, err := c.GetInfo(t.Context()); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("a server that is down gave %v, want unavailable", err)
	}
}

func TestUpload(t *testing.T) {
	f, c := start(t)
	var blobs []Blob
	for i := range 2500 {
		blobs = append(blobs, blob(fmt.Sprint(i), fmt.Sprint("content ", i)))
	}
	blobs = append(blobs,
		blob("empty", ""),
		blob("same", "content 1"),
		blob("limit", strings.Repeat("a", smallBlob)),
		blob("large", strings.Repeat("b", smallBlob+1)),
		blob("larger", strings.Repeat("c", 3*smallBlob)),
	)
	if err := c.Upload(t.Context(), "r", blobs); err != nil {
		t.Fatal(err)
	}
	if len(f.blobs) != len(blobs)-1 {
		t.Errorf("the server has %d blobs, want %d", len(f.blobs), len(blobs)-1)
	}
	if want := (map[string]int{"find": 3, "small": 3, "large": 2}); !maps.Equal(f.calls, want) {
		t.Errorf("requests were %v, want %v", f.calls, want)
	}

	// A second time, nothing is even opened.
	for i := range blobs {
		blobs[i].Open = func() (io.ReadCloser, error) { return nil, errors.New("opened") }
	}
	if err := c.Upload(t.Context(), "r", blobs); err != nil {
		t.Error(err)
	}
}

func TestUploadNoticesChanges(t *testing.T) {
	for _, size := range []int{10, 3 * smallBlob} {
		for _, now := range []int{size - 1, size + 1, size + smallBlob} {
			f, c := start(t)
			b := blob("name", strings.Repeat("a", size))
			b.Open = blob("", strings.Repeat("a", now)).Open
			err := c.Upload(t.Context(), "r", []Blob{b})
			if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "name") {
				t.Errorf("%d bytes that became %d: %v, want ErrChanged with the name", size, now, err)
			}
			if len(f.blobs) != 0 {
				t.Error("a changed file was stored")
			}
		}
	}
}

func TestUploadErrors(t *testing.T) {
	_, c := start(t)
	broken := errors.New("disk on fire")
	small, large := blob("small", "x"), blob("large", strings.Repeat("a", 2*smallBlob))
	small.Open = func() (io.ReadCloser, error) { return nil, broken }
	large.Open = func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(bytes.NewReader(make([]byte, smallBlob)), errReader{broken})), nil
	}
	for _, b := range []Blob{small, large} {
		if err := c.Upload(t.Context(), "r", []Blob{b}); !errors.Is(err, broken) {
			t.Errorf("%s: %v, want the error from reading", b.Name, err)
		}
	}
	huge := blob("huge", strings.Repeat("a", testMaxBlob+1))
	if err := c.Upload(t.Context(), "r", []Blob{huge}); err == nil || !strings.Contains(err.Error(), "huge") {
		t.Errorf("a file over the limit: %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestDownload(t *testing.T) {
	f, c := start(t)
	want := map[object.ID]string{}
	for i := range 1000 {
		content := strings.Repeat("x", i)
		id := object.Sum(object.KindBlob, []byte(content))
		want[id], f.blobs[id.String()] = content, []byte(content)
	}
	ids := slices.Collect(maps.Keys(want))
	got := map[object.ID]string{}
	var mu sync.Mutex
	read := func(id object.ID, r io.Reader) error {
		b, err := io.ReadAll(r)
		mu.Lock()
		defer mu.Unlock()
		got[id] = string(b)
		return err
	}
	if err := c.Download(t.Context(), "r", ids, read); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Error("the downloaded contents differ")
	}

	broken := errors.New("disk full")
	if err := c.Download(t.Context(), "r", ids, func(object.ID, io.Reader) error { return broken }); !errors.Is(err, broken) {
		t.Errorf("Download = %v, want the error from writing", err)
	}
	f.mu.Lock()
	f.truncate = true
	f.mu.Unlock()
	if err := c.Download(t.Context(), "r", ids, read); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a download cut short gave %v", err)
	}
}

func TestDownloadChecksContent(t *testing.T) {
	f, c := start(t)
	right := object.Sum(object.KindBlob, []byte("right"))
	f.blobs[right.String()] = []byte("wrong")
	readAll := func(_ object.ID, r io.Reader) error {
		_, err := io.ReadAll(r)
		return err
	}
	if err := c.Download(t.Context(), "r", []object.ID{right}, readAll); err == nil {
		t.Error("the wrong content was accepted")
	}

	content := []byte(strings.Repeat("x", 100))
	id := object.Sum(object.KindBlob, content)
	f.blobs[id.String()] = content
	for _, n := range []int64{0, 20, 60, 100} { // the server sends 50 bytes at a time
		err := c.Download(t.Context(), "r", []object.ID{id}, func(_ object.ID, r io.Reader) error {
			_, err := io.CopyN(io.Discard, r, n)
			return err
		})
		if err == nil {
			t.Errorf("a function that read %d of 100 bytes and no EOF was accepted", n)
		}
	}
}

func TestCopyFile(t *testing.T) {
	f, c := start(t)
	id := object.Sum(object.KindBlob, []byte("content")).String()
	f.files = map[string][]*scmv1.ReadFileResponse{
		"good":      {{BlobId: id, Data: []byte("con")}, {Data: []byte("tent")}},
		"empty":     {{BlobId: object.Sum(object.KindBlob, nil).String()}},
		"truncated": {{BlobId: id, Data: []byte("con")}},
		"wrong":     {{BlobId: id, Data: []byte("CONTENT")}},
		"nothing":   nil,
	}
	for path, want := range map[string]string{"good": "content", "empty": ""} {
		var out bytes.Buffer
		if err := c.CopyFile(t.Context(), "r", "main", path, &out); err != nil || out.String() != want {
			t.Errorf("CopyFile(%s) wrote %q, %v; want %q", path, out.String(), err, want)
		}
	}
	for _, path := range []string{"truncated", "wrong", "nothing"} {
		if err := c.CopyFile(t.Context(), "r", "main", path, io.Discard); err == nil {
			t.Errorf("CopyFile(%s) reports no error", path)
		}
	}
}

func TestListFiles(t *testing.T) {
	f, c := start(t)
	id := object.Sum(object.KindBlob, nil)
	tree := func(name string, entries ...*scmv1.TreeEntry) string {
		tid := object.Sum(object.KindTree, []byte(name)).String()
		f.trees[tid] = &scmv1.Tree{Id: tid, Entries: entries}
		return tid
	}
	file := func(name string, mode scmv1.Mode) *scmv1.TreeEntry {
		return &scmv1.TreeEntry{Name: name, Mode: mode, Id: id.String()}
	}
	dir := func(name, tid string) *scmv1.TreeEntry {
		return &scmv1.TreeEntry{Name: name, Mode: scmv1.Mode_MODE_DIRECTORY, Id: tid}
	}
	parse := func(s string) object.ID {
		tid, err := object.ParseID(s)
		if err != nil {
			t.Fatal(err)
		}
		return tid
	}

	leaf := tree("leaf", file("x", scmv1.Mode_MODE_EXECUTABLE))
	mid := tree("mid", dir("l1", leaf), dir("l2", leaf))
	root := tree("root", file("a", scmv1.Mode_MODE_FILE), dir("m", mid), dir("n", leaf), dir("o", tree("empty")))
	got, err := c.ListFiles(t.Context(), "r", parse(root), nil)
	want := map[string]File{
		"a":      {object.ModeFile, id},
		"m/l1/x": {object.ModeExecutable, id},
		"m/l2/x": {object.ModeExecutable, id},
		"n/x":    {object.ModeExecutable, id},
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("ListFiles = %v, %v; want %v", got, err, want)
	}

	got, err = c.ListFiles(t.Context(), "r", parse(root), func(p string) bool { return p == "m" || p == "m/l2" })
	want = map[string]File{"a": {object.ModeFile, id}, "m/l2/x": {object.ModeExecutable, id}}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("ListFiles of some folders = %v, %v; want %v", got, err, want)
	}

	// A server could send a tree that contains itself, or names that climb.
	defer func(n int) { maxEntries = n }(maxEntries)
	maxEntries = 1000
	for name, entry := range map[string]*scmv1.TreeEntry{
		"deep":         dir(strings.Repeat("d", 250), object.Sum(object.KindTree, []byte("deep")).String()),
		"climb":        file("..", scmv1.Mode_MODE_FILE),
		"slash":        file("a/b", scmv1.Mode_MODE_FILE),
		"no mode":      file("a", scmv1.Mode_MODE_UNSPECIFIED),
		"unknown mode": file("a", 9),
	} {
		if files, err := c.ListFiles(t.Context(), "r", parse(tree(name, entry)), nil); err == nil {
			t.Errorf("a hostile tree (%s) was accepted: %v", name, files)
		}
	}
	wide := object.Sum(object.KindTree, []byte("wide")).String()
	if files, err := c.ListFiles(t.Context(), "r", parse(tree("wide", dir("a", wide), dir("b", wide))), nil); err == nil {
		t.Errorf("a tree that contains itself twice was accepted: %v", files)
	}
}
