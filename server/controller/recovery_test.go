package controller_test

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

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/core/reflog"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// TestRecoverRefuses checks that Recover changes nothing if the log is not the
// one of this database.
func TestRecoverRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		log  func(first reflog.Entry) reflog.Entry // what the blob store has
		want string
	}{
		"other entry for the row": {
			log:  func(first reflog.Entry) reflog.Entry { first.By = "Bob"; return first },
			want: "differ about version 1",
		},
		"next entry from elsewhere": {
			log: func(first reflog.Entry) reflog.Entry {
				return reflog.Entry{Format: 1, Ref: entity.MainRef, Version: 2, Old: object.Sum(object.KindChangeset, nil), New: first.New}
			},
			want: "entry 2 of ref main",
		},
		"next entry of an unknown format": {
			log:  func(reflog.Entry) reflog.Entry { return reflog.Entry{Format: 2, Ref: entity.MainRef, Version: 2} },
			want: entity.ErrUnknownFormat.Error(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			blobs, refs := teststores.New(t)
			r := testrepo.Open(t, blobs, refs)
			r.StartMain("a")
			row, err := r.RefStore.Get(t.Context(), entity.MainRef)
			if err != nil {
				t.Fatal(err)
			}
			var first reflog.Entry
			if err := json.Unmarshal(row.Entry, &first); err != nil {
				t.Fatal(err)
			}
			entry := tt.log(first)
			content, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			r = testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store {
				return altered{s, map[string][]byte{logKey(entity.MainRef, entry.Version): teststores.Packed(t, content)}}
			}), refs)
			if _, _, err := r.Recovery.Recover(t.Context(), testrepo.Name, entity.MainRef); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
			if got, err := r.RefStore.Get(t.Context(), entity.MainRef); err != nil || !reflect.DeepEqual(got, row) {
				t.Errorf("the ref is now %+v, %v", got, err)
			}
		})
	}
}

// TestRecoverAll loses the newest move of some refs, among more of them than one
// page of the list holds.
func TestRecoverAll(t *testing.T) {
	r := testrepo.New(t)
	if all, err := r.Recovery.RecoverAll(t.Context(), testrepo.Name); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("without refs, RecoverAll returned %v, %v, want ErrNotFound", all, err)
	}

	base := r.StartMain("a")
	want := map[string]entity.Recovery{entity.MainRef: {Ref: entity.MainRef, From: 1, To: 1}}
	lose := func(name string) {
		t.Helper()
		r.CreateRef(name, base)
		backup, err := r.RefStore.Get(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		change := r.Commit(base, r.Write("a", name))
		if _, err := r.Refs.Land(t.Context(), landingOn(name, change, "lost")); err != nil {
			t.Fatal(err)
		}
		if err := r.RefStore.Update(t.Context(), backup, 2); err != nil {
			t.Fatal(err)
		}
		want[name] = entity.Recovery{Ref: name, From: 1, To: 2}
	}
	lose("a-first")
	for i := range controller.RecoverPage {
		name := fmt.Sprintf("many/%04d", i)
		if err := r.RefStore.Create(t.Context(), refstore.Ref{Name: name, Version: 1, Changeset: base}); err != nil {
			t.Fatal(err)
		}
		want[name] = entity.Recovery{Ref: name, From: 1, To: 1}
	}
	lose("z-last")
	check := func(all []entity.Recovery) {
		t.Helper()
		got := map[string]entity.Recovery{}
		for _, one := range all {
			got[one.Ref] = one
		}
		if len(all) != len(want) || !maps.Equal(got, want) {
			t.Errorf("RecoverAll returned %d refs, want %d: a-first %+v, z-last %+v", len(all), len(want), got["a-first"], got["z-last"])
		}
	}

	all, err := r.Recovery.RecoverAll(t.Context(), testrepo.Name)
	if err != nil {
		t.Fatal(err)
	}
	check(all)
	for _, name := range []string{"a-first", "z-last"} {
		change := r.Commit(base, r.Write("b", name))
		if _, err := r.Refs.Land(t.Context(), landingOn(name, change, "next")); err != nil {
			t.Errorf("landing on %s after it was recovered: %v", name, err)
		}
		want[name] = entity.Recovery{Ref: name, From: 3, To: 3}
	}

	// One whose log is of another database does not keep the others back.
	entry, err := json.Marshal(reflog.Entry{Format: 1, Ref: "a-first", Version: 4, Old: object.Sum(object.KindChangeset, nil), New: base})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.BlobStore.Put(t.Context(), logKey("a-first", 4), bytes.NewReader(teststores.Packed(t, entry))); err != nil {
		t.Fatal(err)
	}
	all, err = r.Recovery.RecoverAll(t.Context(), testrepo.Name)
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
	r := testrepo.New(t)
	if _, _, err := r.Recovery.Recover(t.Context(), testrepo.Name, entity.MainRef); !errors.Is(err, entity.ErrNotFound) {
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
	blobs, refs := teststores.New(t)
	r := testrepo.Open(t, blobs, refs)
	r.StartMain("a")
	r = testrepo.Open(t, blobs, refs.Wrap(func(s refstore.Store) refstore.Store { return damagedRow{s, "other"} }))
	if all, err := r.Recovery.RecoverAll(t.Context(), testrepo.Name); !errors.Is(err, entity.ErrDamaged) || !strings.Contains(err.Error(), "recover each by its name") {
		t.Errorf("RecoverAll returned %v, %v, want ErrDamaged and what to do", all, err)
	}
	if from, to, err := r.Recovery.Recover(t.Context(), testrepo.Name, entity.MainRef); from != 1 || to != 1 || err != nil {
		t.Errorf("Recover returned %d, %d, %v, want 1, 1", from, to, err)
	}
}
