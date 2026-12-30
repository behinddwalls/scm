package objectstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
)

// MissingBlobs returns those of the IDs that are not stored.
func (o *Objects) MissingBlobs(ctx context.Context, ids []object.ID) ([]object.ID, error) {
	missing := make([]bool, len(ids))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(Parallel)
	for i, id := range ids {
		g.Go(func() error {
			_, err := o.repo.Blobs.Stat(ctx, key(object.KindBlob, id))
			if errors.Is(err, blobstore.ErrNotFound) {
				missing[i] = true
				return nil
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var out []object.ID
	for i, id := range ids {
		if missing[i] {
			out = append(out, id)
		}
	}
	return out, nil
}

// PutBlobs stores small blobs held in memory.
func (o *Objects) PutBlobs(ctx context.Context, contents [][]byte) ([]object.ID, error) {
	ids := make([]object.ID, len(contents))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(Parallel)
	for i, content := range contents {
		g.Go(func() error {
			ids[i] = object.Sum(object.KindBlob, content)
			stored := pack(content)
			return o.repo.Blobs.Put(ctx, key(object.KindBlob, ids[i]), bytes.NewReader(stored))
		})
	}
	return ids, g.Wait()
}

// PutBlob stores one blob of any size. Nothing becomes visible unless the
// content has the ID and size that the caller gave. If reading the content fails,
// it returns that very error.
func (o *Objects) PutBlob(ctx context.Context, id object.ID, size int64, content io.Reader) error {
	stored, w := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := packStream(w, id, size, content)
		packed <- err         // first, so that it is there once the store fails because of it
		w.CloseWithError(err) // nil ends the blob
	}()
	err := o.repo.Blobs.Put(ctx, key(object.KindBlob, id), stored)
	select {
	case packErr := <-packed:
		// If the content is to blame, say so in our own words, because the store may
		// have put its address around them.
		var bad *contentError
		if errors.As(packErr, &bad) {
			return bad.err
		}
	default:
		// The store failed, or it already has the blob and did not read it. Closing
		// the pipe stops the goroutine, which must not use content after this
		// returns. What it says no longer matters.
		stored.Close()
		<-packed
	}
	return err
}

// contentError wraps an error about the content that a caller passed in.
type contentError struct{ err error }

func (e *contentError) Error() string { return e.err.Error() }
func (e *contentError) Unwrap() error { return e.err }

// callersReader marks the errors of the content that a caller passed in.
type callersReader struct{ io.Reader }

func (r callersReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		err = &contentError{err}
	}
	return n, err
}

// packStream writes a blob in its stored form. It fails at the end if the
// content does not have the given ID and size.
func packStream(w io.Writer, id object.ID, size int64, content io.Reader) error {
	if _, err := w.Write(packHeader(size)); err != nil {
		return err
	}
	z, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	hasher := object.NewHasher(object.KindBlob)
	n, err := io.Copy(io.MultiWriter(z, hasher), io.LimitReader(callersReader{content}, size+1))
	if err := errors.Join(err, z.Close()); err != nil {
		return err
	}
	if n != size {
		return &contentError{entity.Invalidf("file is not the %d bytes it was said to be", size)}
	}
	if got := hasher.ID(); got != id {
		return &contentError{entity.Invalidf("file has ID %s, not %s", got, id)}
	}
	return nil
}

// OpenBlob returns a blob's size and content. Reading fails at the latest at the
// end if the content turns out to be damaged.
func (o *Objects) OpenBlob(ctx context.Context, id object.ID) (int64, io.ReadCloser, error) {
	rc, err := o.repo.Blobs.Get(ctx, key(object.KindBlob, id))
	if errors.Is(err, blobstore.ErrNotFound) {
		return 0, nil, fmt.Errorf("file content %s: %w", id, entity.ErrNotFound)
	}
	if err != nil {
		return 0, nil, err
	}
	return openStored(id, rc)
}

// openStored returns the size and content of a blob that is stored in rc.
func openStored(id object.ID, rc io.ReadCloser) (size int64, content io.ReadCloser, err error) {
	b := &blobReader{id: id, stored: &storedReader{ReadCloser: rc}, hasher: object.NewHasher(object.KindBlob)}
	if b.left, err = readHeader(b.stored); err == nil {
		b.z, err = zstd.NewReader(b.stored, zstd.WithDecoderConcurrency(1))
	}
	if err != nil {
		return 0, nil, errors.Join(b.explain(err), rc.Close())
	}
	return b.left, b, nil
}

// storedReader reads a blob as it is stored, and remembers how that failed.
type storedReader struct {
	io.ReadCloser
	err error // other than io.EOF
}

func (s *storedReader) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

func (s *storedReader) ReadByte() (byte, error) {
	var p [1]byte
	_, err := io.ReadFull(s, p[:])
	return p[0], err
}

type blobReader struct {
	id     object.ID
	stored *storedReader
	z      *zstd.Decoder
	hasher *object.Hasher
	left   int64
}

func (b *blobReader) Read(p []byte) (int, error) {
	n, err := b.z.Read(p)
	b.hasher.Write(p[:n])
	b.left -= int64(n)
	switch {
	case err == io.EOF && (b.left != 0 || b.hasher.ID() != b.id):
		err = entity.Damagedf("file content %s has other content", b.id)
	case err != nil && err != io.EOF:
		err = b.explain(err)
	}
	return n, err
}

// explain tells whether reading failed because of the store, which may work
// again later, or because of what is stored.
func (b *blobReader) explain(err error) error {
	if b.stored.err != nil {
		return fmt.Errorf("read file content %s: %w", b.id, b.stored.err)
	}
	return entity.Damagedf("file content %s: %v", b.id, err)
}

func (b *blobReader) Close() error {
	b.z.Close()
	return b.stored.Close()
}
