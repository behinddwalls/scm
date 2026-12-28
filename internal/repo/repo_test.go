package repo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func TestDamagedObjects(t *testing.T) {
	r := newRepo(t)
	blob, tree := object.Sum(object.KindBlob, []byte("right")), object.Sum(object.KindTree, []byte("right"))
	stored := pack([]byte("wrong"))
	for _, key := range []string{objectKey(object.KindBlob, blob), objectKey(object.KindTree, tree)} {
		if err := r.blobs.Put(t.Context(), key, bytes.NewReader(stored)); err != nil {
			t.Fatal(err)
		}
	}
	_, rc, err := r.OpenBlob(t.Context(), blob)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("reading a damaged file gave %v", err)
	}
	if _, err := r.Tree(t.Context(), tree); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("reading a damaged tree gave %v", err)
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
