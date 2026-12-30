package controller_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

func TestLand(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "b")

	// Nothing else has landed, so the changeset lands as it is.
	mine := r.Commit(first, r.Write("a", "mine"))
	if got := r.Land(mine, "one"); got.Changeset != mine || got.Version != 2 {
		t.Errorf("got %+v, want %s at version 2", got, mine)
	}
	// A change to another file is rebased.
	theirs := r.Commit(first, r.Write("b", "theirs"))
	got := r.Land(theirs, "two")
	if got.Changeset == theirs || got.Version != 3 || r.Main() != got.Changeset {
		t.Errorf("got %+v, want a rebased changeset at version 3", got)
	}
	if f := r.Contents(got.Changeset); f["a"] != "mine" || f["b"] != "theirs" {
		t.Errorf("files after both landed: %v", f)
	}
	if c := r.Changeset(got.Changeset); !slices.Equal(c.Parents, []object.ID{mine}) || c.Labels[entity.RebasedFromLabel] != theirs.String() {
		t.Errorf("rebased changeset is %+v", c)
	}
	// Landing something that is already there changes nothing.
	if again := r.Land(mine, "three"); again.Changeset != mine || again.Version != 3 {
		t.Errorf("landing an ancestor gave %+v", again)
	}
}

func TestLandConflicts(t *testing.T) {
	for _, tt := range []struct {
		name         string
		theirs, mine func(*testrepo.Repo) []object.Change
		conflicts    []string
	}{
		{"same file", edit("a", "x"), edit("a", "y"), []string{"a"}},
		{"same result", edit("a", "x"), edit("a", "x"), nil},
		{"both delete", del("a"), del("a"), nil},
		{"edit deleted", del("a"), edit("a", "y"), []string{"a"}},
		{"delete edited", edit("a", "x"), del("a"), []string{"a"}},
		{"both add", edit("new", "x"), edit("new", "y"), []string{"new"}},
		{"neighbours", edit("d/x", "x"), edit("d/y", "y"), nil},
		{"file over new directory", edit("n/x", "x"), edit("n", "y"), []string{"n"}},
		{"directory over new file", edit("n", "x"), edit("n/y", "y"), []string{"n"}},
		{"file over changed directory", edit("d/new", "x"), all(del("d/e"), edit("d", "y")), []string{"d"}},
		{"edit in replaced directory", all(del("d/e"), edit("d", "x")), edit("d/e", "y"), []string{"d/e"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := testrepo.New(t)
			first := r.StartMain("a", "d/e", "z")
			theirs := r.Commit(first, tt.theirs(r)...)
			mine := r.Commit(first, tt.mine(r)...)
			r.Land(theirs, "theirs")
			got := r.Land(mine, "mine")
			if !slices.Equal(got.Conflicts, tt.conflicts) {
				t.Errorf("conflicts are %q, want %q", got.Conflicts, tt.conflicts)
			}
			if len(tt.conflicts) == 0 {
				return
			}
			if got.Head != theirs || r.Main() != theirs {
				t.Errorf("a conflict moved main or named the wrong head: %+v", got)
			}
			// The request ID was not used up.
			fixed := r.Commit(theirs, r.Write("z", "fixed"))
			if got := r.Land(fixed, "mine"); got.Changeset != fixed {
				t.Errorf("landing after a conflict gave %+v", got)
			}
		})
	}
}

func edit(path, text string) func(*testrepo.Repo) []object.Change {
	return func(r *testrepo.Repo) []object.Change { return []object.Change{r.Write(path, text)} }
}

func del(path string) func(*testrepo.Repo) []object.Change {
	return func(*testrepo.Repo) []object.Change { return []object.Change{testrepo.Remove(path)} }
}

func all(parts ...func(*testrepo.Repo) []object.Change) func(*testrepo.Repo) []object.Change {
	return func(r *testrepo.Repo) (changes []object.Change) {
		for _, part := range parts {
			changes = append(changes, part(r)...)
		}
		return changes
	}
}

func TestLandStack(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "b")
	one := r.Commit(first, r.Write("a", "1"))
	two := r.Commit(one, r.Write("a", "2"))
	r.Land(r.Commit(first, r.Write("b", "other")), "other")

	got := r.Land(two, "stack")
	if f := r.Contents(got.Changeset); f["a"] != "2" || f["b"] != "other" {
		t.Errorf("files are %v", f)
	}
	if ids := history(t, r, got.Changeset, 10); len(ids) != 4 {
		t.Errorf("history has %d changesets, want 4", len(ids))
	}
}

// TestLandStackOneByOne lands a stack from its originals, after the first of
// them landed as a rebased copy that has since been changed by others.
func TestLandStackOneByOne(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "b")
	one := r.Commit(first, r.Write("a", "1"))
	two := r.Commit(one, r.Write("b", "2"))
	three := r.Commit(two, r.Write("c", "3"))
	r.Land(r.Commit(first, r.Write("x", "other")), "other")

	copied := r.Land(one, "one").Changeset
	r.Land(r.Commit(copied, r.Write("a", "changed since")), "since")
	got := r.Land(three, "three")
	want := map[string]string{"a": "changed since", "b": "2", "c": "3", "x": "other"}
	if f := r.Contents(got.Changeset); !maps.Equal(f, want) {
		t.Errorf("files are %v, want %v", f, want)
	}
	if got.Version != 5 {
		t.Errorf("main is at version %d, want 5", got.Version)
	}
	if ids := history(t, r, got.Changeset, 10); len(ids) != 6 {
		t.Errorf("history has %d changesets, want 6", len(ids))
	}
	// Two and three are both there now, as copies.
	if again := r.Land(three, "again"); again.Changeset != got.Changeset || again.Version != 5 {
		t.Errorf("landing the stack again gave %+v, want %+v", again, got)
	}
}

// TestLandWithoutSyncing keeps committing on top of the originals, long after
// one change by someone else made every land a rebased copy.
func TestLandWithoutSyncing(t *testing.T) {
	r := testrepo.New(t)
	tip := r.StartMain("a")
	r.Land(r.Commit(tip, r.Write("x", "other")), "other")
	const lands = controller.MaxStack + 5
	for i := range lands {
		text := fmt.Sprint(i)
		tip = r.Commit(tip, r.Write("a", text))
		got := r.Land(tip, text)
		if got.Version != int64(i+3) {
			t.Fatalf("land %d moved main to version %d", i, got.Version)
		}
		if f := r.Contents(got.Changeset); f["a"] != text || f["x"] != "other" {
			t.Fatalf("after land %d the files are %v", i, f)
		}
	}
}

// TestLandStackWhole checks that a stack lands completely or not at all: when
// one of its changesets is in conflict, and when storage fails half-way.
func TestLandStackWhole(t *testing.T) {
	const height = 5
	blobs, refs := teststores.New(t)
	calm := testrepo.Open(t, blobs, refs)
	first := calm.StartMain("shared")
	stack := func(name, last string) object.ID {
		tip := first
		for i := range height - 1 {
			tip = calm.Commit(tip, calm.Write(fmt.Sprintf("%s/%d", name, i), name))
		}
		return calm.Commit(tip, calm.Write(last, name))
	}
	calm.Land(calm.Commit(first, calm.Write("shared", "changed")), "other")

	head := calm.Main()
	got := calm.Land(stack("conflict", "shared"), "conflict")
	if !slices.Equal(got.Conflicts, []string{"shared"}) || calm.Main() != head {
		t.Errorf("a stack with a conflict at its tip gave %+v", got)
	}

	flaky := testrepo.OpenFlaky(t, blobs, refs, 0.1)
	failures := 0
	for n := range 10 {
		name := fmt.Sprint("stack", n)
		req := testrepo.Landing(stack(name, name+"/last"), name)
		for {
			_, err := flaky.Refs.Land(t.Context(), req)
			there := 0
			for path := range calm.Contents(calm.Main()) {
				if strings.HasPrefix(path, name+"/") {
					there++
				}
			}
			if there != height && (err == nil || there != 0) {
				t.Fatalf("%d of %d changesets landed, with error %v", there, height, err)
			}
			if err == nil {
				break
			}
			failures++
		}
	}
	if failures == 0 {
		t.Error("no land ever failed, so this tested nothing")
	}
}

// landingOn is a request to land a changeset on a ref other than main.
func landingOn(ref string, id object.ID, requestID string) entity.LandRequest {
	req := testrepo.Landing(id, requestID)
	req.Ref = ref
	return req
}

// TestLongRefNames uses the longest name allowed, in characters that take the
// most room, because names become part of blob keys.
func TestLongRefNames(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a")
	name := "É/" + strings.Repeat("é", 126)
	if _, err := r.Refs.Create(t.Context(), newRef(name, first)); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		id := r.Commit(first, r.Write(fmt.Sprint(i), "x"))
		if _, err := r.Refs.Land(t.Context(), landingOn(name, id, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLandRepeats(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "b")
	r.Land(r.Commit(first, r.Write("a", "x")), "other")
	mine := r.Commit(first, r.Write("b", "y"))
	want := r.Land(mine, "mine")
	r.Land(r.Commit(first, r.Write("c", "z")), "later")

	if got := r.Land(mine, "mine"); got.Changeset != want.Changeset || got.Version != want.Version {
		t.Errorf("repeat gave %+v, want %+v", got, want)
	}
	if ref, _ := r.Refs.Get(t.Context(), testrepo.Name, entity.MainRef); ref.Version != 4 {
		t.Errorf("main is at version %d, want 4", ref.Version)
	}
	_, err := r.Refs.Land(t.Context(), testrepo.Landing(first, "mine"))
	if !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("another changeset with the same request ID gave %v, want ErrInvalid", err)
	}
}

// TestLandAgain lands a changeset under a new request ID, after it landed as a
// copy and that copy was undone. Landing it again must not undo the undoing.
func TestLandAgain(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a", "b")
	r.Land(r.Commit(first, r.Write("b", "other")), "other")
	mine := r.Commit(first, r.Write("a", "mine"))
	landed := r.Land(mine, "mine").Changeset
	if landed == mine {
		t.Fatal("the changeset was not rebased, so this tests nothing")
	}
	head := r.Land(r.Commit(landed, r.Write("a", "original a")), "undo").Changeset

	if got := r.Land(mine, "again"); got.Changeset != landed || r.Main() != head {
		t.Errorf("landing again gave %+v and moved main to %s", got, r.Main())
	}
	// On another ref it has not landed.
	if _, err := r.Refs.Create(t.Context(), newRef("release", head)); err != nil {
		t.Fatal(err)
	}
	got, err := r.Refs.Land(t.Context(), landingOn("release", mine, "r"))
	if err != nil || r.Contents(got.Changeset)["a"] != "mine" {
		t.Errorf("landing on another ref gave %+v, %v", got, err)
	}
}

// readOnly is a blob store that nothing may write to.
type readOnly struct {
	blobstore.Store
	t *testing.T
}

func (s readOnly) Put(_ context.Context, key string, _ io.Reader) error {
	s.t.Errorf("wrote %s", key)
	return teststores.ErrInjected
}

// TestLandAfterNewerServer checks that a server leaves a ref alone if a newer
// one has moved it in a way that this one doesn't know.
func TestLandAfterNewerServer(t *testing.T) {
	blobs, refs := teststores.New(t)
	r := testrepo.Open(t, blobs, refs)
	base := r.StartMain("a")
	mine := r.Commit(base, r.Write("a", "x"))
	current, err := r.RefStore.Get(t.Context(), entity.MainRef)
	if err != nil {
		t.Fatal(err)
	}
	newer := refstore.Ref{Name: entity.MainRef, Version: 2, Changeset: base, Entry: []byte(`{"format": 2, "version": 2}`)}
	if err := r.RefStore.Update(t.Context(), newer, current.Version); err != nil {
		t.Fatal(err)
	}

	r = testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store { return readOnly{s, t} }), refs)
	if _, err := r.Refs.Land(t.Context(), testrepo.Landing(mine, "mine")); !errors.Is(err, entity.ErrUnknownFormat) {
		t.Errorf("landing gave %v, want ErrUnknownFormat", err)
	}
	if got, err := r.RefStore.Get(t.Context(), entity.MainRef); err != nil || !reflect.DeepEqual(got, newer) {
		t.Errorf("the ref is now %+v, %v", got, err)
	}
}

// hangingLog is a blob store that never answers when the first log entry is
// written after it is armed.
type hangingLog struct {
	blobstore.Store
	armed *atomic.Bool
	hangs chan struct{} // closed when it does
}

func (h hangingLog) Put(ctx context.Context, key string, r io.Reader) error {
	if strings.HasPrefix(key, "reflog/") && h.armed.CompareAndSwap(true, false) {
		close(h.hangs)
		<-ctx.Done()
		return ctx.Err()
	}
	return h.Store.Put(ctx, key, r)
}

// TestStorageHangs checks that a land whose storage call hangs gives up in
// time, that others can then land, and that it can be repeated.
func TestStorageHangs(t *testing.T) {
	blobs, refs := teststores.New(t)
	hanging := hangingLog{armed: new(atomic.Bool), hangs: make(chan struct{})}
	r := testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store {
		wrapped := hanging
		wrapped.Store = s
		return wrapped
	}), refs)
	r.SetMaxMoveTime(time.Second)
	first := r.StartMain("a", "b")
	mine, theirs := r.Commit(first, r.Write("a", "x")), r.Commit(first, r.Write("b", "x"))

	hanging.armed.Store(true)
	stuck := make(chan error)
	go func() {
		_, err := r.Refs.Land(t.Context(), testrepo.Landing(mine, "mine"))
		stuck <- err
	}()
	<-hanging.hangs
	r.Land(theirs, "theirs") // which first waits for its turn
	if err := <-stuck; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the land that hangs gave %v, want DeadlineExceeded", err)
	}
	if got := r.Land(mine, "mine"); got.Version != 2 || got.Changeset != mine {
		t.Errorf("repeating it gave %+v, want %s at version 2", got, mine)
	}
}

// logDown is a blob store that stores no log entries while it is down.
type logDown struct {
	blobstore.Store
	down *bool
}

func (l logDown) Put(ctx context.Context, key string, r io.Reader) error {
	if *l.down && strings.HasPrefix(key, "reflog/") {
		return teststores.ErrInjected
	}
	return l.Store.Put(ctx, key, r)
}

// TestLogEntryNotStored checks that a move is only reported once its log entry
// is stored, and that repeating the request then finishes the job.
func TestLogEntryNotStored(t *testing.T) {
	blobs, refs := teststores.New(t)
	var down bool
	r := testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store { return logDown{s, &down} }), refs)
	first := r.Commit(object.ID{}, r.Write("a", "a"))
	mine := r.Commit(first, r.Write("a", "x"))
	stored := func(key string) bool {
		_, err := r.BlobStore.Stat(t.Context(), key)
		if err != nil && !errors.Is(err, blobstore.ErrNotFound) {
			t.Error(err)
		}
		return err == nil
	}
	logged := func(version int64) bool { return stored(logKey(entity.MainRef, version)) }

	down = true
	if ref, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, first)); !errors.Is(err, teststores.ErrInjected) {
		t.Errorf("CreateRef without a log gave %+v, %v", ref, err)
	}
	down = false
	if ref, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, first)); err != nil || ref.Version != 1 || ref.Changeset != first || !logged(1) {
		t.Errorf("repeating CreateRef gave %+v, %v, logged: %v", ref, err, logged(1))
	}

	down = true
	req := testrepo.Landing(mine, "mine")
	for range 2 {
		if got, err := r.Refs.Land(t.Context(), req); !errors.Is(err, teststores.ErrInjected) {
			t.Errorf("landing without a log gave %+v, %v", got, err)
		}
	}
	if stored(landKey(entity.MainRef, "mine")) {
		t.Error("the land record was stored before the log entry")
	}
	down = false
	if got, err := r.Refs.Land(t.Context(), req); err != nil || got.Version != 2 || got.Changeset != mine || !logged(2) {
		t.Errorf("repeating the land gave %+v, %v, logged: %v", got, err, logged(2))
	}
}

// TestLandLargeDirectory guards against work that grows with the number of
// changed files times the size of their directory.
func TestLandLargeDirectory(t *testing.T) {
	const n = 4000
	r := testrepo.New(t)
	old, changed := r.Write("", "old"), r.Write("", "new")
	var before, after []object.Change
	for i := range n {
		path := fmt.Sprintf("dir/%04d", i)
		before = append(before, object.Change{Path: path, Mode: old.Mode, ID: old.ID})
		after = append(after, object.Change{Path: path, Mode: changed.Mode, ID: changed.ID})
	}
	first := r.Commit(object.ID{}, before...)
	if _, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, first)); err != nil {
		t.Fatal(err)
	}
	mine := r.Commit(first, after...)
	r.Land(r.Commit(first, r.Write("dir/other", "x")), "other")
	start := time.Now()
	if got := r.Land(mine, "mine"); len(got.Conflicts) > 0 {
		t.Errorf("landing gave %+v", got)
	}
	// It takes well under 100 ms, and took over 5 s when it was wrong.
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("landing %d files took %v", n, d)
	}
}

func TestLandRefuses(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a")
	mine := r.Commit(first, r.Write("a", "x"))
	unrelated := r.Commit(object.ID{}, r.Write("a", "x"))
	for _, tt := range []struct {
		name string
		req  entity.LandRequest
		want error
	}{
		{"unknown ref", landingOn("nope", mine, "r"), entity.ErrNotFound},
		{"unknown changeset", testrepo.Landing(object.Sum(object.KindChangeset, nil), "r"), entity.ErrNotFound},
		{"unrelated", testrepo.Landing(unrelated, "r"), entity.ErrInvalid},
		{"no request ID", testrepo.Landing(mine, ""), entity.ErrInvalid},
		{"bad request ID", testrepo.Landing(mine, "a/b"), entity.ErrInvalid},
		{"import ref", landingOn("git/main", mine, "r"), entity.ErrInvalid},
		{"bad ref", landingOn("a b", mine, "r"), entity.ErrInvalid},
	} {
		if _, err := r.Refs.Land(t.Context(), tt.req); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, err, tt.want)
		}
	}
	req := testrepo.Landing(mine, "r")
	req.ExpectedHead = mine
	got, err := r.Refs.Land(t.Context(), req)
	if err != nil || !got.HeadMoved || got.Head != first || r.Main() != first {
		t.Errorf("wrong expected head gave %+v, %v", got, err)
	}
}
