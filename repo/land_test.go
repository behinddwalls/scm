package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

func TestLand(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "b")

	// Nothing else has landed, so the changeset lands as it is.
	mine := commit(t, r, first, write(t, r, "a", "mine"))
	if got := land(t, r, mine, "one"); got.Changeset != mine || got.Version != 2 {
		t.Errorf("got %+v, want %s at version 2", got, mine)
	}
	// A change to another file is rebased.
	theirs := commit(t, r, first, write(t, r, "b", "theirs"))
	got := land(t, r, theirs, "two")
	if got.Changeset == theirs || got.Version != 3 || mainHead(t, r) != got.Changeset {
		t.Errorf("got %+v, want a rebased changeset at version 3", got)
	}
	if f := files(t, r, got.Changeset); f["a"] != "mine" || f["b"] != "theirs" {
		t.Errorf("files after both landed: %v", f)
	}
	c, err := r.reader().changeset(t.Context(), got.Changeset)
	if err != nil || !slices.Equal(c.Parents, []object.ID{mine}) || c.Labels[RebasedFromLabel] != theirs.String() {
		t.Errorf("rebased changeset is %+v, %v", c, err)
	}
	// Landing something that is already there changes nothing.
	if again := land(t, r, mine, "three"); again.Changeset != mine || again.Version != 3 {
		t.Errorf("landing an ancestor gave %+v", again)
	}
}

func TestLandConflicts(t *testing.T) {
	for _, tt := range []struct {
		name         string
		theirs, mine func(*testing.T, *Repo) []object.Change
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
			r := newRepo(t)
			first := startMain(t, r, "a", "d/e", "z")
			theirs := commit(t, r, first, tt.theirs(t, r)...)
			mine := commit(t, r, first, tt.mine(t, r)...)
			land(t, r, theirs, "theirs")
			got := land(t, r, mine, "mine")
			if !slices.Equal(got.Conflicts, tt.conflicts) {
				t.Errorf("conflicts are %q, want %q", got.Conflicts, tt.conflicts)
			}
			if len(tt.conflicts) == 0 {
				return
			}
			if got.Head != theirs || mainHead(t, r) != theirs {
				t.Errorf("a conflict moved main or named the wrong head: %+v", got)
			}
			// The request ID was not used up.
			fixed := commit(t, r, theirs, write(t, r, "z", "fixed"))
			if got := land(t, r, fixed, "mine"); got.Changeset != fixed {
				t.Errorf("landing after a conflict gave %+v", got)
			}
		})
	}
}

func edit(path, text string) func(*testing.T, *Repo) []object.Change {
	return func(t *testing.T, r *Repo) []object.Change { return []object.Change{write(t, r, path, text)} }
}

func del(path string) func(*testing.T, *Repo) []object.Change {
	return func(*testing.T, *Repo) []object.Change { return []object.Change{remove(path)} }
}

func all(parts ...func(*testing.T, *Repo) []object.Change) func(*testing.T, *Repo) []object.Change {
	return func(t *testing.T, r *Repo) (changes []object.Change) {
		for _, part := range parts {
			changes = append(changes, part(t, r)...)
		}
		return changes
	}
}

func TestLandStack(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "b")
	one := commit(t, r, first, write(t, r, "a", "1"))
	two := commit(t, r, one, write(t, r, "a", "2"))
	land(t, r, commit(t, r, first, write(t, r, "b", "other")), "other")

	got := land(t, r, two, "stack")
	if f := files(t, r, got.Changeset); f["a"] != "2" || f["b"] != "other" {
		t.Errorf("files are %v", f)
	}
	ids, _, _, err := r.History(t.Context(), got.Changeset, 10)
	if err != nil || len(ids) != 4 {
		t.Errorf("history has %d changesets, %v, want 4", len(ids), err)
	}
}

// TestLandStackOneByOne lands a stack from its originals, after the first of
// them landed as a rebased copy that has since been changed by others.
func TestLandStackOneByOne(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "b")
	one := commit(t, r, first, write(t, r, "a", "1"))
	two := commit(t, r, one, write(t, r, "b", "2"))
	three := commit(t, r, two, write(t, r, "c", "3"))
	land(t, r, commit(t, r, first, write(t, r, "x", "other")), "other")

	copied := land(t, r, one, "one").Changeset
	land(t, r, commit(t, r, copied, write(t, r, "a", "changed since")), "since")
	got := land(t, r, three, "three")
	want := map[string]string{"a": "changed since", "b": "2", "c": "3", "x": "other"}
	if f := files(t, r, got.Changeset); !maps.Equal(f, want) {
		t.Errorf("files are %v, want %v", f, want)
	}
	if got.Version != 5 {
		t.Errorf("main is at version %d, want 5", got.Version)
	}
	ids, _, _, err := r.History(t.Context(), got.Changeset, 10)
	if err != nil || len(ids) != 6 {
		t.Errorf("history has %d changesets, %v, want 6", len(ids), err)
	}
	// Two and three are both there now, as copies.
	if again := land(t, r, three, "again"); again.Changeset != got.Changeset || again.Version != 5 {
		t.Errorf("landing the stack again gave %+v, want %+v", again, got)
	}
}

// TestLandWithoutSyncing keeps committing on top of the originals, long after
// one change by someone else made every land a rebased copy.
func TestLandWithoutSyncing(t *testing.T) {
	r := newRepo(t)
	tip := startMain(t, r, "a")
	land(t, r, commit(t, r, tip, write(t, r, "x", "other")), "other")
	const lands = maxStack + 5
	for i := range lands {
		text := fmt.Sprint(i)
		tip = commit(t, r, tip, write(t, r, "a", text))
		got := land(t, r, tip, text)
		if got.Version != int64(i+3) {
			t.Fatalf("land %d moved main to version %d", i, got.Version)
		}
		if f := files(t, r, got.Changeset); f["a"] != text || f["x"] != "other" {
			t.Fatalf("after land %d the files are %v", i, f)
		}
	}
}

// TestLandStackWhole checks that a stack lands completely or not at all: when
// one of its changesets is in conflict, and when storage fails half-way.
func TestLandStackWhole(t *testing.T) {
	const height = 5
	blobs, refs := newStores(t)
	calm := openRepo(t, blobs, refs)
	first := startMain(t, calm, "shared")
	stack := func(name, last string) object.ID {
		tip := first
		for i := range height - 1 {
			tip = commit(t, calm, tip, write(t, calm, fmt.Sprintf("%s/%d", name, i), name))
		}
		return commit(t, calm, tip, write(t, calm, last, name))
	}
	land(t, calm, commit(t, calm, first, write(t, calm, "shared", "changed")), "other")

	head := mainHead(t, calm)
	got := land(t, calm, stack("conflict", "shared"), "conflict")
	if !slices.Equal(got.Conflicts, []string{"shared"}) || mainHead(t, calm) != head {
		t.Errorf("a stack with a conflict at its tip gave %+v", got)
	}

	flaky := openFlakyRepo(t, blobs, refs, 0.1)
	failures := 0
	for n := range 10 {
		name := fmt.Sprint("stack", n)
		req := LandRequest{Ref: MainRef, Changeset: stack(name, name+"/last"), RequestID: name}
		for {
			_, err := flaky.Land(t.Context(), ada, req)
			there := 0
			for path := range files(t, calm, mainHead(t, calm)) {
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

// TestLongRefNames uses the longest name allowed, in characters that take the
// most room, because names become part of blob keys.
func TestLongRefNames(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a")
	name := "É/" + strings.Repeat("é", 126)
	if _, err := r.CreateRef(t.Context(), ada, name, first); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		id := commit(t, r, first, write(t, r, fmt.Sprint(i), "x"))
		if _, err := r.Land(t.Context(), ada, LandRequest{Ref: name, Changeset: id, RequestID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLandRepeats(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "b")
	land(t, r, commit(t, r, first, write(t, r, "a", "x")), "other")
	mine := commit(t, r, first, write(t, r, "b", "y"))
	want := land(t, r, mine, "mine")
	land(t, r, commit(t, r, first, write(t, r, "c", "z")), "later")

	if got := land(t, r, mine, "mine"); got.Changeset != want.Changeset || got.Version != want.Version {
		t.Errorf("repeat gave %+v, want %+v", got, want)
	}
	if ref, _ := r.Ref(t.Context(), MainRef); ref.Version != 4 {
		t.Errorf("main is at version %d, want 4", ref.Version)
	}
	_, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: first, RequestID: "mine"})
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("another changeset with the same request ID gave %v, want ErrInvalid", err)
	}
}

// TestLandAgain lands a changeset under a new request ID, after it landed as a
// copy and that copy was undone. Landing it again must not undo the undoing.
func TestLandAgain(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a", "b")
	land(t, r, commit(t, r, first, write(t, r, "b", "other")), "other")
	mine := commit(t, r, first, write(t, r, "a", "mine"))
	landed := land(t, r, mine, "mine").Changeset
	if landed == mine {
		t.Fatal("the changeset was not rebased, so this tests nothing")
	}
	head := land(t, r, commit(t, r, landed, write(t, r, "a", "original a")), "undo").Changeset

	if got := land(t, r, mine, "again"); got.Changeset != landed || mainHead(t, r) != head {
		t.Errorf("landing again gave %+v and moved main to %s", got, mainHead(t, r))
	}
	// On another ref it has not landed.
	if _, err := r.CreateRef(t.Context(), ada, "release", head); err != nil {
		t.Fatal(err)
	}
	got, err := r.Land(t.Context(), ada, LandRequest{Ref: "release", Changeset: mine, RequestID: "r"})
	if err != nil || files(t, r, got.Changeset)["a"] != "mine" {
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
	return errInjected
}

// TestLandAfterNewerServer checks that a server leaves a ref alone if a newer
// one has moved it in a way that this one doesn't know.
func TestLandAfterNewerServer(t *testing.T) {
	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	base := startMain(t, r, "a")
	mine := commit(t, r, base, write(t, r, "a", "x"))
	current, err := r.refs.Get(t.Context(), MainRef)
	if err != nil {
		t.Fatal(err)
	}
	newer := refstore.Ref{Name: MainRef, Version: 2, Changeset: base, Entry: []byte(`{"format": 2, "version": 2}`)}
	if err := r.refs.Update(t.Context(), newer, current.Version); err != nil {
		t.Fatal(err)
	}

	r.blobs = readOnly{r.blobs, t}
	if _, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: mine, RequestID: "mine"}); !errors.Is(err, ErrUnknownFormat) {
		t.Errorf("landing gave %v, want ErrUnknownFormat", err)
	}
	if got, err := r.refs.Get(t.Context(), MainRef); err != nil || !reflect.DeepEqual(got, newer) {
		t.Errorf("the ref is now %+v, %v", got, err)
	}
}

func TestParseEntry(t *testing.T) {
	for content, want := range map[string]error{
		`{"version": 7}`:                nil, // from before entries had a format
		`{"format": 1, "version": 7}`:   nil,
		`{"format": 2, "version": 7}`:   ErrUnknownFormat,
		`{"format": 2, "version": "7"}`: ErrUnknownFormat, // which this server can't even read
	} {
		if entry, err := parseEntry([]byte(content)); !errors.Is(err, want) || err == nil && entry.Version != 7 {
			t.Errorf("%s gave %+v, %v, want %v", content, entry, err, want)
		}
	}
}

// TestSettleAfterReading checks that settle writes all of its records, even if
// the log entry is already stored and has been read.
func TestSettleAfterReading(t *testing.T) {
	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	first := startMain(t, r, "a")
	mine := commit(t, r, first, write(t, r, "a", "x"))
	current, err := r.settled(t.Context(), MainRef)
	if err != nil {
		t.Fatal(err)
	}
	next, err := r.next(current, MainRef, logEntry{New: mine, RequestID: "mine", Requested: mine})
	if err != nil {
		t.Fatal(err)
	}
	// A server that stops after moving the ref and storing only the log entry.
	key := logKey(MainRef, next.Version)
	if err := errors.Join(r.refs.Update(t.Context(), next, current.Version), r.blobs.Put(t.Context(), key, bytes.NewReader(pack(next.Entry)))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reader().load(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if got := land(t, r, mine, "mine"); got.Version != next.Version {
		t.Errorf("repeating the request gave %+v, want version %d", got, next.Version)
	}
	if entry, err := r.landRecord(t.Context(), LandRequest{Ref: MainRef, Changeset: mine, RequestID: "mine"}); err != nil || entry == nil {
		t.Errorf("the land record is %v, %v", entry, err)
	}
}

// lostReply makes the first Create take effect and then report a failure.
type lostReply struct {
	refstore.Store
	once *sync.Once
}

func (l lostReply) Create(ctx context.Context, ref refstore.Ref) (err error) {
	err = l.Store.Create(ctx, ref)
	l.once.Do(func() { err = errors.Join(err, errInjected) })
	return err
}

func TestCreateRefLosesReply(t *testing.T) {
	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	id := commit(t, r, object.ID{}, write(t, r, "a", "x"))
	r.refs = lostReply{r.refs, new(sync.Once)}
	ref, err := r.CreateRef(t.Context(), ada, MainRef, id)
	if err != nil || ref.Version != 1 || ref.Changeset != id {
		t.Errorf("CreateRef returned %+v, %v", ref, err)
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
	r := newRepo(t)
	r.service.maxMoveTime = time.Second
	hanging := hangingLog{r.blobs, new(atomic.Bool), make(chan struct{})}
	r.blobs = hanging
	first := startMain(t, r, "a", "b")
	mine, theirs := commit(t, r, first, write(t, r, "a", "x")), commit(t, r, first, write(t, r, "b", "x"))

	hanging.armed.Store(true)
	stuck := make(chan error)
	go func() {
		_, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: mine, RequestID: "mine"})
		stuck <- err
	}()
	<-hanging.hangs
	land(t, r, theirs, "theirs") // which first waits for its turn
	if err := <-stuck; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the land that hangs gave %v, want DeadlineExceeded", err)
	}
	if got := land(t, r, mine, "mine"); got.Version != 2 || got.Changeset != mine {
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
		return errInjected
	}
	return l.Store.Put(ctx, key, r)
}

// TestLogEntryNotStored checks that a move is only reported once its log entry
// is stored, and that repeating the request then finishes the job.
func TestLogEntryNotStored(t *testing.T) {
	r := newRepo(t)
	var down bool
	r.blobs = logDown{r.blobs, &down}
	first := commit(t, r, object.ID{}, write(t, r, "a", "a"))
	mine := commit(t, r, first, write(t, r, "a", "x"))
	logged := func(version int64) bool {
		_, err := r.reader().load(t.Context(), logKey(MainRef, version))
		return err == nil
	}

	down = true
	if ref, err := r.CreateRef(t.Context(), ada, MainRef, first); !errors.Is(err, errInjected) {
		t.Errorf("CreateRef without a log gave %+v, %v", ref, err)
	}
	down = false
	if ref, err := r.CreateRef(t.Context(), ada, MainRef, first); err != nil || ref.Version != 1 || ref.Changeset != first || !logged(1) {
		t.Errorf("repeating CreateRef gave %+v, %v, logged: %v", ref, err, logged(1))
	}

	down = true
	req := LandRequest{Ref: MainRef, Changeset: mine, RequestID: "mine"}
	for range 2 {
		if got, err := r.Land(t.Context(), ada, req); !errors.Is(err, errInjected) {
			t.Errorf("landing without a log gave %+v, %v", got, err)
		}
	}
	if entry, err := r.landRecord(t.Context(), req); entry != nil || err != nil {
		t.Errorf("the land record was stored before the log entry: %+v, %v", entry, err)
	}
	down = false
	if got, err := r.Land(t.Context(), ada, req); err != nil || got.Version != 2 || got.Changeset != mine || !logged(2) {
		t.Errorf("repeating the land gave %+v, %v, logged: %v", got, err, logged(2))
	}
}

// TestLandLargeDirectory guards against work that grows with the number of
// changed files times the size of their directory.
func TestLandLargeDirectory(t *testing.T) {
	const n = 4000
	r := newRepo(t)
	old, changed := write(t, r, "", "old"), write(t, r, "", "new")
	var before, after []object.Change
	for i := range n {
		path := fmt.Sprintf("dir/%04d", i)
		before = append(before, object.Change{Path: path, Mode: old.Mode, ID: old.ID})
		after = append(after, object.Change{Path: path, Mode: changed.Mode, ID: changed.ID})
	}
	first := commit(t, r, object.ID{}, before...)
	if _, err := r.CreateRef(t.Context(), ada, MainRef, first); err != nil {
		t.Fatal(err)
	}
	mine := commit(t, r, first, after...)
	land(t, r, commit(t, r, first, write(t, r, "dir/other", "x")), "other")
	start := time.Now()
	if got := land(t, r, mine, "mine"); len(got.Conflicts) > 0 {
		t.Errorf("landing gave %+v", got)
	}
	// It takes well under 100 ms, and took over 5 s when it was wrong.
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("landing %d files took %v", n, d)
	}
}

func TestLandRefuses(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a")
	mine := commit(t, r, first, write(t, r, "a", "x"))
	unrelated := commit(t, r, object.ID{}, write(t, r, "a", "x"))
	for _, tt := range []struct {
		name string
		req  LandRequest
		want error
	}{
		{"unknown ref", LandRequest{Ref: "nope", Changeset: mine, RequestID: "r"}, ErrNotFound},
		{"unknown changeset", LandRequest{Ref: MainRef, Changeset: object.Sum(object.KindChangeset, nil), RequestID: "r"}, ErrNotFound},
		{"unrelated", LandRequest{Ref: MainRef, Changeset: unrelated, RequestID: "r"}, ErrInvalid},
		{"no request ID", LandRequest{Ref: MainRef, Changeset: mine}, ErrInvalid},
		{"bad request ID", LandRequest{Ref: MainRef, Changeset: mine, RequestID: "a/b"}, ErrInvalid},
		{"import ref", LandRequest{Ref: "git/main", Changeset: mine, RequestID: "r"}, ErrInvalid},
		{"bad ref", LandRequest{Ref: "a b", Changeset: mine, RequestID: "r"}, ErrInvalid},
	} {
		if _, err := r.Land(t.Context(), ada, tt.req); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, err, tt.want)
		}
	}
	got, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: mine, RequestID: "r", ExpectedHead: mine})
	if err != nil || !got.HeadMoved || got.Head != first || mainHead(t, r) != first {
		t.Errorf("wrong expected head gave %+v, %v", got, err)
	}
}

func TestCreateRef(t *testing.T) {
	r := newRepo(t)
	first := startMain(t, r, "a")
	if ref, err := r.CreateRef(t.Context(), ada, MainRef, first); err != nil || ref.Version != 1 {
		t.Errorf("creating main again gave %+v, %v", ref, err)
	}
	other := commit(t, r, first, write(t, r, "a", "x"))
	if _, err := r.CreateRef(t.Context(), ada, MainRef, other); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("creating main elsewhere gave %v, want ErrAlreadyExists", err)
	}
	for _, name := range []string{"git/x", "a//b"} {
		if _, err := r.CreateRef(t.Context(), ada, name, first); !errors.Is(err, ErrInvalid) {
			t.Errorf("creating %s gave %v, want ErrInvalid", name, err)
		}
	}
	for _, name := range []string{"release/1", "release/2", "Main"} {
		if ref, err := r.CreateRef(t.Context(), ada, name, first); err != nil || ref.Version != 1 {
			t.Errorf("creating %s gave %+v, %v", name, ref, err)
		}
	}
	page, next, err := r.ListRefs(t.Context(), "release/", "", 1)
	if err != nil || len(page) != 1 || page[0].Name != "release/1" || next != "release/1" {
		t.Errorf("first page is %+v, %q, %v", page, next, err)
	}
	page, next, err = r.ListRefs(t.Context(), "release/", next, 5)
	if err != nil || len(page) != 1 || page[0].Name != "release/2" || next != "" {
		t.Errorf("second page is %+v, %q, %v", page, next, err)
	}
	if _, _, err := r.ListRefs(t.Context(), "\x00", "", 5); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad prefix gave %v, want ErrInvalid", err)
	}
}

// TestConcurrentLands is the guarantee that everything else rests on. Several
// servers share storage that fails at random, before and after it does what it
// was asked. Clients repeat their requests until they get an answer. Every
// change that was accepted must be in main exactly once, and nothing else may
// be.
func TestConcurrentLands(t *testing.T) {
	t.Run("sqlite and disk", func(t *testing.T) {
		blobs, refs := newStores(t)
		testConcurrentLands(t, blobs, refs)
	})
	t.Run("postgres and s3", func(t *testing.T) {
		blobs, refs := newServiceStores(t)
		testConcurrentLands(t, blobs, refs)
	})
}

func testConcurrentLands(t *testing.T, blobs blobFactory, refs refFactory) {
	const servers, clients, each = 3, 4, 8
	calm := openRepo(t, blobs, refs)
	first := startMain(t, calm, "shared")

	var repos []*Repo
	for range servers {
		repos = append(repos, openFlakyRepo(t, blobs, refs, 0.05))
	}

	var mu sync.Mutex
	accepted := map[string]object.ID{} // path to what landed
	conflicted := 0
	var wg sync.WaitGroup
	for client := range clients {
		wg.Go(func() {
			for i := range each {
				path := fmt.Sprintf("client%d/%d", client, i)
				// Every change also edits the shared file every fourth time, to
				// cause conflicts.
				changes := []object.Change{write(t, calm, path, path)}
				if i%4 == 0 {
					changes = append(changes, write(t, calm, "shared", path))
				}
				id := commit(t, calm, first, changes...)
				req := LandRequest{Ref: MainRef, Changeset: id, RequestID: fmt.Sprintf("client%d-%d", client, i)}
				for try := 0; ; try++ {
					// Repeats go to another server.
					got, err := repos[(client+i+try)%servers].Land(t.Context(), ada, req)
					if errors.Is(err, errInjected) || errors.Is(err, ErrContention) {
						continue
					}
					if err != nil {
						t.Errorf("land %s: %v", path, err)
						return
					}
					mu.Lock()
					if len(got.Conflicts) > 0 {
						conflicted++
					} else {
						accepted[path] = got.Changeset
					}
					mu.Unlock()
					break
				}
			}
		})
	}
	wg.Wait()
	if conflicted == 0 || len(accepted)+conflicted != clients*each {
		t.Errorf("%d landed and %d conflicted, out of %d", len(accepted), conflicted, clients*each)
	}

	// The history holds each accepted change once, and nothing more.
	head := mainHead(t, calm)
	ids, changesets, next, err := calm.History(t.Context(), head, 1000)
	if err != nil || !next.IsZero() {
		t.Fatalf("history: %v", err)
	}
	if len(ids) != len(accepted)+1 || ids[len(ids)-1] != first {
		t.Errorf("history has %d changesets, want %d", len(ids), len(accepted)+1)
	}
	for i, c := range changesets[:len(changesets)-1] {
		found := false
		for _, ch := range c.Changes {
			if id, ok := accepted[ch.Path]; ok && id == ids[i] {
				found = true
			}
		}
		if !found {
			t.Errorf("changeset %s in history was never reported as landed", ids[i])
		}
	}
	// Every file of an accepted change is there.
	got := files(t, calm, head)
	for path := range accepted {
		if got[path] != path {
			t.Errorf("%s is missing from main", path)
		}
	}
	for path := range got {
		if _, ok := accepted[path]; !ok && strings.HasPrefix(path, "client") {
			t.Errorf("%s is in main but was reported as a conflict", path)
		}
	}

	// The log has one entry per version, each following the one before.
	ref, err := calm.settled(t.Context(), MainRef)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Version != int64(len(accepted))+1 {
		t.Errorf("main is at version %d after %d lands", ref.Version, len(accepted))
	}
	var before object.ID
	for v := int64(1); v <= ref.Version; v++ {
		content, err := calm.reader().load(t.Context(), logKey(MainRef, v))
		if err != nil {
			t.Fatalf("log entry %d: %v", v, err)
		}
		entry, err := parseEntry(content)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Version != v || entry.Old != before {
			t.Errorf("log entry %d is %+v, want it to follow %s", v, entry, before)
		}
		before = entry.New
	}
	if before != head {
		t.Errorf("the log ends at %s, but main is at %s", before, head)
	}
}
