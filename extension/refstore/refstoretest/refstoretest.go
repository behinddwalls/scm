// Package refstoretest holds the tests that every refstore.Store must pass.
package refstoretest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

// Run tests a Store. It calls open for each test, which must return a function
// that gives the Store for any repository, all of them empty and sharing one
// database. Clean up through t.Cleanup.
func Run(t *testing.T, open func(t *testing.T) func(repo string) refstore.Store) {
	tests := []struct {
		name string
		run  func(t *testing.T, s refstore.Store)
	}{
		{"CreateAndGet", testCreateAndGet},
		{"Update", testUpdate},
		{"UpdateMismatch", testUpdateMismatch},
		{"List", testList},
		{"InvalidLimit", testInvalidLimit},
		{"InvalidName", testInvalidName},
		{"CancelledContext", testCancelledContext},
		{"ConcurrentCreates", testConcurrentCreates},
		{"ConcurrentUpdates", testConcurrentUpdates},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.run(t, open(t)("repo")) })
	}
	t.Run("RepositoriesAreSeparate", func(t *testing.T) { testSeparate(t, open(t)) })
}

func ref(name string, version int64) refstore.Ref {
	content := fmt.Sprintf("%s at %d", name, version)
	return refstore.Ref{
		Name:      name,
		Version:   version,
		Changeset: object.Sum(object.KindChangeset, []byte(content)),
		Entry:     []byte("entry\x00\xff " + content),
	}
}

func testCreateAndGet(t *testing.T, s refstore.Store) {
	if _, err := s.Get(t.Context(), "main"); !errors.Is(err, refstore.ErrNotFound) {
		t.Errorf("Get of a missing ref returned %v, want ErrNotFound", err)
	}
	deleted := ref("gone", 1<<40)
	deleted.Deleted = true
	names := []refstore.Ref{
		ref("main", 1),
		ref("Main", 2), // names that differ only by case are different refs
		ref("git/é#1", 3),
		ref(strings.Repeat("n", 255), 4),
		deleted,
		{Name: "bare", Version: 1},
		{Name: "long", Version: 1, Entry: bytes.Repeat([]byte{0xff}, refstore.MaxEntryLen)},
	}
	for _, r := range names {
		mustCreate(t, s, r)
	}
	for _, r := range names {
		expect(t, s, r)
	}
	if err := s.Create(t.Context(), ref("main", 9)); !errors.Is(err, refstore.ErrAlreadyExists) {
		t.Errorf("second Create returned %v, want ErrAlreadyExists", err)
	}
	if err := s.Create(t.Context(), ref("gone", 9)); !errors.Is(err, refstore.ErrAlreadyExists) {
		t.Errorf("Create of a deleted ref returned %v, want ErrAlreadyExists", err)
	}
	expect(t, s, names[0])
	expect(t, s, deleted)
}

func testUpdate(t *testing.T, s refstore.Store) {
	mustCreate(t, s, ref("main", 1))
	mustCreate(t, s, ref("other", 1))

	// The caller chooses the versions, so they need not be consecutive.
	next := ref("main", 5)
	mustUpdate(t, s, next, 1)
	expect(t, s, next)

	next = refstore.Ref{Name: "main", Version: 6, Deleted: true}
	mustUpdate(t, s, next, 5)
	expect(t, s, next)

	next = ref("main", 7)
	mustUpdate(t, s, next, 6)
	expect(t, s, next)

	expect(t, s, ref("other", 1))
}

func testUpdateMismatch(t *testing.T, s refstore.Store) {
	mustCreate(t, s, ref("main", 3))
	for _, old := range []int64{0, 2, 4} {
		if err := s.Update(t.Context(), ref("main", 9), old); !errors.Is(err, refstore.ErrVersionMismatch) {
			t.Errorf("Update from version %d returned %v, want ErrVersionMismatch", old, err)
		}
	}
	expect(t, s, ref("main", 3))
	if err := s.Update(t.Context(), ref("missing", 1), 0); !errors.Is(err, refstore.ErrVersionMismatch) {
		t.Errorf("Update of a missing ref returned %v, want ErrVersionMismatch", err)
	}
	if _, err := s.Get(t.Context(), "missing"); !errors.Is(err, refstore.ErrNotFound) {
		t.Errorf("a failed Update created the ref: %v", err)
	}
}

func testList(t *testing.T, s refstore.Store) {
	// In byte order. Most collations would sort these differently.
	names := []string{"B", "a", "a%", "a-b", "a/b", "a/c", "aB", "a_b", "ab", "é"}
	for i := range names {
		mustCreate(t, s, ref(names[len(names)-1-i], 1))
	}
	deleted := ref("a/b", 2)
	deleted.Deleted = true
	mustUpdate(t, s, deleted, 1)

	for _, tt := range []struct {
		prefix, after string
		limit         int
		want          []string
	}{
		{"", "", 100, names},
		{"", "", 3, names[:3]},
		{"", "a/b", 3, names[5:8]},
		{"a/", "", 100, []string{"a/b", "a/c"}},
		{"a/", "a/b", 100, []string{"a/c"}},
		{"a", "aB", 1, []string{"a_b"}},
		{"a%", "", 100, []string{"a%"}},  // not a wildcard
		{"a_", "", 100, []string{"a_b"}}, // not a wildcard
		{"a/", "ab", 100, nil},           // after is past the prefix
		{"a/", "B", 1, []string{"a/b"}},  // after is before the prefix
		{"a", "a", 1, []string{"a%"}},    // after is itself left out
		{"zzz", "", 100, nil},
	} {
		refs, err := s.List(t.Context(), tt.prefix, tt.after, tt.limit)
		if err != nil {
			t.Errorf("List(%q, %q, %d): %v", tt.prefix, tt.after, tt.limit, err)
			continue
		}
		var got []string
		for _, r := range refs {
			got = append(got, r.Name)
			if r.Name == "a/b" && !same(r, deleted) {
				t.Errorf("List returned %+v, want %+v", r, deleted)
			}
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("List(%q, %q, %d) returned %q, want %q", tt.prefix, tt.after, tt.limit, got, tt.want)
		}
	}
}

func testInvalidLimit(t *testing.T, s refstore.Store) {
	mustCreate(t, s, ref("main", 1))
	for _, limit := range []int{0, -1} {
		if refs, err := s.List(t.Context(), "", "", limit); !errors.Is(err, refstore.ErrInvalidLimit) {
			t.Errorf("List with limit %d returned %d refs, %v, want ErrInvalidLimit", limit, len(refs), err)
		}
	}
}

func testInvalidName(t *testing.T, s refstore.Store) {
	for _, name := range []string{"", "/a", "a/", "a//b", "a/../b", "a b", "a\n", "\xff", strings.Repeat("n", 256), object.Sum(object.KindChangeset, nil).String()} {
		if _, err := s.Get(t.Context(), name); !errors.Is(err, refstore.ErrInvalidName) {
			t.Errorf("Get(%.20q) returned %v, want ErrInvalidName", name, err)
		}
		if err := s.Create(t.Context(), ref(name, 1)); !errors.Is(err, refstore.ErrInvalidName) {
			t.Errorf("Create(%.20q) returned %v, want ErrInvalidName", name, err)
		}
		if err := s.Update(t.Context(), ref(name, 2), 1); !errors.Is(err, refstore.ErrInvalidName) {
			t.Errorf("Update(%.20q) returned %v, want ErrInvalidName", name, err)
		}
	}
	for _, bound := range []string{"\xff", "a\x00"} {
		if _, err := s.List(t.Context(), bound, "", 1); !errors.Is(err, refstore.ErrInvalidName) {
			t.Errorf("List with prefix %q returned %v, want ErrInvalidName", bound, err)
		}
		if _, err := s.List(t.Context(), "", bound, 1); !errors.Is(err, refstore.ErrInvalidName) {
			t.Errorf("List after %q returned %v, want ErrInvalidName", bound, err)
		}
	}
	// Text that could not be a name is still a valid bound.
	if _, err := s.List(t.Context(), "a//", " ", 1); err != nil {
		t.Errorf("List: %v", err)
	}
}

func testCancelledContext(t *testing.T, s refstore.Store) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Create(ctx, ref("main", 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("Create returned %v, want context.Canceled", err)
	}
	if _, err := s.Get(t.Context(), "main"); !errors.Is(err, refstore.ErrNotFound) {
		t.Errorf("a cancelled Create took effect: %v", err)
	}
}

func testConcurrentCreates(t *testing.T, s refstore.Store) {
	var created atomic.Int64
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			err := s.Create(t.Context(), ref("main", int64(i+1)))
			if err == nil {
				created.Add(1)
			} else if !errors.Is(err, refstore.ErrAlreadyExists) {
				t.Errorf("Create: %v", err)
			}
		})
	}
	wg.Wait()
	if n := created.Load(); n != 1 {
		t.Errorf("%d of 16 concurrent Creates succeeded, want 1", n)
	}
}

// testConcurrentUpdates moves one ref from many goroutines, as landing does.
// If two updates from the same version ever both succeed, a landed change has
// been lost.
func testConcurrentUpdates(t *testing.T, s refstore.Store) {
	const workers, each = 8, 10
	mustCreate(t, s, ref("main", 1))
	var mu sync.Mutex
	winners := map[int64]int{} // version moved from, to worker
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for done := 0; done < each; {
				current, err := s.Get(t.Context(), "main")
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				if !same(current, ref("main", current.Version)) {
					t.Errorf("Get returned a mix of two versions: %+v", current)
				}
				err = s.Update(t.Context(), ref("main", current.Version+1), current.Version)
				if errors.Is(err, refstore.ErrVersionMismatch) {
					continue
				}
				if err != nil {
					t.Errorf("Update: %v", err)
					return
				}
				done++
				mu.Lock()
				if other, taken := winners[current.Version]; taken {
					t.Errorf("workers %d and %d both moved the ref from version %d", other, w, current.Version)
				}
				winners[current.Version] = w
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	expect(t, s, ref("main", 1+workers*each))
}

func testSeparate(t *testing.T, store func(repo string) refstore.Store) {
	one, two := store("one"), store("two")
	mustCreate(t, one, ref("main", 1))
	if _, err := two.Get(t.Context(), "main"); !errors.Is(err, refstore.ErrNotFound) {
		t.Errorf("Get from another repository returned %v, want ErrNotFound", err)
	}
	if err := two.Update(t.Context(), ref("main", 2), 1); !errors.Is(err, refstore.ErrVersionMismatch) {
		t.Errorf("Update from another repository returned %v, want ErrVersionMismatch", err)
	}
	if refs, err := two.List(t.Context(), "", "", 10); err != nil || len(refs) != 0 {
		t.Errorf("List from another repository returned %v, %v", refs, err)
	}
	mustCreate(t, two, ref("main", 7))
	expect(t, one, ref("main", 1))
}

// same treats a nil and an empty Entry as equal, because databases do not keep
// the difference.
func same(a, b refstore.Ref) bool {
	return a.Name == b.Name && a.Version == b.Version && a.Changeset == b.Changeset &&
		a.Deleted == b.Deleted && string(a.Entry) == string(b.Entry)
}

func mustCreate(t *testing.T, s refstore.Store, r refstore.Ref) {
	t.Helper()
	if err := s.Create(t.Context(), r); err != nil {
		t.Fatalf("Create(%q): %v", r.Name, err)
	}
}

func mustUpdate(t *testing.T, s refstore.Store, r refstore.Ref, old int64) {
	t.Helper()
	if err := s.Update(t.Context(), r, old); err != nil {
		t.Fatalf("Update(%q) from %d to %d: %v", r.Name, old, r.Version, err)
	}
}

func expect(t *testing.T, s refstore.Store, want refstore.Ref) {
	t.Helper()
	if got, err := s.Get(t.Context(), want.Name); err != nil || !same(got, want) {
		t.Errorf("Get(%q) returned %+v, %v, want %+v", want.Name, got, err, want)
	}
}
