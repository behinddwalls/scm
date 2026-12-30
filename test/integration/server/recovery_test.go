package server_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// TestRestoredDatabase puts back an old state of the database, and checks that
// nothing can land on it until it is recovered.
func TestRestoredDatabase(t *testing.T) {
	t.Run("sqlite and disk", func(t *testing.T) { testRestoredDatabase(t, teststores.New) })
	t.Run("postgres and s3", func(t *testing.T) { testRestoredDatabase(t, newServiceStores) })
}

func testRestoredDatabase(t *testing.T, newStores func(*testing.T) (teststores.Blobs, teststores.Refs)) {
	row := func(r *testrepo.Repo) refstore.Ref {
		t.Helper()
		ref, err := r.RefStore.Get(t.Context(), entity.MainRef)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	recovered := func(r *testrepo.Repo, from, to int64) {
		t.Helper()
		if f, l, err := r.Recovery.Recover(t.Context(), testrepo.Name, entity.MainRef); f != from || l != to || err != nil {
			t.Fatalf("Recover returned %d, %d, %v, want %d, %d", f, l, err, from, to)
		}
	}

	blobs, refs := newStores(t)
	r := testrepo.Open(t, blobs, refs)
	base := r.StartMain("a", "b", "c")
	backup := row(r)
	x := r.Commit(base, r.Write("a", "x"))
	landedX := r.Land(x, "x")
	r.Land(r.Commit(base, r.Write("b", "x")), "x2")
	newest := row(r)
	if err := r.RefStore.Update(t.Context(), backup, newest.Version); err != nil {
		t.Fatal(err)
	}

	r = testrepo.Open(t, blobs, refs) // the servers were stopped in the meantime
	y := r.Commit(base, r.Write("c", "y"))
	for id, request := range map[object.ID]string{x: "x", y: "y"} {
		if got, err := r.Refs.Land(t.Context(), testrepo.Landing(id, request)); !errors.Is(err, entity.ErrBehind) {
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
	if got := r.Land(x, "x"); !reflect.DeepEqual(got, landedX) {
		t.Errorf("repeating a land gave %+v, want %+v", got, landedX)
	}
	r.Land(y, "y")
	if got, want := r.Contents(r.Main()), map[string]string{"a": "x", "b": "x", "c": "y"}; !reflect.DeepEqual(got, want) {
		t.Errorf("main has %v, want %v", got, want)
	}
	newest = row(r)

	// The backup may also be from before the ref was made.
	_, empty := newStores(t)
	r = testrepo.Open(t, blobs, empty)
	if got, err := r.Refs.Create(t.Context(), entity.CreateRefRequest{Repo: testrepo.Name, By: testrepo.Ada, Name: entity.MainRef, Changeset: base}); !errors.Is(err, entity.ErrBehind) {
		t.Errorf("creating a ref that has a log gave %+v, %v, want ErrBehind", got, err)
	}
	recovered(r, 0, 4)
	if got := row(r); !reflect.DeepEqual(got, newest) {
		t.Errorf("Recover gave %+v, want %+v", got, newest)
	}
}
