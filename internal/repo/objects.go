package repo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/object"
)

// parallel bounds how many storage calls one request makes at a time.
const parallel = 32

// maxMetaSize bounds a tree, changeset or other record read into memory.
const maxMetaSize = 256 << 20

func objectKey(kind object.Kind, id object.ID) string {
	text := id.String()
	digits := text[len("sha256-"):]
	return string(kind) + "/" + digits[:2] + "/" + text
}

// A stored object is a format byte, the uncompressed size as a varint, and the
// content compressed with zstd.
const formatZstd = 1

var (
	encoder, _ = zstd.NewWriter(nil)
	decoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxMetaSize))
)

func packHeader(size int64) []byte {
	return binary.AppendUvarint([]byte{formatZstd}, uint64(size))
}

func pack(content []byte) []byte {
	return encoder.EncodeAll(content, packHeader(int64(len(content))))
}

func unpack(stored []byte) ([]byte, error) {
	r := bytes.NewReader(stored)
	size, err := readHeader(r)
	if err != nil {
		return nil, err
	}
	if size > maxMetaSize {
		return nil, fmt.Errorf("stored object of %d bytes is too large to load", size)
	}
	content, err := decoder.DecodeAll(stored[len(stored)-r.Len():], make([]byte, 0, size))
	if err == nil && int64(len(content)) != size {
		err = errors.New("stored object has the wrong size")
	}
	return content, err
}

func readHeader(r io.ByteReader) (size int64, err error) {
	format, err := r.ReadByte()
	if err != nil {
		return 0, fmt.Errorf("read stored object: %w", err)
	}
	if format != formatZstd {
		return 0, fmt.Errorf("stored object has unknown format %d", format)
	}
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return 0, fmt.Errorf("read stored object: %w", err)
	}
	if int64(n) < 0 {
		return 0, errors.New("stored object has a malformed size")
	}
	return int64(n), nil
}

// session reads and writes the small objects of one request. Writes run in the
// background, so a request that makes many objects does not wait for each. The
// request can read them back at once, but nothing may point at them until
// flush has returned without an error.
type session struct {
	repo *Repo

	mu sync.Mutex
	// trees holds decoded trees, because changes to many files of a directory
	// look at the same few trees over and over.
	trees map[object.ID]object.Tree
	// The rest is for writing, and pending is nil in a session that only reads.
	pending map[string][]byte
	group   *errgroup.Group
	ctx     context.Context
}

// reader returns a session that is only read from.
func (r *Repo) reader() *session { return &session{repo: r, trees: map[object.ID]object.Tree{}} }

func (r *Repo) writer(ctx context.Context) *session {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(parallel)
	s := r.reader()
	s.pending, s.group, s.ctx = map[string][]byte{}, group, ctx
	return s
}

func (s *session) cacheKey(key string) string { return s.repo.name + "/" + key }

// load reads a record. Its content must not be changed.
func (s *session) load(ctx context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	content, ok := s.pending[key]
	s.mu.Unlock()
	if ok {
		return content, nil
	}
	if content, ok := s.repo.service.cache.get(s.cacheKey(key)); ok {
		return content, nil
	}
	rc, err := s.repo.blobs.Get(ctx, key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	stored, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	if content, err = unpack(stored); err != nil {
		return nil, damagedf("%s: %v", key, err)
	}
	s.repo.service.cache.add(s.cacheKey(key), content)
	return content, nil
}

// save starts writing a record. Any error comes from flush.
func (s *session) save(key string, content []byte) {
	if _, ok := s.repo.service.cache.get(s.cacheKey(key)); ok {
		return // the cache only holds what is stored
	}
	s.mu.Lock()
	_, ok := s.pending[key]
	s.pending[key] = content
	s.mu.Unlock()
	if ok {
		return
	}
	s.group.Go(func() error {
		stored := pack(content)
		return s.repo.blobs.Put(s.ctx, key, bytes.NewReader(stored))
	})
}

// flush waits for every write. The session can't be used for writing after it.
func (s *session) flush() error {
	if err := s.group.Wait(); err != nil {
		return err
	}
	for key, content := range maps.All(s.pending) {
		s.repo.service.cache.add(s.cacheKey(key), content)
	}
	return nil
}

// requested checks a tree or changeset whose ID came from the client. All other
// IDs come from something stored, so if there is no such object, that is the
// client's mistake only here, and damage everywhere else.
func (s *session) requested(ctx context.Context, kind object.Kind, id object.ID) error {
	_, err := s.load(ctx, objectKey(kind, id))
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%s %s: %w", kind, id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	_, err = s.loadObject(ctx, kind, id) // which has it in the cache by now
	return err
}

func (s *session) loadObject(ctx context.Context, kind object.Kind, id object.ID) ([]byte, error) {
	content, err := s.load(ctx, objectKey(kind, id))
	if errors.Is(err, ErrNotFound) {
		return nil, damagedf("%s %s is missing", kind, id)
	}
	if err != nil {
		return nil, err
	}
	if object.Sum(kind, content) != id {
		return nil, damagedf("%s %s has other content", kind, id)
	}
	return content, nil
}

// tree reads a directory. Its entries must not be changed.
func (s *session) tree(ctx context.Context, id object.ID) (object.Tree, error) {
	s.mu.Lock()
	t, ok := s.trees[id]
	s.mu.Unlock()
	if ok {
		return t, nil
	}
	content, err := s.loadObject(ctx, object.KindTree, id)
	if err != nil {
		return object.Tree{}, err
	}
	if t, err = object.DecodeTree(content); err != nil {
		return object.Tree{}, damagedf("tree %s: %v", id, err)
	}
	s.mu.Lock()
	s.trees[id] = t
	s.mu.Unlock()
	return t, nil
}

func (s *session) changeset(ctx context.Context, id object.ID) (object.Changeset, error) {
	content, err := s.loadObject(ctx, object.KindChangeset, id)
	if err != nil {
		return object.Changeset{}, err
	}
	c, err := object.DecodeChangeset(content)
	if err != nil {
		return object.Changeset{}, damagedf("changeset %s: %v", id, err)
	}
	return c, nil
}

func (s *session) saveTree(t object.Tree) (object.ID, error) {
	id, content, err := t.Encode()
	if err != nil {
		return object.ID{}, err
	}
	s.save(objectKey(object.KindTree, id), content)
	return id, nil
}

// saveChangeset writes a changeset and the record of its ancestry.
func (s *session) saveChangeset(ctx context.Context, c object.Changeset) (object.ID, error) {
	id, content, err := c.Encode()
	if err != nil {
		return object.ID{}, invalid(err)
	}
	if err := s.saveAncestry(ctx, id, c.Parents); err != nil {
		return object.ID{}, err
	}
	s.save(objectKey(object.KindChangeset, id), content)
	return id, nil
}

// MissingBlobs returns those of the IDs that are not stored.
func (r *Repo) MissingBlobs(ctx context.Context, ids []object.ID) ([]object.ID, error) {
	missing := make([]bool, len(ids))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for i, id := range ids {
		g.Go(func() error {
			_, err := r.blobs.Stat(ctx, objectKey(object.KindBlob, id))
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
func (r *Repo) PutBlobs(ctx context.Context, contents [][]byte) ([]object.ID, error) {
	for _, content := range contents {
		if max := r.service.options.MaxBlobSize; int64(len(content)) > max {
			return nil, invalidf("file of %d bytes is over the limit of %d", len(content), max)
		}
	}
	ids := make([]object.ID, len(contents))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for i, content := range contents {
		g.Go(func() error {
			ids[i] = object.Sum(object.KindBlob, content)
			stored := pack(content)
			return r.blobs.Put(ctx, objectKey(object.KindBlob, ids[i]), bytes.NewReader(stored))
		})
	}
	return ids, g.Wait()
}

// PutBlob stores one blob of any size. Nothing becomes visible unless the
// content has the ID and size that the caller gave.
func (r *Repo) PutBlob(ctx context.Context, id object.ID, size int64, content io.Reader) error {
	if size < 0 || size > r.service.options.MaxBlobSize {
		return invalidf("file of %d bytes is over the limit of %d", size, r.service.options.MaxBlobSize)
	}
	stored, w := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.CloseWithError(packStream(w, id, size, content)) // nil ends the blob
	}()
	err := r.blobs.Put(ctx, objectKey(object.KindBlob, id), stored)
	// The store does not read a blob that it already has. Closing the pipe
	// stops the goroutine, which must not use content after this returns.
	stored.Close()
	<-done
	return err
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
	n, err := io.Copy(io.MultiWriter(z, hasher), io.LimitReader(content, size+1))
	if err := errors.Join(err, z.Close()); err != nil {
		return err
	}
	if n != size {
		return invalidf("file is not the %d bytes it was said to be", size)
	}
	if got := hasher.ID(); got != id {
		return invalidf("file has ID %s, not %s", got, id)
	}
	return nil
}

// OpenBlob returns a blob's size and content. Reading fails at the latest at the
// end if the content turns out to be damaged.
func (r *Repo) OpenBlob(ctx context.Context, id object.ID) (int64, io.ReadCloser, error) {
	rc, err := r.blobs.Get(ctx, objectKey(object.KindBlob, id))
	if errors.Is(err, blobstore.ErrNotFound) {
		return 0, nil, fmt.Errorf("file content %s: %w", id, ErrNotFound)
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
		err = damagedf("file content %s has other content", b.id)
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
	return damagedf("file content %s: %v", b.id, err)
}

func (b *blobReader) Close() error {
	b.z.Close()
	return b.stored.Close()
}
