package controller_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// TestApplyRandomly checks apply against a plain map of paths, and that the
// changes it reports lead from the old files to the new ones.
func TestApplyRandomly(t *testing.T) {
	r := testrepo.New(t)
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
	head := r.Commit(object.ID{}, r.Write("a", "start"))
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
				changes = append(changes, testrepo.Remove(path))
			} else {
				changes = append(changes, r.Write(path, fmt.Sprint("text ", rng.IntN(5))))
				// If this replaces a directory, delete what is in it, or not.
				for below := range model {
					if strings.HasPrefix(below, path+"/") && !used[below] && !leave {
						used[below] = true
						changes = append(changes, testrepo.Remove(below))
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
		c, err := r.Changesets.Create(t.Context(), entity.CreateChangesetRequest{Repo: testrepo.Name, By: testrepo.Ada, Base: head, Changes: changes})
		if !valid {
			if !errors.Is(err, entity.ErrInvalid) {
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
		got := r.Contents(c.ID)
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
		head, model = c.ID, got
	}
}

func TestCreateChangeset(t *testing.T) {
	r := testrepo.New(t)
	base := r.StartMain("a")
	missing := object.Change{Path: "b", Mode: object.ModeFile, ID: object.Sum(object.KindBlob, []byte("never uploaded"))}
	for name, n := range map[string]entity.CreateChangesetRequest{
		"missing content": {Repo: testrepo.Name, By: testrepo.Ada, Base: base, Changes: []object.Change{missing}},
		"no change":       {Repo: testrepo.Name, By: testrepo.Ada, Base: base},
		"no effect":       {Repo: testrepo.Name, By: testrepo.Ada, Base: base, Changes: []object.Change{testrepo.Remove("b")}},
		"rebase label":    {Repo: testrepo.Name, By: testrepo.Ada, Base: base, Changes: []object.Change{testrepo.Remove("a")}, Labels: map[string]string{entity.RebasedFromLabel: "x"}},
		"git label":       {Repo: testrepo.Name, By: testrepo.Ada, Base: base, Changes: []object.Change{testrepo.Remove("a")}, Labels: map[string]string{entity.GitCommitLabel: "x"}},
		"bad message":     {Repo: testrepo.Name, By: testrepo.Ada, Base: base, Changes: []object.Change{testrepo.Remove("a")}, Message: "\xff"},
	} {
		if _, err := r.Changesets.Create(t.Context(), n); !errors.Is(err, entity.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	unknown := entity.CreateChangesetRequest{Repo: testrepo.Name, By: testrepo.Ada, Base: object.Sum(object.KindChangeset, nil), Changes: []object.Change{testrepo.Remove("a")}}
	if _, err := r.Changesets.Create(t.Context(), unknown); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("unknown base: got %v, want ErrNotFound", err)
	}
}

// history returns the changesets from one back to the first, and checks that no page
// has more than limit.
func history(t *testing.T, r *testrepo.Repo, from object.ID, limit int) []object.ID {
	t.Helper()
	all, _ := pages(t, limit, from, func(req entity.HistoryRequest) ([]entity.Changeset, object.ID, error) {
		return r.Changesets.History(t.Context(), req)
	})
	return all
}

// fileHistory is history for one file. It also returns the size of each page.
func fileHistory(t *testing.T, r *testrepo.Repo, from object.ID, path string, limit int) (all []object.ID, sizes []int) {
	t.Helper()
	return pages(t, limit, from, func(req entity.HistoryRequest) ([]entity.Changeset, object.ID, error) {
		return r.Changesets.FileHistory(t.Context(), req, path)
	})
}

func pages(t *testing.T, limit int, from object.ID, read func(entity.HistoryRequest) ([]entity.Changeset, object.ID, error)) (all []object.ID, sizes []int) {
	t.Helper()
	for next := from; !next.IsZero(); {
		page, after, err := read(entity.HistoryRequest{Repo: testrepo.Name, From: next, PageSize: limit})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > limit {
			t.Fatalf("a page has %d changesets for a limit of %d", len(page), limit)
		}
		for _, c := range page {
			all = append(all, c.ID)
		}
		sizes, next = append(sizes, len(page)), after
	}
	return all, sizes
}

func TestHistory(t *testing.T) {
	r := testrepo.New(t)
	const n = 150
	line := []object.ID{r.StartMain("a")}
	for i := 1; i < n; i++ {
		line = append(line, r.Commit(line[i-1], r.Write("a", fmt.Sprint(i))))
	}
	for _, limit := range []int{1, 32, 33, 40, n - 1, n, n + 1} {
		got := history(t, r, line[n-1], limit)
		slices.Reverse(got)
		if !slices.Equal(got, line) {
			t.Errorf("history in pages of %d differs from the %d changesets made", limit, n)
		}
	}
	// Without a size, a page has 100. It starts at the revision if nothing else is
	// said.
	page, next, err := r.Changesets.History(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, Revision: line[n-1].String()})
	if err != nil || len(page) != 100 || page[0].ID != line[n-1] || next != line[n-101] {
		t.Errorf("a page of no size has %d changesets, next %s, %v", len(page), next, err)
	}
	for _, size := range []int{-1, 1001} {
		if _, _, err := r.Changesets.History(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: line[0], PageSize: size}); !errors.Is(err, entity.ErrInvalid) {
			t.Errorf("a page size of %d gave %v, want ErrInvalid", size, err)
		}
	}
}

func TestFileHistory(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "dir/b")
	edited := r.Commit(first, r.Write("a", "2"))
	other := r.Commit(edited, r.Write("dir/b", "2"))
	deleted := r.Commit(other, testrepo.Remove("a"))
	folder := r.Commit(deleted, r.Write("a/c", ""))
	again := r.Commit(folder, testrepo.Remove("a/c"), r.Write("a", "3"))
	script := r.Write("a", "3")
	script.Mode = object.ModeExecutable
	head := r.Commit(again, script)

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
	}{"bad limit": {"a", -1}, "no path": {"", 1}, "bad path": {"../a", 1}} {
		if _, _, err := r.Changesets.FileHistory(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: head, PageSize: call.limit}, call.path); !errors.Is(err, entity.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	unknown := object.Sum(object.KindChangeset, nil)
	if _, _, err := r.Changesets.FileHistory(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: unknown}, "a"); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("unknown changeset: got %v, want ErrNotFound", err)
	}
}

// TestLongFileHistory checks that a call stops searching at some point, and says
// where to continue even if it found nothing.
func TestLongFileHistory(t *testing.T) {
	blobs, refs := teststores.New(t)
	r := testrepo.Open(t, blobs, refs)
	first := r.StartMain("rare", "busy")
	line := []object.ID{first}
	for i := range 2*controller.MaxSearched + 10 {
		line = append(line, r.Commit(line[i], r.Write("busy", fmt.Sprint(i))))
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
	r = testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store {
		return altered{s, map[string][]byte{objectKey(object.KindChangeset, line[32]): nil}}
	}), refs)
	if _, _, err := r.Changesets.FileHistory(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: head}, "rare"); !errors.Is(err, entity.ErrDamaged) || errors.Is(err, entity.ErrNotFound) {
		t.Errorf("with a missing changeset: got %v, want ErrDamaged", err)
	}
	// Once a page is full, nothing further back is read.
	page, next, err := r.Changesets.FileHistory(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: head, PageSize: 1}, "busy")
	if err != nil || len(page) != 1 || page[0].ID != head || next != line[1] {
		t.Errorf("a full page is %v, next %v, %v", page, next, err)
	}
}
