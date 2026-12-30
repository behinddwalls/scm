package handler_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/example/scm-server/handler/handlertest"
	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

type blobFactory func(blobstore.Config) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c) }

type refFactory func(refstore.Config) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c) }

// options returns a server's options with one token for each level of access.
func options(t *testing.T) handlertest.Options {
	t.Helper()
	o := handlertest.NewOptions(t)
	var err error
	o.Handler.Auth, err = auth.New([]auth.Token{
		{SHA256: auth.Hash("reader"), Name: "Rea", Access: auth.Read, Repos: []string{"demo"}},
		{SHA256: auth.Hash("writer"), Name: "Wri", Email: "wri@example.com", Access: auth.Write, Repos: []string{"demo"}},
		{SHA256: auth.Hash("nothing"), Name: "Non", Repos: []string{auth.AllRepos}},
		{SHA256: auth.Hash("importer"), Name: "Imp", Access: auth.Import, Repos: []string{auth.AllRepos}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// client calls a server with one token.
type client struct {
	scmv1connect.ServerServiceClient
	scmv1connect.BlobServiceClient
	scmv1connect.ChangesetServiceClient
	scmv1connect.FileServiceClient
	scmv1connect.RefServiceClient
	scmv1connect.ImportServiceClient
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b != "" {
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

func connectTo(url, token string) client {
	h := &http.Client{Transport: bearer(token)}
	return client{
		scmv1connect.NewServerServiceClient(h, url),
		scmv1connect.NewBlobServiceClient(h, url),
		scmv1connect.NewChangesetServiceClient(h, url),
		scmv1connect.NewFileServiceClient(h, url),
		scmv1connect.NewRefServiceClient(h, url),
		scmv1connect.NewImportServiceClient(h, url),
	}
}

func blobID(content []byte) string { return object.Sum(object.KindBlob, content).String() }

func file(path string, content []byte) *scmv1.Change {
	return &scmv1.Change{Path: path, Mode: scmv1.Mode_MODE_FILE, BlobId: blobID(content)}
}

// TestWorkflow does what a client does: upload, commit, land and read back.
func TestWorkflow(t *testing.T) {
	ctx := t.Context()
	url := handlertest.Start(t, options(t))
	c, reader := connectTo(url, "writer"), connectTo(url, "reader")

	info, err := reader.GetInfo(ctx, connect.NewRequest(&scmv1.GetInfoRequest{}))
	if err != nil || info.Msg.UserName != "Rea" || info.Msg.Version != "test" || info.Msg.MaxBlobSize != 16<<20 {
		t.Fatalf("GetInfo returned %v, %v", info, err)
	}

	small, large := []byte("hello\n"), make([]byte, 3<<20+1)
	for i := range large {
		large[i] = byte(rand.Int())
	}
	ids := []string{blobID(small), blobID(large), blobID(nil)}
	if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{small, {}}})); err != nil {
		t.Fatal(err)
	}
	missing, err := c.FindMissingBlobs(ctx, connect.NewRequest(&scmv1.FindMissingBlobsRequest{Repo: "demo", Ids: ids}))
	if err != nil || !slices.Equal(missing.Msg.MissingIds, ids[1:2]) {
		t.Fatalf("FindMissingBlobs returned %v, %v", missing, err)
	}
	if err := upload(ctx, c, ids[1], int64(len(large)), large[:len(large)-1]); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("uploading too little gave %v", err)
	}
	if err := upload(ctx, c, ids[1], int64(len(large)), large); err != nil {
		t.Fatal(err)
	}

	created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{
		Repo: "demo", Message: "first", Labels: map[string]string{"k": "v"},
		Changes: []*scmv1.Change{file("small", small), file("dir/large", large), file("dir/empty", nil)},
	}))
	if err != nil {
		t.Fatal(err)
	}
	first := created.Msg.Changeset
	if a := first.Author; a.Name != "Wri" || a.Email != "wri@example.com" || a.UnixSeconds == 0 || len(first.Changes) != 3 || first.Labels["k"] != "v" {
		t.Errorf("created %v", first)
	}
	if _, err := c.CreateRef(ctx, connect.NewRequest(&scmv1.CreateRefRequest{Repo: "demo", Name: "main", ChangesetId: first.Id})); err != nil {
		t.Fatal(err)
	}

	// Two changes on the same base. The second is rebased, and the third is in
	// conflict with it.
	land := func(path, requestID string) *scmv1.LandResponse {
		t.Helper()
		created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{Repo: "demo", BaseId: first.Id, Message: requestID, Changes: []*scmv1.Change{file(path, small)}}))
		if err != nil {
			t.Fatal(err)
		}
		landed, err := c.Land(ctx, connect.NewRequest(&scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: created.Msg.Changeset.Id, RequestId: requestID}))
		if err != nil {
			t.Fatal(err)
		}
		return landed.Msg
	}
	land("two", "r2")
	third := land("dir/empty", "r3").GetLanded()
	if third == nil || third.Ref.Version != 3 || third.Ref.ChangesetId != third.ChangesetId {
		t.Fatalf("Land returned %v", third)
	}
	if conflict := land("dir/large", "r4"); conflict.GetLanded() == nil {
		t.Errorf("a change to another file gave %v", conflict)
	}
	created, err = c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{Repo: "demo", BaseId: first.Id, Changes: []*scmv1.Change{{Path: "dir/empty", Deleted: true}}}))
	if err != nil {
		t.Fatal(err)
	}
	late := &scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: created.Msg.Changeset.Id, RequestId: "r5"}
	conflicted, err := c.Land(ctx, connect.NewRequest(late))
	if err != nil || !slices.Equal(conflicted.Msg.GetConflict().GetPaths(), []string{"dir/empty"}) {
		t.Errorf("Land returned %v, %v, want a conflict", conflicted, err)
	}
	late.ExpectedHeadId = first.Id
	moved, err := c.Land(ctx, connect.NewRequest(late))
	if err != nil || moved.Msg.GetHeadMoved().GetHeadId() == "" {
		t.Errorf("Land returned %v, %v, want head_moved", moved, err)
	}

	// Read everything back with the token that can only read.
	ref, err := reader.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: "demo", Name: "main"}))
	if err != nil {
		t.Fatal(err)
	}
	head := ref.Msg.Ref.ChangesetId
	refs, err := reader.ListRefs(ctx, connect.NewRequest(&scmv1.ListRefsRequest{Repo: "demo"}))
	if err != nil || len(refs.Msg.Refs) != 1 || refs.Msg.Refs[0].ChangesetId != head {
		t.Errorf("ListRefs returned %v, %v", refs, err)
	}
	got, err := reader.GetChangeset(ctx, connect.NewRequest(&scmv1.GetChangesetRequest{Repo: "demo", Revision: "main"}))
	if err != nil || got.Msg.Changeset.Id != head {
		t.Fatalf("GetChangeset returned %v, %v", got, err)
	}
	var messages []string
	for token := ""; ; {
		page, err := reader.ListHistory(ctx, connect.NewRequest(&scmv1.ListHistoryRequest{Repo: "demo", Revision: "main", PageSize: 3, PageToken: token}))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Msg.Changesets {
			messages = append(messages, c.Message)
		}
		if token = page.Msg.NextPageToken; token == "" {
			break
		}
	}
	if want := []string{"r4", "r3", "r2", "first"}; !slices.Equal(messages, want) {
		t.Errorf("history is %q, want %q", messages, want)
	}

	root, err := reader.GetTrees(ctx, connect.NewRequest(&scmv1.GetTreesRequest{Repo: "demo", Ids: []string{first.TreeId, got.Msg.Changeset.TreeId}}))
	if err != nil || len(root.Msg.Trees) != 2 || len(root.Msg.Trees[0].Entries) != 2 || len(root.Msg.Trees[1].Entries) != 3 {
		t.Errorf("GetTrees returned %v, %v", root, err)
	}
	dir, err := reader.ListDirectory(ctx, connect.NewRequest(&scmv1.ListDirectoryRequest{Repo: "demo", Revision: first.Id, Path: "dir"}))
	if err != nil || len(dir.Msg.Tree.Entries) != 2 || dir.Msg.ChangesetId != first.Id {
		t.Errorf("ListDirectory returned %v, %v", dir, err)
	}
	for path, want := range map[string][]byte{"small": small, "dir/large": large, "dir/empty": {}} {
		if got, err := readFile(ctx, reader, first.Id, path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("ReadFile(%s) returned %d bytes, %v, want %d", path, len(got), err, len(want))
		}
	}
	contents, err := download(ctx, reader, append(ids, ids[0]))
	if err != nil || len(contents) != 4 || !bytes.Equal(contents[0], small) || !bytes.Equal(contents[1], large) || len(contents[2]) != 0 || !bytes.Equal(contents[3], small) {
		t.Errorf("DownloadBlobs returned %d blobs, %v", len(contents), err)
	}
	if contents, err := download(ctx, reader, []string{ids[0], blobID([]byte("nothing")), ids[1]}); connect.CodeOf(err) != connect.CodeNotFound || len(contents) != 1 {
		t.Errorf("DownloadBlobs with a missing blob returned %d blobs, %v", len(contents), err)
	}
}

func upload(ctx context.Context, c client, id string, size int64, content []byte) error {
	stream := c.UploadBlob(ctx)
	msg := &scmv1.UploadBlobRequest{Repo: "demo", Id: id, Size: size}
	for {
		n := min(len(content), 1<<20)
		msg.Data, content = content[:n], content[n:]
		if err := stream.Send(msg); err != nil {
			break // the answer has the reason
		}
		if len(content) == 0 {
			break
		}
		msg = &scmv1.UploadBlobRequest{}
	}
	_, err := stream.CloseAndReceive()
	return err
}

func readFile(ctx context.Context, c client, revision, path string) ([]byte, error) {
	stream, err := c.ReadFile(ctx, connect.NewRequest(&scmv1.ReadFileRequest{Repo: "demo", Revision: revision, Path: path}))
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var out []byte
	size := int64(-1)
	for stream.Receive() {
		if size < 0 {
			size = stream.Msg().Size
		}
		out = append(out, stream.Msg().Data...)
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if size != int64(len(out)) {
		return nil, fmt.Errorf("the size was given as %d, but %d bytes came", size, len(out))
	}
	return out, nil
}

// download returns the blobs that arrived whole.
func download(ctx context.Context, c client, ids []string) (contents [][]byte, err error) {
	stream, err := c.DownloadBlobs(ctx, connect.NewRequest(&scmv1.DownloadBlobsRequest{Repo: "demo", Ids: ids}))
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var current []byte
	for stream.Receive() {
		msg := stream.Msg()
		if int(msg.Index) != len(contents) {
			return contents, fmt.Errorf("a piece of blob %d came while expecting blob %d", msg.Index, len(contents))
		}
		current = append(current, msg.Data...)
		if msg.Last {
			contents, current = append(contents, current), nil
		}
	}
	return contents, stream.Err()
}

func TestImport(t *testing.T) {
	ctx := t.Context()
	c := connectTo(handlertest.Start(t, options(t)), "importer")
	if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{[]byte("x")}})); err != nil {
		t.Fatal(err)
	}
	when := &scmv1.Signature{Name: "Grace", Email: "grace@example.com", UnixSeconds: 1e9, OffsetMinutes: -300}
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	commits := []*scmv1.GitCommit{
		{GitCommit: one, Author: when, Committer: when, Message: "one", Changes: []*scmv1.Change{file("a", []byte("x"))}},
		{GitCommit: two, ParentGitCommits: []string{one}, Author: when, Committer: when, Message: "two", Changes: []*scmv1.Change{{Path: "never-there", Deleted: true}}},
	}
	imported, err := c.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{Repo: "demo", Commits: commits}))
	if err != nil || len(imported.Msg.Commits) != 2 {
		t.Fatalf("ImportCommits returned %v, %v", imported, err)
	}
	found, err := c.FindImportedCommits(ctx, connect.NewRequest(&scmv1.FindImportedCommitsRequest{Repo: "demo", GitCommits: []string{strings.Repeat("3", 40), two}}))
	if err != nil || len(found.Msg.Commits) != 1 || found.Msg.Commits[0].ChangesetId != imported.Msg.Commits[1].ChangesetId {
		t.Errorf("FindImportedCommits returned %v, %v", found, err)
	}
	finish := &scmv1.FinishImportRequest{Repo: "demo", Branch: "trunk", HeadGitCommit: two}
	done, err := c.FinishImport(ctx, connect.NewRequest(finish))
	if err != nil || done.Msg.GitRef.Name != "git/trunk" || done.Msg.Main != nil || done.Msg.MainUpdated {
		t.Errorf("FinishImport returned %v, %v", done, err)
	}
	finish.UpdateMain = true
	done, err = c.FinishImport(ctx, connect.NewRequest(finish))
	if err != nil || done.Msg.Main.GetChangesetId() != imported.Msg.Commits[1].ChangesetId || !done.Msg.MainUpdated {
		t.Errorf("FinishImport returned %v, %v", done, err)
	}
	got, err := c.GetChangeset(ctx, connect.NewRequest(&scmv1.GetChangesetRequest{Repo: "demo", Revision: "main"}))
	if err != nil || got.Msg.Changeset.Author.OffsetMinutes != -300 || got.Msg.Changeset.Labels["git-commit"] != two || len(got.Msg.Changeset.Changes) != 0 {
		t.Errorf("GetChangeset returned %v, %v", got, err)
	}
}

// TestFileHistory reads the history of a file that changed only at the start of
// a long history, while the ref moves.
func TestFileHistory(t *testing.T) {
	ctx := t.Context()
	url := handlertest.Start(t, options(t))
	c, reader := connectTo(url, "importer"), connectTo(url, "reader")
	contents := [][]byte{[]byte("0"), []byte("1")}
	if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: contents})); err != nil {
		t.Fatal(err)
	}
	commits := []*scmv1.GitCommit{
		{GitCommit: fmt.Sprintf("%040x", 0), Message: "add", Changes: []*scmv1.Change{file("rare", contents[0]), file("busy", contents[0])}},
		{GitCommit: fmt.Sprintf("%040x", 1), Message: "delete", Changes: []*scmv1.Change{{Path: "rare", Deleted: true}, file("busy", contents[1])}},
	}
	for i := 2; i < 1000; i++ {
		commits = append(commits, &scmv1.GitCommit{GitCommit: fmt.Sprintf("%040x", i), Changes: []*scmv1.Change{file("busy", contents[i%2])}})
	}
	for i, commit := range commits[1:] {
		commit.ParentGitCommits = []string{commits[i].GitCommit}
	}
	if _, err := c.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{Repo: "demo", Commits: commits})); err != nil {
		t.Fatal(err)
	}
	finished, err := c.FinishImport(ctx, connect.NewRequest(&scmv1.FinishImportRequest{Repo: "demo", Branch: "trunk", HeadGitCommit: commits[999].GitCommit, UpdateMain: true}))
	if err != nil {
		t.Fatal(err)
	}

	req := &scmv1.ListFileHistoryRequest{Repo: "demo", Revision: "main", Path: "rare", PageSize: 10}
	page, err := reader.ListFileHistory(ctx, connect.NewRequest(req))
	if err != nil || len(page.Msg.Changesets) != 0 || page.Msg.NextPageToken == "" {
		t.Fatalf("the first page is %v, %v, want no changesets and a token", page, err)
	}

	created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{
		Repo: "demo", BaseId: finished.Msg.Main.ChangesetId, Message: "add again", Changes: []*scmv1.Change{file("rare", contents[1])},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Land(ctx, connect.NewRequest(&scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: created.Msg.Changeset.Id, RequestId: "r"})); err != nil {
		t.Fatal(err)
	}
	read := func(token string) (messages []string) {
		t.Helper()
		for {
			req.PageToken = token
			page, err := reader.ListFileHistory(ctx, connect.NewRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range page.Msg.Changesets {
				if len(c.Changes) != 0 {
					t.Errorf("%q comes with its changes", c.Message)
				}
				messages = append(messages, c.Message)
			}
			if token = page.Msg.NextPageToken; token == "" {
				return messages
			}
		}
	}
	if got, want := read(page.Msg.NextPageToken), []string{"delete", "add"}; !slices.Equal(got, want) {
		t.Errorf("the pages after the ref moved have %q, want %q", got, want)
	}
	if got, want := read(""), []string{"add again", "delete", "add"}; !slices.Equal(got, want) {
		t.Errorf("history is %q, want %q", got, want)
	}
	req.Path = "never"
	if got := read(""); len(got) != 0 {
		t.Errorf("the history of a file that never was is %q", got)
	}
	req.Path = ""
	if _, err := reader.ListFileHistory(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("the history of no file gave %v, want INVALID_ARGUMENT", err)
	}
}

func TestAccess(t *testing.T) {
	ctx := t.Context()
	url := handlertest.Start(t, options(t))
	read := func(c client, repo string) error {
		_, err := c.ListRefs(ctx, connect.NewRequest(&scmv1.ListRefsRequest{Repo: repo}))
		return err
	}
	write := func(c client, repo string) error {
		_, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: repo}))
		return err
	}
	importing := func(c client, repo string) error {
		_, err := c.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{Repo: repo}))
		return err
	}
	for _, tt := range []struct {
		name  string
		token string
		repo  string
		call  func(client, string) error
		want  connect.Code // zero means it works
	}{
		{"no token", "", "demo", read, connect.CodeUnauthenticated},
		{"unknown token", "guess", "demo", read, connect.CodeUnauthenticated},
		{"reader reads", "reader", "demo", read, 0},
		{"reader writes", "reader", "demo", write, connect.CodePermissionDenied},
		{"reader reads elsewhere", "reader", "other", read, connect.CodePermissionDenied},
		{"writer writes", "writer", "demo", write, 0},
		{"writer writes elsewhere", "writer", "other", write, connect.CodePermissionDenied},
		{"writer reads with a bad ID", "writer", "demo", func(c client, repo string) error {
			_, err := download(ctx, c, []string{"nonsense"})
			return err
		}, connect.CodeInvalidArgument},
		{"writer imports", "writer", "demo", importing, connect.CodePermissionDenied},
		{"importer imports anywhere", "importer", "other", importing, 0},
		{"bad repository name", "importer", "../x", read, connect.CodeInvalidArgument},
	} {
		err := tt.call(connectTo(url, tt.token), tt.repo)
		if (err != nil || tt.want != 0) && connect.CodeOf(err) != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, err, tt.want)
		}
	}
	// A streaming call without a token is refused too.
	if err := upload(ctx, connectTo(url, ""), blobID(nil), 0, nil); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("an upload without a token gave %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	ctx := t.Context()
	c := connectTo(handlertest.Start(t, options(t)), "importer")
	for name, call := range map[string]func() error{
		"malformed ID": func() error {
			_, err := c.GetTrees(ctx, connect.NewRequest(&scmv1.GetTreesRequest{Repo: "demo", Ids: []string{"sha256-1"}}))
			return err
		},
		"empty ID": func() error {
			_, err := c.CreateRef(ctx, connect.NewRequest(&scmv1.CreateRefRequest{Repo: "demo", Name: "main"}))
			return err
		},
		"too many IDs": func() error {
			_, err := c.FindMissingBlobs(ctx, connect.NewRequest(&scmv1.FindMissingBlobsRequest{Repo: "demo", Ids: make([]string, 1001)}))
			return err
		},
		"negative page size": func() error {
			_, err := c.ListRefs(ctx, connect.NewRequest(&scmv1.ListRefsRequest{Repo: "demo", PageSize: -1}))
			return err
		},
		"unknown mode": func() error {
			change := &scmv1.Change{Path: "a", Mode: 257, BlobId: blobID(nil)} // 1 if cut to a byte
			_, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{Repo: "demo", Changes: []*scmv1.Change{change}}))
			return err
		},
		"bad list prefix": func() error {
			_, err := c.ListRefs(ctx, connect.NewRequest(&scmv1.ListRefsRequest{Repo: "demo", Prefix: "\x00"}))
			return err
		},
		"empty upload": func() error {
			_, err := c.UploadBlob(ctx).CloseAndReceive()
			return err
		},
	} {
		if err := call(); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: got %v, want INVALID_ARGUMENT", name, err)
		}
	}
	// A list over the limit is refused before the handler makes room for the IDs in it,
	// so these malformed ones are not what the client hears about.
	_, err := c.GetTrees(ctx, connect.NewRequest(&scmv1.GetTreesRequest{Repo: "demo", Ids: make([]string, 1001)}))
	if err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("too many directories: got %v, want the limit", err)
	}
	commits := make([]*scmv1.GitCommit, 1001)
	commits[0] = &scmv1.GitCommit{Changes: []*scmv1.Change{{Path: "a", Mode: 257}}}
	_, err = c.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{Repo: "demo", Commits: commits}))
	if err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Errorf("too many commits: got %v, want the limit", err)
	}
	if _, err := c.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: "demo", Name: "main"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("a missing ref gave %v, want NOT_FOUND", err)
	}
}

// failingRefs is a ref store with some calls replaced by a failure.
type failingRefs struct {
	refstore.Store
	get, update error
}

func (f failingRefs) Get(ctx context.Context, name string) (refstore.Ref, error) {
	if f.get != nil {
		return refstore.Ref{}, f.get
	}
	return f.Store.Get(ctx, name)
}

func (f failingRefs) Update(ctx context.Context, ref refstore.Ref, old int64) error {
	if f.update != nil {
		return f.update
	}
	return f.Store.Update(ctx, ref, old)
}

// TestStorageFailure checks that a client is told whether to try again, and
// that only the log has the details.
func TestStorageFailure(t *testing.T) {
	down := errors.New("dial postgres://secret@db: refused")
	for name, tt := range map[string]struct {
		open    error
		refs    failingRefs
		want    connect.Code
		details string // in the log
	}{
		"opening fails": {open: down, want: connect.CodeUnavailable, details: "secret"},
		"reading fails": {refs: failingRefs{get: down}, want: connect.CodeUnavailable, details: "secret"},
		"the store times out": {
			refs: failingRefs{get: fmt.Errorf("dial postgres://secret@db: %w", context.DeadlineExceeded)},
			want: connect.CodeUnavailable, details: "secret",
		},
		"the store's error has a code of the API": {
			refs: failingRefs{get: fmt.Errorf("proxy: %w", connect.NewError(connect.CodeNotFound, down))},
			want: connect.CodeUnavailable, details: "secret",
		},
		"writing fails":         {refs: failingRefs{update: down}, want: connect.CodeUnavailable, details: "secret"},
		"others keep moving it": {refs: failingRefs{update: refstore.ErrVersionMismatch}, want: connect.CodeAborted, details: "too many changes"},
		"the log is ahead":      {refs: failingRefs{get: fmt.Errorf("version 2: %w", entity.ErrBehind)}, want: connect.CodeInternal, details: "level=ERROR"},
		"a newer server wrote":  {refs: failingRefs{get: fmt.Errorf("format 2: %w", entity.ErrUnknownFormat)}, want: connect.CodeUnimplemented, details: "level=ERROR"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var log bytes.Buffer
			o := options(t)
			o.Handler.Logger = slog.New(slog.NewTextHandler(&log, nil))
			var broken atomic.Bool
			refs := o.Controller.Refs
			o.Controller.Refs = refFactory(func(c refstore.Config) (refstore.Store, error) {
				store, err := refs.For(c)
				if !broken.Load() {
					return store, err
				}
				failing := tt.refs
				failing.Store = store
				return failing, tt.open
			})
			s := handlertest.New(t, o)
			h := httptest.NewServer(s)
			c := connectTo(h.URL, "writer")
			create := func(base string) string {
				t.Helper()
				created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{
					Repo: "demo", BaseId: base, Changes: []*scmv1.Change{file("f"+base, nil)},
				}))
				if err != nil {
					t.Fatal(err)
				}
				return created.Msg.Changeset.Id
			}
			if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{nil}})); err != nil {
				t.Fatal(err)
			}
			first := create("")
			if _, err := c.CreateRef(ctx, connect.NewRequest(&scmv1.CreateRefRequest{Repo: "demo", Name: "main", ChangesetId: first})); err != nil {
				t.Fatal(err)
			}
			second := create(first)

			broken.Store(true)
			_, err := c.Land(ctx, connect.NewRequest(&scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: second, RequestId: "r"}))
			if connect.CodeOf(err) != tt.want || strings.Contains(err.Error(), "secret") {
				t.Errorf("got %v, want %v without details", err, tt.want)
			}
			h.Close() // so that nothing writes to the log any more
			if text := log.String(); !strings.Contains(text, tt.details) || !strings.Contains(text, "repo=demo") {
				t.Errorf("the log lacks %q or the repository:\n%s", tt.details, text)
			}
		})
	}
}

// failingPut is a blob store that nothing can be written to.
type failingPut struct{ blobstore.Store }

func (failingPut) Put(context.Context, string, io.Reader) error {
	return connect.NewError(connect.CodePermissionDenied, errors.New("PUT https://secret.example.com: refused"))
}

// TestUploadFailure checks that a client hears what went wrong with its own upload,
// and not what a store said.
func TestUploadFailure(t *testing.T) {
	ctx := t.Context()
	o := options(t)
	content := []byte("hello")
	tooLarge := connectTo(handlertest.Start(t, o), "writer").UploadBlob(ctx)
	if err := tooLarge.Send(&scmv1.UploadBlobRequest{Repo: "demo", Id: blobID(content), Size: 16 << 20, Data: content}); err != nil {
		t.Fatal(err)
	}
	tooLarge.Send(&scmv1.UploadBlobRequest{Data: make([]byte, 64<<20+1)}) // the answer has the reason
	if _, err := tooLarge.CloseAndReceive(); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("a message over the limit gave %v, want RESOURCE_EXHAUSTED", err)
	}

	blobs := o.Controller.Blobs
	o.Controller.Blobs = blobFactory(func(c blobstore.Config) (blobstore.Store, error) {
		store, err := blobs.For(c)
		return failingPut{store}, err
	})
	c := connectTo(handlertest.Start(t, o), "writer")
	_, small := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{content}}))
	for name, err := range map[string]error{"one blob": upload(ctx, c, blobID(content), 5, content), "small blobs": small} {
		if connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: a store that refuses gave %v, want UNAVAILABLE without details", name, err)
		}
	}
}

// lostFiles is a blob store that has lost the content of every file.
type lostFiles struct{ blobstore.Store }

func (l lostFiles) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, "blob/") {
		return nil, blobstore.ErrNotFound
	}
	return l.Store.Get(ctx, key)
}

// TestDamagedData checks that a client is told not to try again, and that the
// log has one alert that names what is damaged.
func TestDamagedData(t *testing.T) {
	ctx := t.Context()
	var log bytes.Buffer
	o := options(t)
	o.Handler.Logger = slog.New(slog.NewTextHandler(&log, nil))
	blobs := o.Controller.Blobs
	o.Controller.Blobs = blobFactory(func(c blobstore.Config) (blobstore.Store, error) {
		store, err := blobs.For(c)
		return lostFiles{store}, err
	})
	s := handlertest.New(t, o)
	h := httptest.NewServer(s)
	c := connectTo(h.URL, "writer")
	content := []byte("hello")
	if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{content}})); err != nil {
		t.Fatal(err)
	}
	created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{Repo: "demo", Changes: []*scmv1.Change{file("a", content)}}))
	if err != nil {
		t.Fatal(err)
	}

	stream, err := c.ReadFile(ctx, connect.NewRequest(&scmv1.ReadFileRequest{Repo: "demo", Revision: created.Msg.Changeset.Id, Path: "a"}))
	if err != nil {
		t.Fatal(err)
	}
	for stream.Receive() {
	}
	if err := stream.Err(); connect.CodeOf(err) != connect.CodeDataLoss || !strings.Contains(err.Error(), "the server has damaged data") {
		t.Errorf("reading a lost file gave %v, want DATA_LOSS", err)
	}
	// Here the client may just have the wrong ID.
	if _, err := download(ctx, c, []string{blobID(content)}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("downloading by ID gave %v, want NOT_FOUND", err)
	}
	h.Close() // so that nothing writes to the log any more
	if text := log.String(); strings.Count(text, "level=ERROR") != 1 || !strings.Contains(text, blobID(content)) {
		t.Errorf("want one error that names the file in the log:\n%s", text)
	}
}

// TestRefusedTokenIsLogged checks that the operator can see it, without the
// token itself.
func TestRefusedTokenIsLogged(t *testing.T) {
	var log bytes.Buffer
	o := options(t)
	o.Handler.Logger = slog.New(slog.NewTextHandler(&log, nil))
	h := httptest.NewServer(handlertest.New(t, o))
	_, err := connectTo(h.URL, "mistyped").GetInfo(t.Context(), connect.NewRequest(&scmv1.GetInfoRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("got %v, want UNAUTHENTICATED", err)
	}
	h.Close()
	if text := log.String(); !strings.Contains(text, "msg=refused") || !strings.Contains(text, "address=127.0.0.1") || strings.Contains(text, "mistyped") {
		t.Errorf("the log is:\n%s", text)
	}
}
