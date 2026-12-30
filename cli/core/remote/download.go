package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/platform/base/object"
)

// File is one file of a changeset.
type File struct {
	Mode object.Mode
	ID   object.ID
}

// maxEntries is how many files and folders a tree may have in all. It is far
// above any real repository, and stops a hostile tree that contains itself.
var maxEntries = 2_000_000

// ListFiles returns every file below a tree, by path. Its paths are valid as
// far as object.ValidatePath can tell.
//
// If hasFolder is not nil, only folders for which it returns true are read, so
// it must also accept the parents of any folder that it accepts.
func (c *Client) ListFiles(ctx context.Context, repo string, tree object.ID, hasFolder func(path string) bool) (map[string]File, error) {
	type dir struct {
		path string
		id   string
	}
	files := make(map[string]File)
	level := []dir{{id: tree.String()}}
	entries := 0
	for len(level) > 0 {
		// Many folders can be the same tree, which is fetched once.
		var ids []string
		for _, d := range level {
			ids = append(ids, d.id)
		}
		slices.Sort(ids)
		trees, err := c.trees(ctx, repo, slices.Compact(ids))
		if err != nil {
			return nil, err
		}
		var next []dir
		for _, d := range level {
			if entries += len(trees[d.id].Entries); entries > maxEntries {
				return nil, fmt.Errorf("the repository has more than %d files and folders", maxEntries)
			}
			for _, e := range trees[d.id].Entries {
				if err := object.ValidateName(e.Name); err != nil {
					return nil, err
				}
				path := e.Name
				if d.path != "" {
					path = d.path + "/" + e.Name
				}
				if err := object.ValidatePath(path); err != nil {
					return nil, err
				}
				switch e.Mode {
				case scmv1.Mode_MODE_DIRECTORY:
					if hasFolder == nil || hasFolder(path) {
						next = append(next, dir{path: path, id: e.Id})
					}
					continue
				case scmv1.Mode_MODE_FILE, scmv1.Mode_MODE_EXECUTABLE, scmv1.Mode_MODE_SYMLINK:
				default:
					return nil, fmt.Errorf("%s has mode %d, which this version of scm does not know", path, e.Mode)
				}
				id, err := object.ParseID(e.Id)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", path, err)
				}
				files[path] = File{Mode: object.Mode(e.Mode), ID: id}
			}
		}
		level = next
	}
	return files, nil
}

func (c *Client) trees(ctx context.Context, repo string, ids []string) (map[string]*scmv1.Tree, error) {
	trees := make(map[string]*scmv1.Tree, len(ids))
	for len(ids) > 0 {
		batch := ids[:min(len(ids), maxIDs)]
		resp, err := c.Files.GetTrees(ctx, connect.NewRequest(&scmv1.GetTreesRequest{Repo: repo, Ids: batch}))
		if err != nil {
			return nil, err
		}
		got := resp.Msg.Trees // may be fewer than asked for
		if len(got) == 0 || len(got) > len(batch) {
			return nil, fmt.Errorf("the server sent %d folders for %d", len(got), len(batch))
		}
		for i, t := range got {
			if t.Id != batch[i] {
				return nil, fmt.Errorf("the server sent folder %s for %s", t.Id, batch[i])
			}
			trees[t.Id] = t
		}
		ids = ids[len(got):]
	}
	return trees, nil
}

const (
	maxDownloads  = 8   // requests at once
	downloadBatch = 200 // blobs in one request
)

// Download fetches blobs and passes each to write. Several calls to write run
// at once, in no particular order.
//
// A write function must read until io.EOF. Content that does not match its ID
// gives an error in place of io.EOF, so until then it can't be trusted.
func (c *Client) Download(ctx context.Context, repo string, ids []object.ID, write func(id object.ID, content io.Reader) error) error {
	batches := slices.Collect(slices.Chunk(ids, downloadBatch))
	return inParallel(ctx, maxDownloads, batches, func(ctx context.Context, batch []object.ID) error {
		return c.downloadBatch(ctx, repo, batch, write)
	})
}

func (c *Client) downloadBatch(ctx context.Context, repo string, ids []object.ID, write func(object.ID, io.Reader) error) error {
	req := &scmv1.DownloadBlobsRequest{Repo: repo}
	for _, id := range ids {
		req.Ids = append(req.Ids, id.String())
	}
	stream, err := c.Blobs.DownloadBlobs(ctx, connect.NewRequest(req))
	if err != nil {
		return err
	}
	defer stream.Close()
	for i, id := range ids {
		r := &blobReader{stream: stream, index: int32(i), id: id, hasher: object.NewHasher(object.KindBlob)}
		if err := write(id, r); err != nil {
			return err
		}
		if !r.verified {
			return errors.New("a blob was not read to its end")
		}
	}
	return nil
}

// blobReader reads one blob out of a stream that carries several.
type blobReader struct {
	stream *connect.ServerStreamForClient[scmv1.DownloadBlobsResponse]
	index  int32
	id     object.ID
	hasher *object.Hasher

	data     []byte // received but not read yet
	last     bool   // there is nothing more to receive
	verified bool   // everything was read, and it matches the ID
}

func (r *blobReader) Read(p []byte) (int, error) {
	for len(r.data) == 0 {
		if r.last {
			if r.hasher.ID() != r.id {
				return 0, fmt.Errorf("the server sent the wrong content for %s", r.id)
			}
			r.verified = true
			return 0, io.EOF
		}
		if !r.stream.Receive() {
			if err := r.stream.Err(); err != nil {
				return 0, err
			}
			return 0, io.ErrUnexpectedEOF
		}
		msg := r.stream.Msg()
		if msg.Index != r.index {
			return 0, fmt.Errorf("the server sent blob %d in place of %d", msg.Index, r.index)
		}
		r.data, r.last = msg.Data, msg.Last
		r.hasher.Write(r.data)
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// CopyFile writes a file of a revision to out. If it returns an error, out may
// have received part of the file, or wrong content.
func (c *Client) CopyFile(ctx context.Context, repo, revision, path string, out io.Writer) error {
	stream, err := c.Files.ReadFile(ctx, connect.NewRequest(&scmv1.ReadFileRequest{Repo: repo, Revision: revision, Path: path}))
	if err != nil {
		return err
	}
	defer stream.Close()
	var id string // on the first message only
	hasher := object.NewHasher(object.KindBlob)
	for first := true; stream.Receive(); first = false {
		msg := stream.Msg()
		if first {
			id = msg.BlobId
		}
		hasher.Write(msg.Data)
		if _, err := out.Write(msg.Data); err != nil {
			return err
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	if hasher.ID().String() != id {
		return fmt.Errorf("the server sent the wrong content for %s", path)
	}
	return nil
}
