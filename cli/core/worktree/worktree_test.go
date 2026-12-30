package worktree

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/behinddwalls/scm/platform/base/object"
)

func idOf(content string) object.ID { return object.Sum(object.KindBlob, []byte(content)) }

// checkout creates a checkout with these files. A name that ends in "*" is
// executable, and one that ends in "@" is a link.
func checkout(t *testing.T, files map[string]string) *Worktree {
	t.Helper()
	w, err := Create(filepath.Join(t.TempDir(), "repo"), Source{Server: "http://localhost", Repo: "r", Ref: "main"}, idOf("base"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	for name, content := range files {
		mode := object.ModeFile
		if n, ok := strings.CutSuffix(name, "*"); ok {
			name, mode = n, object.ModeExecutable
		} else if n, ok := strings.CutSuffix(name, "@"); ok {
			name, mode = n, object.ModeSymlink
		}
		if err := put(w, name, mode, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Finish(); err != nil {
		t.Fatal(err)
	}
	return w
}

func put(w *Worktree, name string, mode object.Mode, content string) error {
	return w.Write(name, mode, idOf(content), strings.NewReader(content))
}

// reopen loads the checkout again, as the next command would.
func reopen(t *testing.T, w *Worktree) *Worktree {
	t.Helper()
	w.Close()
	w, err := Open(t.Context(), w.checkout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

func edit(t *testing.T, w *Worktree, name, content string) {
	t.Helper()
	name = filepath.Join(w.checkout.Dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, w *Worktree) Result {
	t.Helper()
	r, err := w.Scan(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// summary writes changes as "+added ~modified -deleted".
func summary(r Result) string {
	var parts []string
	for _, c := range r.Changes {
		parts = append(parts, map[Kind]string{Added: "+", Modified: "~", Deleted: "-"}[c.Kind]+c.Path)
	}
	for _, s := range r.Skipped {
		parts = append(parts, "?"+s.Path)
	}
	return strings.Join(parts, " ")
}

func TestCheckoutIsClean(t *testing.T) {
	w := checkout(t, map[string]string{"a": "1", "dir/sub/b*": "2", "dir/link@": "../a", "empty": ""})
	for _, w := range []*Worktree{w, reopen(t, w)} {
		if r := scan(t, w); summary(r) != "" {
			t.Errorf("a new checkout has changes: %s", summary(r))
		}
		for name, f := range w.record.files {
			if f.Stat == nil {
				t.Errorf("%s would be read again by the next scan", name)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(w.checkout.Dir, "dir/link")); err != nil || string(b) != "1" {
		t.Errorf("link reads %q, %v", b, err)
	}
	if info, err := os.Stat(filepath.Join(w.checkout.Dir, "dir/sub/b")); err != nil || info.Mode()&0o100 == 0 {
		t.Errorf("b is not executable: %v, %v", info, err)
	}
}

func TestScan(t *testing.T) {
	base := map[string]string{"a": "1", "b": "2", "dir/c": "3", "dir/d": "4"}
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, w *Worktree, path func(string) string)
		want string
	}{
		{"edit", func(t *testing.T, w *Worktree, _ func(string) string) { edit(t, w, "a", "changed") }, "~a"},
		{"edit and undo", func(t *testing.T, w *Worktree, _ func(string) string) { edit(t, w, "a", "x"); edit(t, w, "a", "1") }, ""},
		{"add", func(t *testing.T, w *Worktree, _ func(string) string) { edit(t, w, "new/x", "") }, "+new/x"},
		{"delete", func(t *testing.T, w *Worktree, path func(string) string) { must(t, os.RemoveAll(path("dir"))) }, "-dir/c -dir/d"},
		{"chmod", func(t *testing.T, w *Worktree, path func(string) string) { must(t, os.Chmod(path("a"), 0o755)) }, "~a"},
		{"file to folder", func(t *testing.T, w *Worktree, path func(string) string) {
			must(t, os.Remove(path("a")))
			edit(t, w, "a/x", "")
		}, "-a +a/x"},
		{"folder to file", func(t *testing.T, w *Worktree, path func(string) string) {
			must(t, os.RemoveAll(path("dir")))
			edit(t, w, "dir", "")
		}, "+dir -dir/c -dir/d"},
		{"file to link", func(t *testing.T, w *Worktree, path func(string) string) {
			must(t, os.Remove(path("a")))
			must(t, os.Symlink("b", path("a")))
		}, "~a"},
		{"folder to link with the same files", func(t *testing.T, w *Worktree, path func(string) string) {
			elsewhere := filepath.Join(t.TempDir(), "dir")
			must(t, os.Rename(path("dir"), elsewhere))
			must(t, os.Symlink(elsewhere, path("dir")))
		}, "+dir -dir/c -dir/d"},
		{"nested checkout", func(t *testing.T, w *Worktree, path func(string) string) {
			edit(t, w, "other/file", "")
			must(t, os.Mkdir(path("other/.scm"), 0o755))
		}, "?other"},
		{"git folder", func(t *testing.T, w *Worktree, _ func(string) string) { edit(t, w, ".git/config", "") }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := reopen(t, checkout(t, base))
			tc.do(t, w, func(p string) string { return filepath.Join(w.checkout.Dir, p) })
			r := scan(t, w)
			if got := summary(r); got != tc.want {
				t.Errorf("Scan found %q, want %q", got, tc.want)
			}
			for _, c := range r.Changes {
				if c.Kind == Deleted {
					continue
				}
				f, err := w.OpenFile(c.Path)
				must(t, err)
				b, err := io.ReadAll(f)
				f.Close()
				if err != nil || object.Sum(object.KindBlob, b) != c.ID || int64(len(b)) != c.Size {
					t.Errorf("%s: OpenFile and Scan disagree: %q, %v", c.Path, b, err)
				}
			}

			// Once recorded, the changes are the new base.
			must(t, w.Committed(idOf("next"), r.Changes, "id"))
			w = reopen(t, w)
			r = scan(t, w)
			if r.Changes != nil || w.Checkout().Base != idOf("next") {
				t.Errorf("after Committed, Scan found %q", summary(r))
			}
		})
	}
}

func TestScanSkipsWhatCannotBeStored(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs a system that allows any name")
	}
	w := checkout(t, nil)
	edit(t, w, "bad\xff", "")
	edit(t, w, "sub/.SCM", "")
	if got := summary(scan(t, w)); got != "?bad\xff ?sub/.SCM" {
		t.Errorf("Scan found %q", got)
	}
}

func TestScanIgnores(t *testing.T) {
	w := checkout(t, map[string]string{".gitignore": "*.log\n/build\n", "build/tracked": "1", "sub/.gitignore": "!keep.log\n"})
	for _, name := range []string{"x.log", "sub/x.log", "sub/keep.log", "build/new", "build/deep/new", "sub/build/new", ".DS_Store"} {
		edit(t, w, name, "")
	}
	edit(t, w, "build/tracked", "2")
	r, err := w.Scan(t.Context(), []byte(".DS_Store\n"))
	must(t, err)
	if got, want := summary(r), "~build/tracked +sub/build/new +sub/keep.log"; got != want {
		t.Errorf("Scan found %q, want %q", got, want)
	}
}

// An edit right after a save can leave a file's size and time as they were.
func TestScanNoticesQuickEdits(t *testing.T) {
	w := checkout(t, map[string]string{"a": "0"})
	for i := range 200 {
		content := fmt.Sprint(i % 10)
		must(t, os.WriteFile(filepath.Join(w.checkout.Dir, "a"), []byte(content), 0o644))
		must(t, w.Committed(idOf(content), scan(t, w).Changes, "id"))
		next := fmt.Sprint((i + 1) % 10)
		must(t, os.WriteFile(filepath.Join(w.checkout.Dir, "a"), []byte(next), 0o644))
		w = reopen(t, w)
		if got := summary(scan(t, w)); got != "~a" {
			t.Fatalf("edit %d went unnoticed", i)
		}
	}
}

func TestScanNoticesEditsThatKeepTheTime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("this system does not record enough")
	}
	w := checkout(t, map[string]string{"a": "1"})
	name := filepath.Join(w.checkout.Dir, "a")
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(name, old, old))
	scan(t, w)
	time.Sleep(20 * time.Millisecond)
	edit(t, w, "a", "2")
	must(t, os.Chtimes(name, old, old))
	if got := summary(scan(t, reopen(t, w))); got != "~a" {
		t.Errorf("Scan found %q, want ~a", got)
	}
}

func TestWriteReplacesOnlyUnchangedFiles(t *testing.T) {
	w := checkout(t, map[string]string{"clean": "1", "dirty": "1"})
	edit(t, w, "dirty", "mine")
	edit(t, w, "untracked", "mine")
	edit(t, w, "folder/x", "mine")
	scan(t, w)

	must(t, put(w, "clean", object.ModeFile, "2"))
	for _, name := range []string{"dirty", "untracked", "folder", "untracked/x"} {
		if err := put(w, name, object.ModeFile, "2"); !errors.Is(err, ErrLocalChanges) {
			t.Errorf("Write(%s) = %v, want ErrLocalChanges", name, err)
		}
	}
	if err := w.Remove("dirty"); !errors.Is(err, ErrLocalChanges) {
		t.Errorf("Remove(dirty) = %v, want ErrLocalChanges", err)
	}
	for name, want := range map[string]string{"clean": "2", "dirty": "mine", "untracked": "mine", "folder/x": "mine"} {
		if b, err := os.ReadFile(filepath.Join(w.checkout.Dir, name)); err != nil || string(b) != want {
			t.Errorf("%s holds %q, %v; want %q", name, b, err, want)
		}
	}
}

func TestWriteStaysInside(t *testing.T) {
	outside := t.TempDir()
	w := checkout(t, map[string]string{"out@": outside, "meta@": ".scm", "up@": ".."})
	for _, name := range []string{
		"out/x", "meta/state.json", "up/x",
		"../x", "/x", "a/../../x", "", ".", "a//b",
		".scm/state.json", ".SCM/x", "a/.scm", ".git/config", "a/.GIT/hooks/x",
	} {
		if err := put(w, name, object.ModeFile, "evil"); err == nil {
			t.Errorf("Write(%q) succeeded", name)
		}
		if err := w.Remove(name); err == nil {
			t.Errorf("Remove(%q) succeeded", name)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("something was written outside the checkout: %v", entries)
	}
}

// Some disks fold more than case, so other names than ".scm" can lead there.
// They get past the name check, and this second check has to catch them.
func TestMetaDirIsNeverAParent(t *testing.T) {
	w := checkout(t, nil)
	if w.checkDir(metaDir) == nil {
		t.Error("the client's own folder was accepted as a parent")
	}
}

func TestWriteChecksContent(t *testing.T) {
	w := checkout(t, nil)
	for _, mode := range []object.Mode{object.ModeFile, object.ModeSymlink} {
		if err := w.Write("a", mode, idOf("right"), strings.NewReader("wrong")); err == nil {
			t.Error("the wrong content was accepted")
		}
	}
	if _, err := os.Lstat(filepath.Join(w.checkout.Dir, "a")); err == nil {
		t.Error("a failed write left a file")
	}
	if left, _ := os.ReadDir(filepath.Join(w.checkout.Dir, tmpDir)); len(left) != 0 {
		t.Errorf("a failed write left %v", left)
	}
}

func TestRemovePrunesFolders(t *testing.T) {
	w := checkout(t, map[string]string{"a/b/c": "1", "a/d": "2"})
	must(t, w.Remove("a/b/c"))
	if _, err := os.Lstat(filepath.Join(w.checkout.Dir, "a/b")); err == nil {
		t.Error("an empty folder was left")
	}
	must(t, w.Remove("a/d"))
	if _, err := os.Lstat(filepath.Join(w.checkout.Dir, "a")); err == nil {
		t.Error("an empty folder was left")
	}
}

func TestCheckPaths(t *testing.T) {
	w := checkout(t, nil)
	paths := []string{"README", "src/a", "src/b", "readme", "SRC/c"}
	w.foldsCase = false
	must(t, w.CheckPaths(paths))
	w.foldsCase = true
	must(t, w.CheckPaths(paths[:3]))
	for _, clash := range [][]string{{"README", "readme"}, {"src/a", "SRC/c"}, {"x/src/a", "x/SRC"}} {
		if err := w.CheckPaths(clash); err == nil {
			t.Errorf("%q were accepted on a disk that ignores case", clash)
		}
	}
}

func TestCheckPathsWithAccents(t *testing.T) {
	const composed, decomposed = "caf\u00e9", "cafe\u0301"
	clashes := [][]string{
		{composed, decomposed},
		{composed + "/a", decomposed + "/b"},
		{"x/" + composed + "/a", "x/" + decomposed},
	}
	w := checkout(t, nil)
	w.foldsForm = false
	for _, w.foldsCase = range []bool{false, true} {
		for _, paths := range clashes {
			must(t, w.CheckPaths(paths))
		}
	}

	w.foldsForm = true
	for _, w.foldsCase = range []bool{false, true} {
		for _, name := range []string{composed, decomposed} {
			must(t, w.CheckPaths([]string{"cafe", name + "/a", name + "/b"}))
		}
		for _, paths := range clashes {
			err := w.CheckPaths(paths)
			if err == nil {
				t.Errorf("%+q were accepted on a disk that treats them as one", paths)
			} else if !strings.Contains(err.Error(), `caf\u00e9`) || !strings.Contains(err.Error(), `cafe\u0301`) {
				t.Errorf("the message does not tell the names apart: %v", err)
			} else if !strings.Contains(err.Error(), composed) && !strings.Contains(err.Error(), decomposed) {
				t.Errorf("the message does not show the name as people read it: %v", err)
			}
		}
	}

	upper := []string{"CAF\u00c9", decomposed}
	w.foldsCase = false
	must(t, w.CheckPaths(upper))
	w.foldsCase = true
	if err := w.CheckPaths(upper); err == nil {
		t.Errorf("%+q were accepted on a disk that ignores case and spelling", upper)
	}
}

// The check is only as good as what the checkout found out about the disk.
func TestWhatTheDiskTreatsAsOne(t *testing.T) {
	w := checkout(t, nil)
	same := func(a, b string) bool {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, a), nil, 0o644))
		_, err := os.Lstat(filepath.Join(dir, b))
		return err == nil
	}
	if want := same("readme", "README"); w.foldsCase != want {
		t.Errorf("foldsCase = %t, want %t", w.foldsCase, want)
	}
	if want := same("caf\u00e9", "cafe\u0301"); w.foldsForm != want {
		t.Errorf("foldsForm = %t, want %t", w.foldsForm, want)
	}
}

func TestCreateNeedsAnEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "mine"), nil, 0o644))
	if _, err := Create(dir, Source{}, object.ID{}); err == nil {
		t.Fatal("Create used a folder with files in it")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("Create left something behind: %v", entries)
	}
}

func TestUnfinishedCheckout(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	w, err := Create(dir, Source{}, object.ID{})
	must(t, err)
	must(t, put(w, "sub/a", object.ModeFile, "1"))
	if _, err := Find(dir); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("opening an unfinished checkout: %v", err)
	}
	must(t, w.Abandon())
	if _, err := os.Stat(dir); err == nil {
		t.Error("Abandon left the folder behind")
	}

	w, err = Create(dir, Source{}, object.ID{})
	must(t, err)
	must(t, put(w, "sub/a", object.ModeFile, "1"))
	edit(t, w, "sub/mine", "")
	must(t, w.Abandon())
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("Abandon left %v, want only the user's folder", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub/mine")); err != nil {
		t.Error("Abandon deleted a file it did not write")
	}
}

func TestLock(t *testing.T) {
	w := checkout(t, map[string]string{"sub/a": "1"})
	sub := filepath.Join(w.checkout.Dir, "sub")
	if _, err := open(t.Context(), sub, 0); !errors.Is(err, ErrBusy) {
		t.Errorf("a second Open: %v, want ErrBusy", err)
	}
	if c, err := Find(sub); err != nil || c.Dir != w.checkout.Dir {
		t.Errorf("Find = %v, %v; it should not need the lock", c, err)
	}

	// Open waits for the other command to finish.
	opened := make(chan error)
	go func() {
		second, err := Open(t.Context(), sub)
		if err == nil {
			second.Close()
		}
		opened <- err
	}()
	time.Sleep(100 * time.Millisecond)
	w.Close()
	must(t, <-opened)
}

func TestFind(t *testing.T) {
	w := checkout(t, map[string]string{"sub/a": "1"})
	c, err := Find(filepath.Join(w.checkout.Dir, "sub"))
	want := Checkout{Source: Source{Server: "http://localhost", Repo: "r", Ref: "main"}, Dir: w.checkout.Dir, Base: idOf("base")}
	if err != nil || !reflect.DeepEqual(c, want) {
		t.Errorf("Find = %v, %v; want %v", c, err, want)
	}
	for name, want := range map[string]string{"sub/b": "sub/b", "a": "a", "../x": "", "sub/../../x": ""} {
		if got, err := c.Rel(filepath.Join(c.Dir, name)); got != want || (err == nil) != (want != "") {
			t.Errorf("Rel(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := Open(t.Context(), t.TempDir()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open outside a checkout: %v, want ErrNotFound", err)
	}
	if _, err := Open(t.Context(), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("Open worked in a folder that does not exist")
	}
}

func TestConcurrentWrites(t *testing.T) {
	w := checkout(t, nil)
	var names []string
	for i := range 200 {
		names = append(names, fmt.Sprintf("d%d/e%d/f%d", i%3, i%7, i))
	}
	errs := make(chan error)
	for chunk := range slices.Chunk(names, 50) {
		go func() {
			var err error
			for _, n := range chunk {
				err = errors.Join(err, put(w, n, object.ModeFile, n))
			}
			errs <- err
		}()
	}
	for range 4 {
		must(t, <-errs)
	}
	must(t, w.Finish())
	if got := summary(scan(t, reopen(t, w))); got != "" {
		t.Errorf("Scan found %q", got)
	}
}

func TestUnlanded(t *testing.T) {
	w := checkout(t, map[string]string{"a": "0"})
	for i, id := range []string{"c1", "c2"} {
		edit(t, w, "a", id)
		must(t, w.Committed(idOf(id), scan(t, w).Changes, fmt.Sprint("request-", i)))
	}
	w = reopen(t, w)
	got := w.Checkout()
	if got.Base != idOf("c2") || got.Unlanded == nil ||
		!slices.Equal(got.Unlanded.Changesets, []object.ID{idOf("c1"), idOf("c2")}) ||
		got.Unlanded.RequestID != "request-1" || got.Unlanded.NewRepo() {
		t.Errorf("after two commits the checkout is %+v, %+v", got, got.Unlanded)
	}
	must(t, w.Landed())
	if got := reopen(t, w).Checkout(); got.Unlanded != nil || got.Base != idOf("c2") {
		t.Errorf("after landing the checkout is %+v", got)
	}

	w, err := Create(filepath.Join(t.TempDir(), "new"), Source{}, object.ID{})
	must(t, err)
	defer w.Close()
	must(t, w.Finish())
	edit(t, w, "a", "1")
	must(t, w.Committed(idOf("c1"), scan(t, w).Changes, "x"))
	must(t, w.Committed(idOf("c2"), nil, "y"))
	if !w.Checkout().Unlanded.NewRepo() {
		t.Error("the first commit of a repository was not marked")
	}
}

func TestFailureWhileCommitting(t *testing.T) {
	w := checkout(t, map[string]string{"a": "0"})
	edit(t, w, "a", "1")
	r := scan(t, w)
	must(t, w.root.MkdirAll(recordFile(idOf("next"))+"/in the way", 0o755))
	if err := w.Committed(idOf("next"), r.Changes, "id"); err == nil {
		t.Fatal("Committed reports no error, though it could not save")
	}
	for _, w := range []*Worktree{w, reopen(t, w)} {
		if got := summary(scan(t, w)); w.Checkout().Base != idOf("base") || got != "~a" {
			t.Errorf("the base is %v with changes %q; want the old base with ~a", w.Checkout().Base, got)
		}
	}
}

// If scm dies between saving the record of files and the settings, the old
// ones must still be there and fit together.
func TestCrashWhileCommitting(t *testing.T) {
	w := checkout(t, map[string]string{"a": "0"})
	edit(t, w, "a", "1")
	r := scan(t, w)
	w.record.set("a", file{File: File{Mode: r.Changes[0].Mode, ID: r.Changes[0].ID}})
	must(t, w.writeRecord(idOf("next"))) // and no further

	w = reopen(t, w)
	if got := summary(scan(t, w)); w.Checkout().Base != idOf("base") || got != "~a" {
		t.Errorf("the base is %v with changes %q; want the old base with ~a", w.Checkout().Base, got)
	}
	must(t, w.Committed(idOf("other"), scan(t, w).Changes, "id"))
	entries, err := os.ReadDir(filepath.Join(w.checkout.Dir, metaDir))
	must(t, err)
	records := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), recordPrefix) {
			records++
		}
	}
	if records != 1 {
		t.Errorf("%d records of files are left, want 1", records)
	}
}
