// Package teststores has stores for tests: empty ones on the local disk, and ones
// that fail at random.
package teststores

import (
	"encoding/binary"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/disk"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/server/extension/refstore/sqlite"
)

// Blobs is a function that is a blobstore.Factory.
type Blobs func(repo string) (blobstore.Store, error)

// For implements blobstore.Factory.
func (f Blobs) For(c blobstore.Config) (blobstore.Store, error) { return f(c.Repo) }

// Wrap returns a factory for the same stores, each wrapped by a function.
func (f Blobs) Wrap(wrap func(blobstore.Store) blobstore.Store) Blobs {
	return func(repo string) (blobstore.Store, error) {
		s, err := f(repo)
		if err != nil {
			return nil, err
		}
		return wrap(s), nil
	}
}

// Refs is a function that is a refstore.Factory.
type Refs func(repo string) (refstore.Store, error)

// For implements refstore.Factory.
func (f Refs) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo) }

// Wrap returns a factory for the same stores, each wrapped by a function.
func (f Refs) Wrap(wrap func(refstore.Store) refstore.Store) Refs {
	return func(repo string) (refstore.Store, error) {
		s, err := f(repo)
		if err != nil {
			return nil, err
		}
		return wrap(s), nil
	}
}

// New returns factories for empty stores on the local disk.
func New(t *testing.T) (Blobs, Refs) {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "refs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return func(repo string) (blobstore.Store, error) { return disk.New(filepath.Join(dir, "blobs", repo)) },
		func(repo string) (refstore.Store, error) { return sqlite.New(db, repo), nil }
}

// Packed returns content as it is in the blob store.
func Packed(t *testing.T, content []byte) []byte {
	t.Helper()
	z, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	return z.EncodeAll(content, binary.AppendUvarint([]byte{1}, uint64(len(content))))
}
