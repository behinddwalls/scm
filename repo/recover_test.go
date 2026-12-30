package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

// TestRestoredDatabase puts back an old state of the database, and checks that
// nothing can land on it until it is recovered.
func TestRestoredDatabase(t *testing.T) {
	t.Run("sqlite and disk", func(t *testing.T) { testRestoredDatabase(t, newStores) })
	t.Run("postgres and s3", func(t *testing.T) { testRestoredDatabase(t, newServiceStores) })
}

func testRestoredDatabase(t *testing.T, newStores func(*testing.T) (blobFactory, refFactory)) {
	row := func(r *Repo) refstore.Ref {
		t.Helper()
		ref, err := r.row(t.Context(), MainRef)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	recovered := func(r *Repo, from, to int64) {
		t.Helper()
		if f, l, err := r.Recover(t.Context(), MainRef); f != from || l != to || err != nil {
			t.Fatalf("Recover returned %d, %d, %v, want %d, %d", f, l, err, from, to)
		}
	}

	blobs, refs := newStores(t)
	r := openRepo(t, blobs, refs)
	base := startMain(t, r, "a", "b", "c")
	backup := row(r)
	x := commit(t, r, base, write(t, r, "a", "x"))
	landedX := land(t, r, x, "x")
	land(t, r, commit(t, r, base, write(t, r, "b", "x")), "x2")
	newest := row(r)
	if err := r.refs.Update(t.Context(), backup, newest.Version); err != nil {
		t.Fatal(err)
	}

	r = openRepo(t, blobs, refs) // the servers were stopped in the meantime
	y := commit(t, r, base, write(t, r, "c", "y"))
	for id, request := range map[object.ID]string{x: "x", y: "y"} {
		if got, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: id, RequestID: request}); !errors.Is(err, ErrBehind) {
			t.Errorf("landing %s gave %+v, %v, want ErrBehind", request, got, err)
		}
	}
	if got := row(r); !reflect.DeepEqual(got, backup) {
		t.Errorf("the refused lands left the ref at %+v", got)
	}
	recovered(r, 1, 3)
	if got := row(r); !reflect.DeepEqual(got, newest) {
		t.Errorf("Recover gave %+v, want %+v", got, newest)
	}
	recovered(r, 3, 3)
	if got := land(t, r, x, "x"); !reflect.DeepEqual(got, landedX) {
		t.Errorf("repeating a land gave %+v, want %+v", got, landedX)
	}
	land(t, r, y, "y")
	if got, want := files(t, r, mainHead(t, r)), map[string]string{"a": "x", "b": "x", "c": "y"}; !reflect.DeepEqual(got, want) {
		t.Errorf("main has %v, want %v", got, want)
	}
	newest = row(r)

	// The backup may also be from before the ref was made.
	_, empty := newStores(t)
	r = openRepo(t, blobs, empty)
	if got, err := r.CreateRef(t.Context(), ada, MainRef, base); !errors.Is(err, ErrBehind) {
		t.Errorf("creating a ref that has a log gave %+v, %v, want ErrBehind", got, err)
	}
	recovered(r, 0, 4)
	if got := row(r); !reflect.DeepEqual(got, newest) {
		t.Errorf("Recover gave %+v, want %+v", got, newest)
	}
}

// TestRecoverRefuses checks that Recover changes nothing if the log is not the
// one of this database.
func TestRecoverRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		log  func(first logEntry) logEntry // what the blob store has
		want string
	}{
		"other entry for the row": {
			log:  func(first logEntry) logEntry { first.By = "Bob"; return first },
			want: "differ about version 1",
		},
		"next entry from elsewhere": {
			log: func(first logEntry) logEntry {
				return logEntry{Format: 1, Ref: MainRef, Version: 2, Old: object.Sum(object.KindChangeset, nil), New: first.New}
			},
			want: "entry 2 of ref main",
		},
		"next entry of an unknown format": {
			log:  func(logEntry) logEntry { return logEntry{Format: 2, Ref: MainRef, Version: 2} },
			want: ErrUnknownFormat.Error(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			id := commit(t, r, object.ID{}, write(t, r, "a", "a"))
			row, err := r.next(refstore.Ref{}, MainRef, logEntry{New: id})
			if err != nil {
				t.Fatal(err)
			}
			first, err := parseEntry(row.Entry)
			if err != nil {
				t.Fatal(err)
			}
			entry := tt.log(first)
			content, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(r.refs.Create(t.Context(), row), r.blobs.Put(t.Context(), logKey(MainRef, entry.Version), bytes.NewReader(pack(content)))); err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.Recover(t.Context(), MainRef); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
			if got, err := r.refs.Get(t.Context(), MainRef); err != nil || !reflect.DeepEqual(got, row) {
				t.Errorf("the ref is now %+v, %v", got, err)
			}
		})
	}
}

// TestRecoverAll loses the newest move of some refs, among more of them than one
// page of the list holds.
func TestRecoverAll(t *testing.T) {
	r := newRepo(t)
	if all, err := r.RecoverAll(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Errorf("without refs, RecoverAll returned %v, %v, want ErrNotFound", all, err)
	}

	base := startMain(t, r, "a")
	want := map[string]Recovery{MainRef: {Ref: MainRef, From: 1, To: 1}}
	lose := func(name string) {
		t.Helper()
		backup, err := r.CreateRef(t.Context(), ada, name, base)
		if err != nil {
			t.Fatal(err)
		}
		change := commit(t, r, base, write(t, r, "a", name))
		if _, err := r.Land(t.Context(), ada, LandRequest{Ref: name, Changeset: change, RequestID: "lost"}); err != nil {
			t.Fatal(err)
		}
		if err := r.refs.Update(t.Context(), backup, 2); err != nil {
			t.Fatal(err)
		}
		want[name] = Recovery{Ref: name, From: 1, To: 2}
	}
	lose("a-first")
	for i := range recoverPage {
		name := fmt.Sprintf("many/%04d", i)
		if err := r.refs.Create(t.Context(), refstore.Ref{Name: name, Version: 1, Changeset: base}); err != nil {
			t.Fatal(err)
		}
		want[name] = Recovery{Ref: name, From: 1, To: 1}
	}
	lose("z-last")
	check := func(all []Recovery) {
		t.Helper()
		got := map[string]Recovery{}
		for _, one := range all {
			got[one.Ref] = one
		}
		if len(all) != len(want) || !maps.Equal(got, want) {
			t.Errorf("RecoverAll returned %d refs, want %d: a-first %+v, z-last %+v", len(all), len(want), got["a-first"], got["z-last"])
		}
	}

	all, err := r.RecoverAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(all)
	for _, name := range []string{"a-first", "z-last"} {
		change := commit(t, r, base, write(t, r, "b", name))
		if _, err := r.Land(t.Context(), ada, LandRequest{Ref: name, Changeset: change, RequestID: "next"}); err != nil {
			t.Errorf("landing on %s after it was recovered: %v", name, err)
		}
		want[name] = Recovery{Ref: name, From: 3, To: 3}
	}

	// One whose log is of another database does not keep the others back.
	entry, err := json.Marshal(logEntry{Format: 1, Ref: "a-first", Version: 4, Old: object.Sum(object.KindChangeset, nil), New: base})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.blobs.Put(t.Context(), logKey("a-first", 4), bytes.NewReader(pack(entry))); err != nil {
		t.Fatal(err)
	}
	all, err = r.RecoverAll(t.Context())
	if err == nil || !strings.Contains(err.Error(), "1 of the 1003 refs") {
		t.Errorf("RecoverAll returned %v, want an error about one ref", err)
	}
	for i := range all {
		if all[i].Ref == "a-first" {
			if all[i].Err == nil {
				t.Error("a-first has no error")
			}
			all[i] = want["a-first"]
		}
	}
	check(all)
}

func TestRecoverUnknownRef(t *testing.T) {
	r := newRepo(t)
	if _, _, err := r.Recover(t.Context(), MainRef); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

// damagedRow is a ref store with one row that can't be read.
type damagedRow struct {
	refstore.Store
	name string
}

func (d damagedRow) List(context.Context, string, string, int) ([]refstore.Ref, error) {
	return nil, fmt.Errorf("row %s: %w", d.name, object.ErrInvalid)
}

// TestRecoverAllWithDamagedRow checks that the error says what still works.
func TestRecoverAllWithDamagedRow(t *testing.T) {
	r := newRepo(t)
	startMain(t, r, "a")
	r.refs = damagedRow{r.refs, "other"}
	if all, err := r.RecoverAll(t.Context()); !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), "recover each by its name") {
		t.Errorf("RecoverAll returned %v, %v, want ErrDamaged and what to do", all, err)
	}
	if from, to, err := r.Recover(t.Context(), MainRef); from != 1 || to != 1 || err != nil {
		t.Errorf("Recover returned %d, %d, %v, want 1, 1", from, to, err)
	}
}
