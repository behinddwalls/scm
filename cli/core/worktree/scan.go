package worktree

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/behinddwalls/scm/cli/core/ignore"
	"github.com/behinddwalls/scm/platform/base/object"
)

// Kind says how a file differs from the base changeset.
type Kind int

const (
	Added Kind = iota + 1
	Modified
	Deleted
)

// Change is one file that differs from the base changeset.
type Change struct {
	Path string
	Kind Kind
	// Mode, ID and Size describe the file on disk. They are zero if Kind is
	// Deleted.
	Mode object.Mode
	ID   object.ID
	Size int64
	// BaseMode and BaseID describe the file in the base changeset. They are
	// zero if Kind is Added.
	BaseMode object.Mode
	BaseID   object.ID

	stat *stat
}

// Skipped is something on disk that can't be part of a changeset.
type Skipped struct {
	Path   string
	Reason string
}

// Result is what a Scan found. Both lists are sorted by path.
type Result struct {
	Changes []Change
	Skipped []Skipped
}

// Scan compares the files on disk with the base changeset. New files that
// match a pattern in a .gitignore file are left out, and so are those that
// match extraIgnore, which has the same format.
//
// Scan remembers which files it found unchanged, which makes the next one
// faster.
func (w *Worktree) Scan(ctx context.Context, extraIgnore []byte) (Result, error) {
	var none *ignore.Rules
	s := scanner{w: w, ctx: ctx, seen: make(map[string]bool, len(w.record.files))}
	s.tracked = w.record.paths()

	if err := s.walk("", none.Add("", extraIgnore), false); err != nil {
		return Result{}, fmt.Errorf("look for changes: %w", err)
	}
	if err := s.compare(); err != nil {
		return Result{}, fmt.Errorf("look for changes: %w", err)
	}
	if w.record.changed {
		// Without this the next Scan is only slower, so a full disk, say, is no
		// reason to fail.
		_ = w.writeRecord(w.checkout.Base)
	}
	for _, p := range s.tracked {
		if !s.seen[p] {
			base, _ := w.record.get(p)
			s.result.Changes = append(s.result.Changes, Change{Path: p, Kind: Deleted, BaseMode: base.Mode, BaseID: base.ID})
		}
	}
	slices.SortFunc(s.result.Changes, func(a, b Change) int { return cmp.Compare(a.Path, b.Path) })
	slices.SortFunc(s.result.Skipped, func(a, b Skipped) int { return cmp.Compare(a.Path, b.Path) })
	return s.result, nil
}

type scanner struct {
	w       *Worktree
	ctx     context.Context
	tracked []string // sorted
	seen    map[string]bool
	toRead  []candidate
	result  Result
}

// candidate is a file whose content has to be read to know if it changed.
type candidate struct {
	path string
	info fs.FileInfo
}

func (s *scanner) skip(path, reason string) {
	s.result.Skipped = append(s.result.Skipped, Skipped{Path: path, Reason: reason})
}

// tracksInside reports whether any file of the base changeset is in dir.
func (s *scanner) tracksInside(dir string) bool {
	prefix := dir + "/"
	i, _ := slices.BinarySearch(s.tracked, prefix)
	return i < len(s.tracked) && strings.HasPrefix(s.tracked[i], prefix)
}

func (s *scanner) local(path string) string {
	return filepath.Join(s.w.checkout.Dir, filepath.FromSlash(path))
}

// walk visits a directory. In an ignored one, only files that are already part
// of the base changeset count.
func (s *scanner) walk(dir string, rules *ignore.Rules, ignored bool) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.local(dir))
	if errors.Is(err, fs.ErrNotExist) && dir != "" {
		return nil // deleted since its parent was read
	}
	if err != nil {
		return err
	}
	if !ignored {
		for _, e := range entries {
			// As in git, a link is not followed.
			if e.Name() != ignore.FileName || !e.Type().IsRegular() {
				continue
			}
			content, err := os.ReadFile(s.local(join(dir, e.Name())))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			rules = rules.Add(dir, content)
		}
	}
	for _, e := range entries {
		if err := s.visit(dir, e, rules, ignored); err != nil {
			return err
		}
	}
	return nil
}

func (s *scanner) visit(dir string, e fs.DirEntry, rules *ignore.Rules, ignored bool) error {
	path := join(dir, e.Name())
	if path == metaDir || strings.EqualFold(e.Name(), ".git") {
		return nil
	}
	f, tracked := s.w.record.get(path)
	tracked = tracked && !e.IsDir() // a folder may have taken a file's place
	if !tracked {
		ignored = ignored || rules.Match(path, e.IsDir())
	}
	if ignored && !tracked && !(e.IsDir() && s.tracksInside(path)) {
		return nil
	}
	if err := object.ValidatePath(path); err != nil {
		s.skip(path, err.Error())
		return nil
	}
	if e.IsDir() {
		if info, err := os.Lstat(s.local(join(path, metaDir))); err == nil && info.IsDir() && !s.tracksInside(path) {
			s.skip(path, "it is a checkout of its own")
			return nil
		}
		return s.walk(path, rules, ignored)
	}

	info, err := e.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if modeOf(info, f.Mode) == 0 {
		s.skip(path, "it is not a file, a folder or a link")
		return nil
	}
	if !tracked && !s.w.checkout.Scope.Has(path) {
		s.skip(path, "it is outside the folders that you checked out")
		return nil
	}
	s.seen[path] = true
	if tracked && f.Stat != nil && *f.Stat == statOf(info) && modeOf(info, f.Mode) == f.Mode {
		return nil
	}
	s.toRead = append(s.toRead, candidate{path: path, info: info})
	return nil
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// modeOf returns the mode of a file on disk, or 0 if it can't be stored. The
// base mode decides whether the file is executable on systems that don't say.
func modeOf(info fs.FileInfo, base object.Mode) object.Mode {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return object.ModeSymlink
	case !info.Mode().IsRegular():
		return 0
	case runtime.GOOS == "windows" && base == object.ModeExecutable:
		return object.ModeExecutable
	case info.Mode()&0o100 != 0:
		return object.ModeExecutable
	}
	return object.ModeFile
}

// compare reads the candidates, several at a time.
func (s *scanner) compare() error {
	ctx, cancel := context.WithCancelCause(s.ctx)
	defer cancel(nil)
	work := make(chan candidate)
	var mu sync.Mutex // guards s.result and s.seen
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(s.toRead)) {
		wg.Go(func() {
			for c := range work {
				change, err := s.read(ctx, c)
				if err != nil {
					cancel(err)
					return
				}
				mu.Lock()
				switch {
				case change == nil:
					delete(s.seen, c.path)
				case change.Kind != 0:
					s.result.Changes = append(s.result.Changes, *change)
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, c := range s.toRead {
		select {
		case work <- c:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}

// read hashes a file and compares it with the base. It returns nil if the file
// is gone, and a Change without a Kind if it is the same.
func (s *scanner) read(ctx context.Context, c candidate) (*Change, error) {
	id, size, st, err := hashFile(ctx, s.local(c.path), c.info)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	base, tracked := s.w.record.get(c.path)
	mode := modeOf(c.info, base.Mode)
	change := &Change{Path: c.path, Mode: mode, ID: id, Size: size, stat: st}
	switch {
	case !tracked:
		change.Kind = Added
	case base.ID != id || base.Mode != mode:
		change.Kind = Modified
		change.BaseMode, change.BaseID = base.Mode, base.ID
	default:
		base.Stat = st
		s.w.record.set(c.path, base)
	}
	return change, nil
}

// hashFile returns the ID and size of what is at a path. The stat is nil if
// the file changed while it was being read.
func hashFile(ctx context.Context, name string, info fs.FileInfo) (object.ID, int64, *stat, error) {
	content, err := openContent(name, info)
	if err != nil {
		return object.ID{}, 0, nil, err
	}
	defer content.Close()
	hasher := object.NewHasher(object.KindBlob)
	size, err := io.Copy(hasher, &contextReader{ctx: ctx, r: content})
	if err != nil {
		return object.ID{}, 0, nil, err
	}
	after, err := os.Lstat(name)
	if err != nil {
		return object.ID{}, 0, nil, err
	}
	st := statOf(after)
	if st != statOf(info) || !info.Mode().IsRegular() && info.Mode().Type() != after.Mode().Type() {
		return hasher.ID(), size, nil, nil
	}
	return hasher.ID(), size, &st, nil
}

func openContent(name string, info fs.FileInfo) (io.ReadCloser, error) {
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(name)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader([]byte(target))), nil
	}
	return os.Open(name)
}

// OpenFile reads a file, or the target of a link. Its content may have changed
// since the last Scan, which the caller can tell from its ID.
func (w *Worktree) OpenFile(p string) (io.ReadCloser, error) {
	name := filepath.Join(w.checkout.Dir, filepath.FromSlash(p))
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if modeOf(info, 0) == 0 {
		return nil, fmt.Errorf("%s is not a file or a link", p)
	}
	return openContent(name, info)
}

// contextReader stops a long read when its context ends.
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
