// Package objectstore stores a repository's objects, reads them back and checks
// them. It also makes new trees from old ones and a list of changes, and knows
// which changeset comes before which.
package objectstore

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

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
)

// Objects reads and writes the objects of one repository.
type Objects struct {
	repo  *repository.Repository
	cache *Cache
}

// New returns the Objects of a repository. All repositories can share a cache.
func New(repo *repository.Repository, cache *Cache) *Objects {
	return &Objects{repo: repo, cache: cache}
}

// Parallel bounds how many storage calls one request makes at a time.
const Parallel = 32

// maxMetaSize bounds a tree, changeset or other record read into memory.
const maxMetaSize = 256 << 20

func key(kind object.Kind, id object.ID) string {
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

// Session reads and writes the small objects of one request. Writes run in the
// background, so a request that makes many objects does not wait for each. The
// request can read them back at once, but nothing may point at them until
// Flush has returned without an error.
type Session struct {
	objects *Objects

	mu sync.Mutex
	// trees holds decoded trees, because changes to many files of a directory
	// look at the same few trees over and over.
	trees map[object.ID]object.Tree
	// The rest is for writing, and pending is nil in a session that only reads.
	pending map[string][]byte
	group   *errgroup.Group
	ctx     context.Context
}

// Reader returns a session that is only read from.
func (o *Objects) Reader() *Session {
	return &Session{objects: o, trees: map[object.ID]object.Tree{}}
}

// Writer returns a session that is also written to.
func (o *Objects) Writer(ctx context.Context) *Session {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(Parallel)
	s := o.Reader()
	s.pending, s.group, s.ctx = map[string][]byte{}, group, ctx
	return s
}

func (s *Session) cacheKey(key string) string { return s.objects.repo.Name + "/" + key }

// Load reads a record. Its content must not be changed. If there is none, that is
// an entity.ErrNotFound, whose text names the key.
func (s *Session) Load(ctx context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	content, ok := s.pending[key]
	s.mu.Unlock()
	if ok {
		return content, nil
	}
	if content, ok := s.objects.cache.Get(s.cacheKey(key)); ok {
		return content, nil
	}
	rc, err := s.objects.repo.Blobs.Get(ctx, key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, fmt.Errorf("%s: %w", key, entity.ErrNotFound)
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
		return nil, entity.Damagedf("%s: %v", key, err)
	}
	s.objects.cache.Add(s.cacheKey(key), content)
	return content, nil
}

// Save starts writing a record. Any error comes from Flush.
func (s *Session) Save(key string, content []byte) {
	if _, ok := s.objects.cache.Get(s.cacheKey(key)); ok {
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
		return s.objects.repo.Blobs.Put(s.ctx, key, bytes.NewReader(stored))
	})
}

// Flush waits for every write. The session can't be used for writing after it.
func (s *Session) Flush() error {
	if err := s.group.Wait(); err != nil {
		return err
	}
	for key, content := range maps.All(s.pending) {
		s.objects.cache.Add(s.cacheKey(key), content)
	}
	return nil
}

// PutRecord writes one record and waits for it. Unlike Save, it always asks the
// store, and leaves the cache alone.
func (o *Objects) PutRecord(ctx context.Context, key string, content []byte) error {
	return o.repo.Blobs.Put(ctx, key, bytes.NewReader(pack(content)))
}

// Requested checks a tree or changeset whose ID came from the client. All other
// IDs come from something stored, so if there is no such object, that is the
// client's mistake only here, and damage everywhere else.
func (s *Session) Requested(ctx context.Context, kind object.Kind, id object.ID) error {
	_, err := s.Load(ctx, key(kind, id))
	if errors.Is(err, entity.ErrNotFound) {
		return fmt.Errorf("%s %s: %w", kind, id, entity.ErrNotFound)
	}
	if err != nil {
		return err
	}
	_, err = s.loadObject(ctx, kind, id) // which has it in the cache by now
	return err
}

func (s *Session) loadObject(ctx context.Context, kind object.Kind, id object.ID) ([]byte, error) {
	content, err := s.Load(ctx, key(kind, id))
	if errors.Is(err, entity.ErrNotFound) {
		return nil, entity.Damagedf("%s %s is missing", kind, id)
	}
	if err != nil {
		return nil, err
	}
	if object.Sum(kind, content) != id {
		return nil, entity.Damagedf("%s %s has other content", kind, id)
	}
	return content, nil
}

// Tree reads a directory. Its entries must not be changed.
func (s *Session) Tree(ctx context.Context, id object.ID) (object.Tree, error) {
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
		return object.Tree{}, entity.Damagedf("tree %s: %v", id, err)
	}
	s.mu.Lock()
	s.trees[id] = t
	s.mu.Unlock()
	return t, nil
}

// Changeset reads a changeset.
func (s *Session) Changeset(ctx context.Context, id object.ID) (object.Changeset, error) {
	content, err := s.loadObject(ctx, object.KindChangeset, id)
	if err != nil {
		return object.Changeset{}, err
	}
	c, err := object.DecodeChangeset(content)
	if err != nil {
		return object.Changeset{}, entity.Damagedf("changeset %s: %v", id, err)
	}
	return c, nil
}

func (s *Session) saveTree(t object.Tree) (object.ID, error) {
	id, content, err := t.Encode()
	if err != nil {
		return object.ID{}, err
	}
	s.Save(key(object.KindTree, id), content)
	return id, nil
}

// SaveChangeset writes a changeset and the record of its ancestry.
func (s *Session) SaveChangeset(ctx context.Context, c object.Changeset) (object.ID, error) {
	id, content, err := c.Encode()
	if err != nil {
		return object.ID{}, entity.Invalid(err)
	}
	if err := s.saveAncestry(ctx, id, c.Parents); err != nil {
		return object.ID{}, err
	}
	s.Save(key(object.KindChangeset, id), content)
	return id, nil
}
