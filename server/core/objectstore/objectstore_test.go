package objectstore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

func newObjects(t *testing.T) *Objects {
	t.Helper()
	blobs, refs := teststores.New(t)
	stores, err := repository.NewOpener(blobs, refs, tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	r, err := stores.Open("test")
	if err != nil {
		t.Fatal(err)
	}
	return New(r, NewCache())
}

func remove(path string) object.Change { return object.Change{Path: path, Deleted: true} }

// files returns the ID of every file below a directory, by path.
func files(t *testing.T, o *Objects, root object.ID) map[string]object.ID {
	t.Helper()
	s := o.Reader()
	out := map[string]object.ID{}
	var walk func(tree object.ID, prefix string)
	walk = func(tree object.ID, prefix string) {
		dir, err := s.Tree(t.Context(), tree)
		if err != nil {
			t.Fatal(err)
		}
		if len(dir.Entries) == 0 && prefix != "" {
			t.Errorf("directory %s is empty", prefix)
		}
		for _, e := range dir.Entries {
			if e.Mode == object.ModeDir {
				walk(e.ID, prefix+e.Name+"/")
			} else {
				out[prefix+e.Name] = e.ID
			}
		}
	}
	walk(root, "")
	return out
}

func TestApply(t *testing.T) {
	o := newObjects(t)
	put := func(path, text string) object.Change {
		return object.Change{Path: path, Mode: object.ModeFile, ID: object.Sum(object.KindBlob, []byte(text))}
	}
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
			w := o.Writer(t.Context())
			root, _, err := w.Apply(t.Context(), object.ID{}, start)
			if err != nil {
				t.Fatal(err)
			}
			root, effective, err := w.Apply(t.Context(), root, tt.changes)
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" {
				if !errors.Is(err, entity.ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("got error %v, want entity.ErrInvalid with %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := files(t, o, root)
			if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, tt.want) {
				t.Errorf("files are %q, want %q", paths, tt.want)
			}
			for path, id := range got {
				if id != put(path, path).ID {
					t.Errorf("%s has other content", path)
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

func TestAncestry(t *testing.T) {
	o := newObjects(t)
	commit := func(message string, parents ...object.ID) object.ID {
		t.Helper()
		w := o.Writer(t.Context())
		tree, _, err := w.Apply(t.Context(), object.ID{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		id, err := w.SaveChangeset(t.Context(), object.Changeset{Tree: tree, Parents: parents, Message: message})
		if err := errors.Join(err, w.Flush()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const n = 150
	line := []object.ID{commit("0")}
	for i := 1; i < n; i++ {
		line = append(line, commit(fmt.Sprint(i), line[i-1]))
	}
	s := o.Reader()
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
	side := commit("side", line[10])
	for id, want := range map[object.ID]bool{line[0]: true, line[n-1]: true, side: false} {
		if got, err := s.Contains(t.Context(), line[n-1], id); err != nil || got != want {
			t.Errorf("Contains returned %v, %v, want %v", got, err, want)
		}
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
		if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, entity.ErrDamaged) {
			t.Errorf("after %d bytes: got %v, want ErrUnexpectedEOF", n, err)
		}
	}
}
