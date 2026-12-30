package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/behinddwalls/scm/platform/base/object"
)

// CheckPaths reports whether this disk can hold all of these files. It catches
// names that the operating system does not allow, and different names that the
// disk treats as one.
func (w *Worktree) CheckPaths(paths []string) error {
	spelling := make(map[string]string)
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return err
		}
		if !w.foldsCase && !w.foldsForm {
			continue
		}
		for part := p; part != "."; part = path.Dir(part) {
			folded := w.fold(part)
			other, seen := spelling[folded]
			if seen && other != part {
				if norm.NFD.String(other) == norm.NFD.String(part) {
					// The two look the same, so this also shows their characters by number.
					return fmt.Errorf("this disk can't hold two spellings of %q, because it treats them as one name: %+q and %+q", part, other, part)
				}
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

// fold returns the same text for all paths that the disk treats as one.
func (w *Worktree) fold(p string) string {
	if w.foldsForm {
		p = norm.NFD.String(p)
	}
	if w.foldsCase {
		p = strings.ToLower(p)
	}
	return p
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
func (w *Worktree) Write(p string, mode object.Mode, id object.ID, content io.Reader) error {
	return w.write(p, File{Mode: mode, ID: id}, content, w.checkUntouched)
}

// Replace is like Write, but instead of an unchanged file it replaces whatever
// has the content that was given, even if that is the user's own work.
func (w *Worktree) Replace(p string, was, now File, content io.Reader) error {
	return w.write(p, now, content, func(p string) error { return w.checkHolds(p, was) })
}

func (w *Worktree) write(p string, now File, content io.Reader, mayReplace func(string) error) (err error) {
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
	if err := w.fill(tmp, now.Mode, now.ID, content); err != nil {
		return err
	}
	if err := w.makeParents(p); err != nil {
		return err
	}
	if err := mayReplace(p); err != nil {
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
	w.record.set(p, file{File: now, Stat: &st})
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

// checkHolds makes sure that a path holds what was found there before.
func (w *Worktree) checkHolds(p string, was File) error {
	if w.checkUntouched(p) == nil {
		if f, known := w.record.get(p); known && f.File == was || !known && was == (File{}) {
			return nil
		}
	}
	name := filepath.Join(w.checkout.Dir, filepath.FromSlash(p))
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && was == (File{}) {
		return nil
	}
	if err != nil {
		return err
	}
	if modeOf(info, was.Mode) != was.Mode {
		return ErrLocalChanges
	}
	id, _, _, err := hashFile(context.Background(), name, info)
	if err != nil {
		return err
	}
	if id != was.ID {
		return ErrLocalChanges
	}
	return nil
}

// Remove deletes a file of the base changeset, and any folders that become
// empty. Like Write, it returns ErrLocalChanges rather than lose any work.
func (w *Worktree) Remove(p string) error {
	return w.remove(p, w.checkUntouched)
}

// Delete is like Remove, but it deletes whatever has the content that was
// given, even if that is the user's own work.
func (w *Worktree) Delete(p string, was File) error {
	return w.remove(p, func(p string) error { return w.checkHolds(p, was) })
}

func (w *Worktree) remove(p string, mayDelete func(string) error) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("remove %s: %w", p, err)
		}
	}()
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
	if err := mayDelete(p); err != nil {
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
