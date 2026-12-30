// Package worktree manages a checkout: a folder that holds one changeset's
// files, and a record of what they looked like when they were written.
//
// The record is what makes local changes easy to find. It lives in the .scm
// folder at the top of the checkout, along with everything else the client
// keeps there.
//
// Find is enough for a command that only needs to know what is checked out.
// Open locks the checkout, for commands that look at its files or change it.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/behinddwalls/scm/platform/base/object"
)

const (
	metaDir  = ".scm"
	tmpDir   = metaDir + "/tmp"
	lockFile = metaDir + "/lock"
)

var (
	// ErrBusy means that another command is using the checkout.
	ErrBusy = errors.New("another scm command is using this checkout")
	// ErrLocalChanges means that writing would lose something of the user's.
	ErrLocalChanges = errors.New("has local changes")
)

// Worktree is an open checkout, which no other process can open until Close.
//
// Write, Remove and OpenFile may be called from several goroutines at once. The
// other methods may not run alongside anything else.
type Worktree struct {
	checkout Checkout
	record   *record

	root *os.Root
	lock *os.File

	foldsCase  bool // the disk treats "a" and "A" as one name
	foldsForm  bool // the disk treats the two ways to write "é" as one name
	createdDir bool
	tmpCount   atomic.Int64
}

// Create starts a checkout in dir, which must be empty or not exist. The
// caller writes the files of the base changeset, and then calls Finish. Until
// that has happened, no other command accepts the folder as a checkout.
func Create(dir string, src Source, base object.ID) (_ *Worktree, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	created := errors.Is(err, fs.ErrNotExist)
	switch {
	case created:
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case len(entries) > 0:
		return nil, fmt.Errorf("%s is not empty", dir)
	}
	defer func() {
		if err != nil && created {
			os.Remove(dir)
		}
	}()

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	w := &Worktree{
		checkout:   Checkout{Source: src, Dir: dir, Base: base},
		record:     newRecord(),
		root:       root,
		createdDir: created,
	}
	defer func() {
		if err != nil {
			w.discard()
		}
	}()
	if err := root.Mkdir(metaDir, 0o777); err != nil {
		return nil, err
	}
	if err := w.prepare(); err != nil {
		return nil, err
	}
	return w, nil
}

// Finish makes a folder that Create started into a complete checkout.
func (w *Worktree) Finish() error {
	return w.save(w.checkout)
}

// lockWait is how long to wait for another command to finish.
const lockWait = 5 * time.Second

// Open opens the checkout that dir is in. If another command is using it, Open
// waits a little and then returns ErrBusy.
func Open(ctx context.Context, dir string) (*Worktree, error) {
	return open(ctx, dir, lockWait)
}

func open(ctx context.Context, dir string, wait time.Duration) (_ *Worktree, err error) {
	c, err := Find(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(c.Dir)
	if err != nil {
		return nil, err
	}
	w := &Worktree{root: root}
	defer func() {
		if err != nil {
			w.Close()
		}
	}()
	deadline := time.Now().Add(wait)
	for {
		err := w.prepare()
		if err == nil {
			break
		}
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	// Whoever held the lock may have changed this since Find read it.
	if w.checkout, err = readCheckout(c.Dir); err != nil {
		return nil, err
	}
	if w.record, err = w.readRecord(); err != nil {
		return nil, err
	}
	return w, nil
}

// prepare takes the lock, or returns ErrBusy, and sets up the folder for
// temporary files.
func (w *Worktree) prepare() error {
	f, err := w.root.OpenFile(lockFile, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	if err := lockExclusive(f); err != nil {
		f.Close()
		return err
	}
	w.lock = f
	// Whatever is left there belongs to a command that was killed.
	if err := w.root.RemoveAll(tmpDir); err != nil {
		return err
	}
	if err := w.root.Mkdir(tmpDir, 0o777); err != nil {
		return err
	}

	if w.foldsCase, err = w.sameName("case", "CASE"); err != nil {
		return err
	}
	// One character, or an "e" followed by an accent. A disk that can't store
	// accents still has to work for plain names, so an error only means that
	// this can't be found out, and that two spellings are not safe.
	same, err := w.sameName("\u00e9", "e\u0301")
	w.foldsForm = same || err != nil
	return nil
}

// sameName tries out whether the disk treats two names as one.
func (w *Worktree) sameName(a, b string) (bool, error) {
	a, b = tmpDir+"/"+a, tmpDir+"/"+b
	if err := w.root.Mkdir(a, 0o777); err != nil {
		return false, err
	}
	_, err := w.root.Lstat(b)
	return err == nil, w.root.Remove(a)
}

// Checkout returns what the checkout knows about itself.
func (w *Worktree) Checkout() Checkout {
	c := w.checkout
	if c.Unlanded != nil {
		u := *c.Unlanded
		u.Changesets = slices.Clone(u.Changesets)
		c.Unlanded = &u
	}
	c.Combined = maps.Clone(c.Combined)
	return c
}

// Committed records that changes found by Scan are now a changeset, which
// becomes the base. The files on disk stay as they are. The request ID is for
// landing the changeset, along with any others that have not landed.
func (w *Worktree) Committed(id object.ID, changes []Change, requestID string) error {
	next := w.Checkout()
	if next.Unlanded == nil {
		next.Unlanded = &Unlanded{From: next.Base}
	}
	next.Unlanded.Changesets = append(next.Unlanded.Changesets, id)
	next.Unlanded.RequestID = requestID
	next.Base = id
	next.Combined = nil
	// If saving fails, the old record still has to match the old base.
	old := w.record
	w.record = old.clone()
	for _, c := range changes {
		if c.Kind == Deleted {
			w.record.delete(c.Path)
		} else {
			w.record.set(c.Path, file{File: File{Mode: c.Mode, ID: c.ID}, Stat: c.stat})
		}
	}
	if err := w.save(next); err != nil {
		w.record = old
		return err
	}
	return nil
}

// Landed records that every changeset committed here has landed.
func (w *Worktree) Landed() error {
	next := w.checkout
	next.Unlanded = nil
	return w.saveCheckout(next)
}

// StartSync records that the files are about to become those of another
// changeset, and what those become that combine the changes of both sides. The
// caller changes them with Replace, Delete and SetBase, and then calls Synced.
func (w *Worktree) StartSync(to object.ID, combined map[string]Combined) error {
	next := w.checkout
	next.SyncingTo, next.Combined = to, combined
	return w.saveCheckout(next)
}

// Synced makes the changeset given to StartSync the base. Changesets that were
// committed here but have not landed are forgotten, so the caller must have
// turned them into local changes.
func (w *Worktree) Synced() error {
	next := w.checkout
	next.Base, next.SyncingTo = next.SyncingTo, object.ID{}
	next.Unlanded = nil
	return w.save(next)
}

// save stores the record of files, and then the settings that point to it.
func (w *Worktree) save(next Checkout) error {
	if err := w.writeRecord(next.Base); err != nil {
		return err
	}
	if err := w.saveCheckout(next); err != nil {
		return err
	}
	w.removeOldRecords()
	return nil
}

func (w *Worktree) saveCheckout(next Checkout) error {
	if err := w.writeJSON(checkoutFile, checkoutJSON{Format: checkoutFormat, Checkout: next}); err != nil {
		return err
	}
	w.checkout = next
	return nil
}

// tmpName returns an unused name for a temporary file. The lock keeps other
// processes from using the same ones.
func (w *Worktree) tmpName() string {
	return fmt.Sprintf("%s/%d", tmpDir, w.tmpCount.Add(1))
}

// Close lets other commands use the checkout again.
func (w *Worktree) Close() error {
	w.unlock()
	return w.root.Close()
}

func (w *Worktree) unlock() {
	if w.lock != nil {
		w.lock.Close() // which also unlocks it
		w.lock = nil
	}
}

// discard deletes the client's own folder and closes the checkout.
func (w *Worktree) discard() error {
	w.unlock() // Windows can't delete a file that is open
	return errors.Join(w.root.RemoveAll(metaDir), w.root.Close())
}

// Abandon undoes a checkout that Create started and that could not be
// finished. It deletes only what the checkout itself wrote, and closes it.
func (w *Worktree) Abandon() error {
	var errs []error
	for _, p := range w.record.paths() {
		if err := w.Remove(p); err != nil && !errors.Is(err, ErrLocalChanges) {
			errs = append(errs, err)
		}
	}
	errs = append(errs, w.discard())
	if w.createdDir {
		os.Remove(w.checkout.Dir) // fails if someone else put something there
	}
	return errors.Join(errs...)
}
