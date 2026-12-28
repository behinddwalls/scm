package worktree

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/behinddwalls/scm/object"
)

// CheckPaths reports whether this disk can hold all of these files. It catches
// names that the operating system does not allow, and names that differ only
// by case on a disk that treats them as one.
func (w *Worktree) CheckPaths(paths []string) error {
	spelling := make(map[string]string)
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return err
		}
		if !w.foldsCase {
			continue
		}
		for part := p; part != "."; part = path.Dir(part) {
			folded := strings.ToLower(part)
			other, seen := spelling[folded]
			if seen && other != part {
				return fmt.Errorf("this disk can't hold both %q and %q, because it ignores case", other, part)
			}
			if seen {
				break // so are its parents
			}
			spelling[folded] = part
		}
	}
	return nil
}

// checkPath refuses paths that are not safe to write. The server checks them
// too, but a client must not have to trust its server that far.
func checkPath(p string) error {
	if err := object.ValidatePath(p); err != nil {
		return err
	}
	if _, err := filepath.Localize(p); err != nil {
		return fmt.Errorf("this system can't store a file named %q", p)
	}
	return nil
}

// Write puts a file of the base changeset on disk and records it. The content
// must have the given ID. The file appears in one step, once it is complete.
//
// Write replaces a file only if the last Scan found it unchanged and nobody
// has touched it since. Otherwise it returns ErrLocalChanges.
func (w *Worktree) Write(p string, mode object.Mode, id object.ID, content io.Reader) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("write %s: %w", p, err)
		}
	}()
	if err := checkPath(p); err != nil {
		return err
	}
	tmp := w.tmpName()
	defer func() {
		if err != nil {
			w.root.Remove(tmp)
		}
	}()
	if err := w.fill(tmp, mode, id, content); err != nil {
		return err
	}
	if err := w.makeParents(p); err != nil {
		return err
	}
	if err := w.checkUntouched(p); err != nil {
		return err
	}
	if err := w.root.Rename(tmp, p); err != nil {
		return err
	}
	info, err := w.root.Lstat(p)
	if err != nil {
		return err
	}
	st := statOf(info)
	w.record.set(p, file{Mode: mode, ID: id, Stat: &st})
	return nil
}

// maxLinkLen is longer than the target that any common system allows.
const maxLinkLen = 64 << 10

// fill creates a temporary file or link and checks its content.
func (w *Worktree) fill(tmp string, mode object.Mode, id object.ID, content io.Reader) error {
	hasher := object.NewHasher(object.KindBlob)
	content = io.TeeReader(content, hasher)
	switch mode {
	case object.ModeSymlink:
		target, err := io.ReadAll(io.LimitReader(content, maxLinkLen+1))
		if err != nil {
			return err
		}
		if len(target) == 0 || len(target) > maxLinkLen || strings.ContainsRune(string(target), 0) {
			return errors.New("the link has no usable target")
		}
		if hasher.ID() != id {
			return errWrongContent
		}
		return w.root.Symlink(string(target), tmp)
	case object.ModeFile, object.ModeExecutable:
	default:
		return fmt.Errorf("unknown mode %d", mode)
	}

	perm := os.FileMode(0o666) // the user's umask narrows it
	if mode == object.ModeExecutable {
		perm = 0o777
	}
	f, err := w.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, content)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if hasher.ID() != id {
		return errWrongContent
	}
	return nil
}

var errWrongContent = errors.New("the content does not match its ID")

// makeParents creates the directories above a file. It refuses to go through a
// symbolic link, which could lead anywhere, or into the client's own folder.
func (w *Worktree) makeParents(p string) error {
	for i, c := range p {
		if c != '/' {
			continue
		}
		dir := p[:i]
		err := w.root.Mkdir(dir, 0o777)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := w.checkDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worktree) checkDir(dir string) error {
	info, err := w.root.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder, and %w", dir, ErrLocalChanges)
	}
	// Some disks accept other spellings of ".scm" than those the name check
	// knows about.
	meta, err := w.root.Lstat(metaDir)
	if err != nil {
		return err
	}
	if os.SameFile(info, meta) {
		return fmt.Errorf("%q is another name for %s", dir, metaDir)
	}
	return nil
}

// checkUntouched makes sure that whatever is at a path can be replaced.
func (w *Worktree) checkUntouched(p string) error {
	info, err := w.root.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("a folder is in the way, and %w", ErrLocalChanges)
	}
	f, known := w.record.get(p)
	if !known || f.Stat == nil || *f.Stat != statOf(info) {
		return ErrLocalChanges
	}
	return nil
}

// Remove deletes a file of the base changeset, and any folders that become
// empty. Like Write, it returns ErrLocalChanges rather than lose any work.
func (w *Worktree) Remove(p string) error {
	if err := w.remove(p); err != nil {
		return fmt.Errorf("remove %s: %w", p, err)
	}
	return nil
}

func (w *Worktree) remove(p string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	for i, c := range p {
		if c != '/' {
			continue
		}
		err := w.checkDir(p[:i])
		if errors.Is(err, fs.ErrNotExist) {
			w.record.delete(p)
			return nil
		}
		if err != nil {
			return err
		}
	}
	if err := w.checkUntouched(p); err != nil {
		return err
	}
	if err := w.root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	w.record.delete(p)
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if w.root.Remove(dir) != nil {
			break // it still has something in it
		}
	}
	return nil
}
