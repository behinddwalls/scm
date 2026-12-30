package controller

import (
	"context"
	"io"
	"iter"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
)

const (
	pieceSize = 256 << 10 // how much content one piece carries
	// smallBlob is the largest blob that Read reads ahead, and readAhead how
	// many. Together they bound the memory of one call.
	smallBlob = 1 << 20
	readAhead = 32
)

// BlobController stores and returns the contents of files.
type BlobController struct{ *shared }

// FindMissing returns those of the IDs that are not stored.
func (c *BlobController) FindMissing(ctx context.Context, repo string, ids []object.ID) ([]object.ID, error) {
	r, err := c.open(repo)
	if err != nil {
		return nil, err
	}
	if err := entity.ValidateCount(len(ids)); err != nil {
		return nil, err
	}
	return r.objects.MissingBlobs(ctx, ids)
}

// PutAll stores small blobs held in memory, and returns their IDs.
func (c *BlobController) PutAll(ctx context.Context, repo string, contents [][]byte) ([]object.ID, error) {
	r, err := c.open(repo)
	if err != nil {
		return nil, err
	}
	for _, content := range contents {
		if err := c.checkSize(int64(len(content))); err != nil {
			return nil, err
		}
	}
	return r.objects.PutBlobs(ctx, contents)
}

// Put stores one blob of any size. Nothing becomes visible unless the content has
// the given ID and size. If reading the content fails, Put returns that very error,
// so that the caller can recognize it.
func (c *BlobController) Put(ctx context.Context, repo string, id object.ID, size int64, content io.Reader) error {
	r, err := c.open(repo)
	if err != nil {
		return err
	}
	if err := c.checkSize(size); err != nil {
		return err
	}
	return r.objects.PutBlob(ctx, id, size, content)
}

func (c *BlobController) checkSize(size int64) error {
	if size < 0 || size > c.maxBlobSize {
		return entity.Invalidf("file of %d bytes is over the limit of %d", size, c.maxBlobSize)
	}
	return nil
}

// Read returns the content of blobs in the order asked for, piece by piece. A
// small blob is one piece. After an error, nothing follows.
func (c *BlobController) Read(ctx context.Context, repo string, ids []object.ID) iter.Seq2[entity.BlobPiece, error] {
	return func(yield func(entity.BlobPiece, error) bool) {
		if err := c.read(ctx, repo, ids, yield); err != nil {
			yield(entity.BlobPiece{}, err)
		}
	}
}

// read returns an error unless yield asked to stop.
func (c *BlobController) read(ctx context.Context, repo string, ids []object.ID, yield func(entity.BlobPiece, error) bool) error {
	r, err := c.open(repo)
	if err != nil {
		return err
	}
	if err := entity.ValidateCount(len(ids)); err != nil {
		return err
	}

	// Blobs are read a few ahead of the one being returned, so that many small
	// ones do not each wait for the store.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan chan early, readAhead)
	go func() {
		defer close(queue)
		for _, id := range ids {
			next := make(chan early, 1)
			select {
			case queue <- next:
			case <-ctx.Done():
				return
			}
			go func() { next <- r.readEarly(ctx, id) }()
		}
	}()
	for i, id := range ids {
		next, ok := <-queue
		if !ok {
			return ctx.Err()
		}
		blob := <-next
		if blob.err != nil {
			return blob.err
		}
		give := func(p entity.Piece) bool { return yield(entity.BlobPiece{Index: i, Piece: p}, nil) }
		if blob.size <= smallBlob {
			if !give(entity.Piece{Size: blob.size, Data: blob.content, First: true, Last: true}) {
				return nil
			}
			continue
		}
		size, content, err := r.objects.OpenBlob(ctx, id)
		if err != nil {
			return err
		}
		if more, err := pieces(size, content, give); err != nil || !more {
			return err
		}
	}
	return nil
}

// early is a blob that was read before its turn. Only a small one has its content.
type early struct {
	size    int64
	content []byte
	err     error
}

// readEarly reads a small blob. It only looks up the size of a large one,
// because a store may drop a connection that waits for its turn.
func (r *repo) readEarly(ctx context.Context, id object.ID) early {
	size, rc, err := r.objects.OpenBlob(ctx, id)
	if err != nil {
		return early{err: err}
	}
	defer rc.Close()
	if size > smallBlob {
		return early{size: size}
	}
	content, err := io.ReadAll(rc)
	return early{size: size, content: content, err: err}
}

// pieces gives content of a known size away in pieces, and closes it. The last
// piece comes only after the content has proved to be undamaged. more is false if
// give asked to stop.
func pieces(size int64, content io.ReadCloser, give func(entity.Piece) bool) (more bool, err error) {
	defer content.Close()
	buf := make([]byte, min(size, pieceSize))
	left := size
	for first := true; ; first = false {
		data := buf[:min(left, pieceSize)]
		if _, err := io.ReadFull(content, data); err != nil {
			return false, err
		}
		left -= int64(len(data))
		if left == 0 {
			// Reading to the end is what checks the content.
			if _, err := io.Copy(io.Discard, content); err != nil {
				return false, err
			}
		}
		if !give(entity.Piece{Size: size, Data: data, First: first, Last: left == 0}) {
			return false, nil
		}
		if left == 0 {
			return true, nil
		}
	}
}
