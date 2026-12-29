package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

func TestApply(t *testing.T) {
	r := newRepo(t)
	put := func(path, text string) object.Change { return write(t, r, path, text) }
	for _, tt := range []struct {
		name    string
		start   []string // each file holds its own path
		changes []object.Change
		want    []string // paths left afterwards
		changed []string // paths reported, deletions marked with a minus
		wantErr string
	}{
		{name: "add", start: []string{"a"}, changes: []object.Change{put("b/c", "b/c")}, want: []string{"a", "b/c"}, changed: []string{"b/c"}},
		{name: "no effect", start: []string{"a"}, changes: []object.Change{put("a", "a")}, want: []string{"a"}},
		{name: "delete missing", start: []string{"a", "d/e"}, changes: []object.Change{remove("b"), remove("b/c"), remove("d/f"), remove("a/b"), put("c", "c")}, want: []string{"a", "c", "d/e"}, changed: []string{"c"}},
		{name: "replace a missing file by a directory", start: []string{"a"}, changes: []object.Change{remove("d"), put("d/e", "d/e")}, want: []string{"a", "d/e"}, changed: []string{"d/e"}},
		{name: "empty directories go", start: []string{"a", "d/e/f"}, changes: []object.Change{remove("d/e/f")}, want: []string{"a"}, changed: []string{"-d/e/f"}},
		{name: "everything goes", start: []string{"d/e"}, changes: []object.Change{remove("d/e")}, want: nil, changed: []string{"-d/e"}},
		{name: "directory to file", start: []string{"d/e", "d/f/g"}, changes: []object.Change{remove("d/f/g"), put("d", "d"), remove("d/e")}, want: []string{"d"}, changed: []string{"d", "-d/e", "-d/f/g"}},
		{name: "file to directory", start: []string{"d"}, changes: []object.Change{put("d/e", "d/e"), remove("d")}, want: []string{"d/e"}, changed: []string{"-d", "d/e"}},
		{name: "sorted by path", start: []string{"x"}, changes: []object.Change{put("a/b", "a/b"), put("a-b", "a-b"), put("a.b", "a.b")}, want: []string{"a-b", "a.b", "a/b", "x"}, changed: []string{"a-b", "a.b", "a/b"}},

		{name: "directory to file, not all deleted", start: []string{"d/e", "d/f/g"}, changes: []object.Change{remove("d/e"), put("d", "d")}, wantErr: "does not delete"},
		{name: "file inside file", start: []string{"d"}, changes: []object.Change{put("d/e", "")}, wantErr: "is a file"},
		{name: "both", start: []string{"x"}, changes: []object.Change{put("d", ""), put("d/e", "")}, wantErr: "inside a path that is a file"},
		{name: "twice", start: []string{"x"}, changes: []object.Change{put("d", ""), remove("d")}, wantErr: "changed twice"},
		{name: "delete directory", start: []string{"d/e"}, changes: []object.Change{remove("d")}, wantErr: "is a directory"},
		{name: "bad path", start: []string{"x"}, changes: []object.Change{remove("../y")}, wantErr: "not allowed"},
		{name: "directory mode", start: []string{"x"}, changes: []object.Change{{Path: "d", Mode: object.ModeDir, ID: put("x", "").ID}}, wantErr: "no valid mode"},
		{name: "no content", start: []string{"x"}, changes: []object.Change{{Path: "d", Mode: object.ModeFile}}, wantErr: "no content"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var start []object.Change
			for _, path := range tt.start {
				start = append(start, put(path, path))
			}
			w := r.writer(t.Context())
			root, _, err := w.apply(t.Context(), object.ID{}, start)
			if err != nil {
				t.Fatal(err)
			}
			root, effective, err := w.apply(t.Context(), root, tt.changes)
			if err := w.flush(); err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("got error %v, want ErrInvalid with %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w = r.writer(t.Context())
			id, err := w.saveChangeset(t.Context(), object.Changeset{Tree: root})
			if err := errors.Join(err, w.flush()); err != nil {
				t.Fatal(err)
			}
			got := files(t, r, id)
			if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, tt.want) {
				t.Errorf("files are %q, want %q", paths, tt.want)
			}
			for path, text := range got {
				if path != text {
					t.Errorf("%s holds %q", path, text)
				}
			}
			var changed []string
			for _, c := range effective {
				if c.Deleted {
					c.Path = "-" + c.Path
				}
				changed = append(changed, c.Path)
			}
			if !slices.Equal(changed, tt.changed) {
				t.Errorf("changes are %q, want %q", changed, tt.changed)
			}
		})
	}
}

// TestApplyRandomly checks apply against a plain map of paths, and that the
// changes it reports lead from the old files to the new ones.
func TestApplyRandomly(t *testing.T) {
	r := newRepo(t)
	rng := rand.New(rand.NewPCG(1, 2))
	names := []string{"a", "b", "c"}
	randomPath := func() string {
		parts := make([]string, 1+rng.IntN(3))
		for i := range parts {
			parts[i] = names[rng.IntN(len(names))]
		}
		return strings.Join(parts, "/")
	}
	model := map[string]string{"a": "start"}
	head := commit(t, r, object.ID{}, write(t, r, "a", "start"))
	for step := range 150 {
		want := maps.Clone(model)
		var changes []object.Change
		used := map[string]bool{}
		leave := rng.IntN(3) == 0
		for range 1 + rng.IntN(4) {
			path := randomPath()
			if used[path] {
				continue
			}
			used[path] = true
			if _, ok := model[path]; ok && rng.IntN(2) == 0 || rng.IntN(8) == 0 {
				changes = append(changes, remove(path))
			} else {
				changes = append(changes, write(t, r, path, fmt.Sprint("text ", rng.IntN(5))))
				// If this replaces a directory, delete what is in it, or not.
				for below := range model {
					if strings.HasPrefix(below, path+"/") && !used[below] && !leave {
						used[below] = true
						changes = append(changes, remove(below))
					}
				}
			}
		}
		for _, c := range changes {
			if c.Deleted {
				delete(want, c.Path)
			}
		}
		valid := true
		for _, c := range changes {
			if c.Deleted {
				for path := range model {
					valid = valid && !strings.HasPrefix(path, c.Path+"/") // a directory
				}
				continue
			}
			for path := range want {
				valid = valid && !strings.HasPrefix(path, c.Path+"/") // still there, or written too
			}
			want[c.Path] = c.ID.String()
		}
		for path := range want {
			for other := range want {
				valid = valid && !strings.HasPrefix(other, path+"/")
			}
		}
		id, c, err := r.CreateChangeset(t.Context(), ada, NewChange{Base: head, Changes: changes})
		if !valid {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("step %d: %+v on %v gave %v, want ErrInvalid", step, changes, model, err)
			}
			continue
		}
		if err != nil {
			if strings.Contains(err.Error(), "changes nothing") {
				continue
			}
			t.Fatalf("step %d: %+v on %v: %v", step, changes, model, err)
		}
		got := files(t, r, id)
		if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
			t.Fatalf("step %d: files are %v, want %v", step, got, want)
		}
		replayed := maps.Clone(model)
		for _, ch := range c.Changes {
			if ch.Deleted {
				if _, ok := replayed[ch.Path]; !ok {
					t.Errorf("step %d: %s reported as deleted but was not there", step, ch.Path)
				}
				delete(replayed, ch.Path)
			} else {
				replayed[ch.Path] = got[ch.Path]
			}
		}
		if !reflect.DeepEqual(replayed, got) {
			t.Fatalf("step %d: the reported changes give %v, want %v", step, replayed, got)
		}
		head, model = id, got
	}
}

func TestCreateChangeset(t *testing.T) {
	r := newRepo(t)
	base := startMain(t, r, "a")
	missing := object.Change{Path: "b", Mode: object.ModeFile, ID: object.Sum(object.KindBlob, []byte("never uploaded"))}
	for name, n := range map[string]NewChange{
		"missing content": {Base: base, Changes: []object.Change{missing}},
		"no change":       {Base: base},
		"no effect":       {Base: base, Changes: []object.Change{remove("b")}},
		"rebase label":    {Base: base, Changes: []object.Change{remove("a")}, Labels: map[string]string{RebasedFromLabel: "x"}},
		"git label":       {Base: base, Changes: []object.Change{remove("a")}, Labels: map[string]string{GitCommitLabel: "x"}},
		"bad message":     {Base: base, Changes: []object.Change{remove("a")}, Message: "\xff"},
	} {
		if _, _, err := r.CreateChangeset(t.Context(), ada, n); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	unknown := NewChange{Base: object.Sum(object.KindChangeset, nil), Changes: []object.Change{remove("a")}}
	if _, _, err := r.CreateChangeset(t.Context(), ada, unknown); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown base: got %v, want ErrNotFound", err)
	}
}

func TestHistoryAndAncestry(t *testing.T) {
	r := newRepo(t)
	const n = 150
	line := []object.ID{startMain(t, r, "a")}
	for i := 1; i < n; i++ {
		line = append(line, commit(t, r, line[i-1], write(t, r, "a", fmt.Sprint(i))))
	}
	s := r.reader()
	for from := range n {
		for _, depth := range []int{0, from / 3, from / 2, max(from-1, 0), from, from + 1} {
			want := object.ID{}
			if depth <= from {
				want = line[depth]
			}
			if got, err := s.ancestorAt(t.Context(), line[from], int64(depth)); err != nil || got != want {
				t.Fatalf("ancestor of %d at %d is wrong: %v", from, depth, err)
			}
		}
	}
	side := commit(t, r, line[10], write(t, r, "b", ""))
	for id, want := range map[object.ID]bool{line[0]: true, line[n-1]: true, side: false} {
		if got, err := s.contains(t.Context(), line[n-1], id); err != nil || got != want {
			t.Errorf("contains returned %v, %v, want %v", got, err, want)
		}
	}
	if _, _, _, err := r.History(t.Context(), line[0], 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("History with a limit of 0 returned %v, want ErrInvalid", err)
	}
	for _, limit := range []int{1, 32, 33, 40, n - 1, n, n + 1} {
		var got []object.ID
		for next := line[n-1]; !next.IsZero(); {
			ids, changesets, after, err := r.History(t.Context(), next, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(ids) > limit || len(changesets) != len(ids) {
				t.Fatalf("History returned %d IDs and %d changesets for a limit of %d", len(ids), len(changesets), limit)
			}
			got, next = append(got, ids...), after
		}
		slices.Reverse(got)
		if !slices.Equal(got, line) {
			t.Errorf("history in pages of %d differs from the %d changesets made", limit, n)
		}
	}
}

// fileHistory reads every page of a file's history. It returns the changesets
// and the size of each page.
func fileHistory(t *testing.T, r *Repo, head object.ID, path string, limit int) (all []object.ID, pages []int) {
	t.Helper()
	for next := head; !next.IsZero(); {
		ids, changesets, after, err := r.FileHistory(t.Context(), next, path, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) > limit || len(changesets) != len(ids) {
			t.Fatalf("FileHistory returned %d IDs and %d changesets for a limit of %d", len(ids), len(changesets), limit)
		}
		all, pages, next = append(all, ids...), append(pages, len(ids)), after
	}
	return all, pages
}

func TestFileHistory(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "dir/b")
	edited := commit(t, r, first, write(t, r, "a", "2"))
	other := commit(t, r, edited, write(t, r, "dir/b", "2"))
	deleted := commit(t, r, other, remove("a"))
	folder := commit(t, r, deleted, write(t, r, "a/c", ""))
	again := commit(t, r, folder, remove("a/c"), write(t, r, "a", "3"))
	script := write(t, r, "a", "3")
	script.Mode = object.ModeExecutable
	head := commit(t, r, again, script)

	for path, want := range map[string][]object.ID{
		"a":     {head, again, deleted, edited, first},
		"dir/b": {other, first},
		"a/c":   {again, folder},
		"dir":   nil, // only files have a history
		"never": nil,
	} {
		for _, limit := range []int{1, 2, 100} {
			if got, _ := fileHistory(t, r, head, path, limit); !slices.Equal(got, want) {
				t.Errorf("history of %s in pages of %d is %v, want %v", path, limit, got, want)
			}
		}
	}
	if got, _ := fileHistory(t, r, other, "a", 100); !slices.Equal(got, []object.ID{edited, first}) {
		t.Errorf("history from an older changeset is %v", got)
	}

	for name, call := range map[string]struct {
		path  string
		limit int
	}{"no limit": {"a", 0}, "no path": {"", 1}, "bad path": {"../a", 1}} {
		if _, _, _, err := r.FileHistory(t.Context(), head, call.path, call.limit); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	unknown := object.Sum(object.KindChangeset, nil)
	if _, _, _, err := r.FileHistory(t.Context(), unknown, "a", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown changeset: got %v, want ErrNotFound", err)
	}
}

// TestLongFileHistory checks that a call stops searching at some point, and says
// where to continue even if it found nothing.
func TestLongFileHistory(t *testing.T) {
	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	first := startMain(t, r, "rare", "busy")
	line := []object.ID{first}
	for i := range 2*maxSearched + 10 {
		line = append(line, commit(t, r, line[i], write(t, r, "busy", fmt.Sprint(i))))
	}
	head := line[len(line)-1]
	got, pages := fileHistory(t, r, head, "rare", 5)
	if !slices.Equal(got, []object.ID{first}) || !slices.Equal(pages, []int{0, 0, 1}) {
		t.Errorf("history is %v in pages of %v, want only the first changeset on the third page", got, pages)
	}
	slices.Reverse(line)
	if got, _ := fileHistory(t, r, head, "busy", 7); !slices.Equal(got, line) {
		t.Errorf("got %d changesets in pages of 7, want all %d", len(got), len(line))
	}

	// Only the changeset that the request names may be unknown. One that is
	// missing further back is damage.
	r = openRepo(t, blobs, refs) // with nothing in its cache
	r.blobs = altered{r.blobs, map[string][]byte{objectKey(object.KindChangeset, line[parallel]): nil}}
	if _, _, _, err := r.FileHistory(t.Context(), head, "rare", 1); !errors.Is(err, ErrDamaged) || errors.Is(err, ErrNotFound) {
		t.Errorf("with a missing changeset: got %v, want ErrDamaged", err)
	}
	// Once a page is full, nothing further back is read.
	if ids, _, next, err := r.FileHistory(t.Context(), head, "busy", 1); err != nil || !slices.Equal(ids, line[:1]) || next != line[1] {
		t.Errorf("a full page is %v, next %v, %v", ids, next, err)
	}
}

func TestBlobs(t *testing.T) {
	r := newRepo(t)
	random := make([]byte, 3<<20)
	for i := range random {
		random[i] = byte(rand.Int())
	}
	for _, content := range [][]byte{{}, []byte("x"), random, bytes.Repeat([]byte("abc"), 2<<20)} {
		id := object.Sum(object.KindBlob, content)
		size := int64(len(content))
		if missing, err := r.MissingBlobs(t.Context(), []object.ID{id}); err != nil || len(missing) != 1 {
			t.Errorf("before: missing %v, %v", missing, err)
		}
		for name, err := range map[string]error{
			"wrong ID":  r.PutBlob(t.Context(), object.Sum(object.KindBlob, []byte("other")), size, bytes.NewReader(content)),
			"too long":  r.PutBlob(t.Context(), id, size-1, bytes.NewReader(content)),
			"too short": r.PutBlob(t.Context(), id, size+1, bytes.NewReader(content)),
		} {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: got %v, want ErrInvalid", name, err)
			}
		}
		if err := r.PutBlob(t.Context(), id, size, bytes.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		// Storing it again the other way must leave it readable.
		if ids, err := r.PutBlobs(t.Context(), [][]byte{content}); err != nil || ids[0] != id {
			t.Fatalf("PutBlobs returned %v, %v", ids, err)
		}
		if missing, err := r.MissingBlobs(t.Context(), []object.ID{id}); err != nil || len(missing) != 0 {
			t.Errorf("after: missing %v, %v", missing, err)
		}
		gotSize, rc, err := r.OpenBlob(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		if err := errors.Join(err, rc.Close()); err != nil || gotSize != size || !bytes.Equal(got, content) {
			t.Errorf("read back %d bytes of %d: %v", len(got), size, err)
		}
	}
	if err := r.PutBlob(t.Context(), object.ID{}, r.service.options.MaxBlobSize+1, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a file over the limit gave %v, want ErrInvalid", err)
	}
}

// altered is a blob store that returns other content for some keys than was
// stored. Content of nil means that there is none.
type altered struct {
	blobstore.Store
	contents map[string][]byte
}

func (a altered) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	content, ok := a.contents[key]
	switch {
	case !ok:
		return a.Store.Get(ctx, key)
	case content == nil:
		return nil, blobstore.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// TestDamagedData checks that damaged data and missing data are told apart from
// mistakes in the request.
func TestDamagedData(t *testing.T) {
	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	first := startMain(t, r, "dir/a")
	mine := commit(t, r, first, write(t, r, "dir/a", "x"))
	_, c, err := r.Resolve(t.Context(), MainRef)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := r.Directory(t.Context(), c, "dir")
	if err != nil {
		t.Fatal(err)
	}
	blob := object.Sum(object.KindBlob, []byte("original dir/a"))
	large := pack(bytes.Repeat([]byte("large"), 1<<20))

	readFile := func(r *Repo) error {
		_, _, rc, err := r.OpenFile(t.Context(), c, "dir/a")
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, rc)
		return errors.Join(err, rc.Close())
	}
	readDir := func(r *Repo) error { _, _, err := r.Directory(t.Context(), c, "dir"); return err }
	resolve := func(revision string) func(*Repo) error {
		return func(r *Repo) error { _, _, err := r.Resolve(t.Context(), revision); return err }
	}
	history := func(r *Repo) error { _, _, _, err := r.History(t.Context(), mine, 5); return err }
	landing := func(r *Repo) error {
		_, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: mine, RequestID: "r"})
		return err
	}

	creating := func(r *Repo) error { _, err := r.CreateRef(t.Context(), ada, "release", first); return err }

	blobKey, dirKey, firstKey := objectKey(object.KindBlob, blob), objectKey(object.KindTree, dir), objectKey(object.KindChangeset, first)
	for name, tt := range map[string]struct {
		key     string
		content []byte
		do      func(*Repo) error
		want    error
	}{
		"file with other content":          {blobKey, pack([]byte("other")), readFile, ErrDamaged},
		"file that is cut off":             {blobKey, large[:len(large)/2], readFile, ErrDamaged},
		"file without content":             {blobKey, []byte{}, readFile, ErrDamaged},
		"file is missing":                  {blobKey, nil, readFile, ErrDamaged},
		"directory with other content":     {dirKey, pack([]byte("other")), readDir, ErrDamaged},
		"directory is missing":             {dirKey, nil, readDir, ErrDamaged},
		"changeset of a ref is missing":    {firstKey, nil, resolve(MainRef), ErrDamaged},
		"changeset in a request":           {firstKey, nil, resolve(first.String()), ErrNotFound},
		"new ref to a damaged changeset":   {firstKey, pack([]byte("other")), creating, ErrDamaged},
		"parent is missing":                {firstKey, nil, history, ErrDamaged},
		"ancestry is missing":              {ancestryKey(mine), nil, landing, ErrDamaged},
		"ancestry is not JSON":             {ancestryKey(mine), pack([]byte("other")), landing, ErrDamaged},
		"copy that is not an ID":           {copyKey(MainRef, mine), pack([]byte("other")), landing, ErrDamaged},
		"land record that is not a record": {landKey(MainRef, "r"), pack([]byte("other")), landing, ErrDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			r := openRepo(t, blobs, refs) // with nothing in its cache
			r.blobs = altered{r.blobs, map[string][]byte{tt.key: tt.content}}
			if err := tt.do(r); !errors.Is(err, tt.want) || errors.Is(err, ErrInvalid) || errors.Is(err, object.ErrInvalid) {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
}

// TestReadIsCutOff checks that losing the connection to the store in the middle
// of a file is not taken for damage, because trying again helps.
func TestReadIsCutOff(t *testing.T) {
	stored := pack(bytes.Repeat([]byte("large"), 1<<20))
	for _, n := range []int{0, len(stored) / 2} {
		rc := io.NopCloser(io.MultiReader(bytes.NewReader(stored[:n]), iotest.ErrReader(io.ErrUnexpectedEOF)))
		_, content, err := openStored(object.ID{}, rc)
		if err == nil {
			_, err = io.Copy(io.Discard, content)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrDamaged) {
			t.Errorf("after %d bytes: got %v, want ErrUnexpectedEOF", n, err)
		}
	}
}

func TestRepoNames(t *testing.T) {
	for name, ok := range map[string]bool{
		"a": true, "a-b_c.d": true, "0": true, strings.Repeat("a", 100): true,
		"": false, ".a": false, "-a": false, "A": false, "a/b": false, "a b": false, "é": false, strings.Repeat("a", 101): false,
	} {
		if err := ValidateRepoName(name); (err == nil) != ok {
			t.Errorf("ValidateRepoName(%q) returned %v", name, err)
		}
	}
}

// TestReady checks that a repository need not exist, and that both stores count.
func TestReady(t *testing.T) {
	blobs, refs := newStores(t)
	down := errors.New("down")
	for name, tt := range map[string]struct {
		blobs blobFactory
		refs  refFactory
		want  error
	}{
		"both answer": {blobs, refs, nil},
		"no blobs":    {func(string) (blobstore.Store, error) { return nil, down }, refs, down},
		"no refs":     {blobs, func(string) (refstore.Store, error) { return nil, down }, down},
	} {
		s, err := NewService(Options{Blobs: tt.blobs, Refs: tt.refs})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Ready(t.Context(), "nothing-here"); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", name, err, tt.want)
		}
	}
}

func TestNewServiceDefaults(t *testing.T) {
	blobs, refs := newStores(t)
	if _, err := NewService(Options{Blobs: blobs}); err == nil {
		t.Error("NewService accepted no ref stores")
	}
	s, err := NewService(Options{Blobs: blobs, Refs: refs})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MaxBlobSize(); got != 2<<30 {
		t.Errorf("the largest file is %d bytes, want 2 GiB", got)
	}
}
