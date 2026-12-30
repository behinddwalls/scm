// Package disk stores blobs as files in a local directory. It suits one
// machine: a trial, a small installation or a test.
package disk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/behinddwalls/scm/server/extension/blobstore"
)

// tmpDir holds blobs that are still being written. Its leading dot keeps it
// apart from every valid key.
const tmpDir = ".tmp"

type store struct {
	root string

	mu       sync.Mutex
	prepared bool // whether root exists and survives a crash

	// durable holds the directories known to survive a crash, so that each is
	// synced with its parents only once.
	durable sync.Map
}

// New returns a Store that keeps its files under root, which the first Put
// creates if needed.
func New(root string) (blobstore.Store, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("disk blob store: %w", err)
	}
	return &store{root: root}, nil
}

// prepare creates the root directory before the first write.
func (s *store) prepare() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prepared {
		return nil
	}
	if err := makeDir(s.root); err != nil {
		return err
	}
	if err := makeDir(filepath.Join(s.root, tmpDir)); err != nil {
		return err
	}
	s.prepared = true
	return nil
}

// makeDir makes sure that a directory exists and survives a crash, and does the
// same for any missing parents.
func makeDir(path string) error {
	err := os.Mkdir(path, 0o755)
	if parent := filepath.Dir(path); errors.Is(err, fs.ErrNotExist) && parent != path {
		if err := makeDir(parent); err != nil {
			return err
		}
		err = os.Mkdir(path, 0o755)
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func (s *store) path(ctx context.Context, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := blobstore.ValidateKey(key); err != nil {
		return "", err
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

func (s *store) Put(ctx context.Context, key string, r io.Reader) error {
	path, err := s.path(ctx, key)
	if err != nil {
		return err
	}
	if err := s.prepare(); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		// The writer may have stopped before syncing the directory, so sync it
		// here before promising that the blob is safe.
		return s.syncParent(path)
	}
	if err := s.write(ctx, path, r); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

// write fills a temporary file and renames it into place, so that a reader
// sees either the whole blob or nothing.
func (s *store) write(ctx context.Context, path string, r io.Reader) (err error) {
	f, err := os.CreateTemp(filepath.Join(s.root, tmpDir), "put-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()

	if _, err := io.Copy(f, &contextReader{ctx: ctx, r: r}); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return s.syncParent(path)
}

// syncParent makes the file's directory entry durable, and those of any
// directories above it that have not been synced yet.
func (s *store) syncParent(path string) error {
	dir := filepath.Dir(path)
	if err := syncDir(dir); err != nil {
		return err
	}
	var synced []string
	for d := dir; d != s.root; d = filepath.Dir(d) {
		if _, ok := s.durable.Load(d); ok {
			break
		}
		if err := syncDir(filepath.Dir(d)); err != nil {
			return err
		}
		synced = append(synced, d)
	}
	// Only now is the whole chain safe.
	for _, d := range synced {
		s.durable.Store(d, struct{}{})
	}
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	path, err := s.path(ctx, key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, wrap("get", key, err)
	}
	if info, err := f.Stat(); err != nil || info.IsDir() {
		f.Close()
		return nil, wrap("get", key, cmp.Or(err, fs.ErrNotExist))
	}
	return f, nil
}

func (s *store) Stat(ctx context.Context, key string) (blobstore.Info, error) {
	path, err := s.path(ctx, key)
	if err != nil {
		return blobstore.Info{}, err
	}
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		err = fs.ErrNotExist
	}
	if err != nil {
		return blobstore.Info{}, wrap("stat", key, err)
	}
	return blobstore.Info{Size: info.Size()}, nil
}

func wrap(op, key string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		err = blobstore.ErrNotFound
	}
	return fmt.Errorf("%s %s: %w", op, key, err)
}

// contextReader stops a long copy when its context ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
