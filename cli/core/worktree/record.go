package worktree

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/behinddwalls/scm/platform/base/object"
)

// The record of files is stored under the name of the changeset it describes,
// apart from the checkout's settings. Moving to another changeset first writes
// a new record, and then the settings that point to it. A crash in between
// leaves the old pair, which still fit together.
const (
	recordPrefix = "files-"
	recordFormat = 1
)

func recordFile(base object.ID) string {
	name := base.String()
	if base.IsZero() {
		name = "empty"
	}
	return metaDir + "/" + recordPrefix + name + ".json"
}

// record holds every file of the base changeset. It is safe for concurrent use.
type record struct {
	mu    sync.Mutex
	files map[string]file
	// changed means that the record on disk is out of date.
	changed bool
}

// File is one file of a changeset. The zero File means that there is none.
type File struct {
	Mode object.Mode `json:"mode"`
	ID   object.ID   `json:"id"`
}

type file struct {
	File
	// Stat is how the file looked on disk when its content was known to match
	// ID. While it still looks the same, there is no need to read it.
	Stat *stat `json:"stat,omitempty"`
}

// stat is the part of a file's metadata that changes along with its content.
type stat struct {
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"` // nanoseconds since 1970
	Change  int64  `json:"ctime,omitempty"`
	Inode   uint64 `json:"inode,omitempty"`
}

func statOf(info fs.FileInfo) stat {
	s := stat{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	s.Change, s.Inode = platformStat(info)
	return s
}

func newRecord() *record {
	return &record{files: make(map[string]file), changed: true}
}

func (r *record) clone() *record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &record{files: maps.Clone(r.files), changed: r.changed}
}

func (r *record) get(p string) (file, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.files[p]
	return f, ok
}

func (r *record) set(p string, f file) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files[p] = f
	r.changed = true
}

func (r *record) delete(p string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.files, p)
	r.changed = true
}

// paths returns the path of every file, sorted.
func (r *record) paths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.files))
}

// Files returns every file of the base changeset, by path.
func (w *Worktree) Files() map[string]File {
	w.record.mu.Lock()
	defer w.record.mu.Unlock()
	files := make(map[string]File, len(w.record.files))
	for p, f := range w.record.files {
		files[p] = f.File
	}
	return files
}

// SetBase changes what the record says about one file of the base changeset,
// and leaves the disk alone. The zero File removes it from the record.
func (w *Worktree) SetBase(p string, f File) {
	old, known := w.record.get(p)
	switch {
	case f == File{}:
		w.record.delete(p)
	case !known || old.File != f:
		w.record.set(p, file{File: f})
	}
}

type recordJSON struct {
	Format int             `json:"format"`
	Files  map[string]file `json:"files"`
}

func (w *Worktree) readRecord() (*record, error) {
	f, err := w.root.Open(recordFile(w.checkout.Base))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var j recordJSON
	if err := json.NewDecoder(f).Decode(&j); err != nil {
		return nil, fmt.Errorf("read the record of files in %s: %w", w.checkout.Dir, err)
	}
	if j.Format != recordFormat {
		return nil, errOtherVersion(w.checkout.Dir)
	}
	r := newRecord()
	r.changed = false
	if j.Files != nil {
		r.files = j.Files
	}
	// A file changed in the same clock tick as the record was saved can look
	// just like the one that was recorded. Forgetting how such files looked
	// means that they are read again.
	saved := info.ModTime().UnixNano()
	for p, f := range r.files {
		if f.Stat != nil && f.Stat.ModTime >= saved {
			f.Stat = nil
			r.files[p] = f
		}
	}
	return r, nil
}

func (w *Worktree) writeRecord(base object.ID) error {
	w.record.mu.Lock()
	defer w.record.mu.Unlock()
	if err := w.writeJSON(recordFile(base), recordJSON{Format: recordFormat, Files: w.record.files}); err != nil {
		return err
	}
	w.record.changed = false
	return nil
}

// removeOldRecords deletes the records of other changesets than the base. One
// that is left behind does no harm, so errors don't matter.
func (w *Worktree) removeOldRecords() {
	dir, err := w.root.Open(metaDir)
	if err != nil {
		return
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1)
	for _, name := range names {
		if strings.HasPrefix(name, recordPrefix) && name != path.Base(recordFile(w.checkout.Base)) {
			w.root.Remove(metaDir + "/" + name)
		}
	}
}

// writeJSON replaces a file in one step.
func (w *Worktree) writeJSON(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := w.tmpName()
	f, err := w.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return fmt.Errorf("save the checkout: %w", err)
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = w.root.Rename(tmp, name)
	}
	if err != nil {
		w.root.Remove(tmp)
		return fmt.Errorf("save the checkout: %w", err)
	}
	return nil
}
