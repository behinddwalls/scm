package controller_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// lostReply makes the first Create take effect and then report a failure.
type lostReply struct {
	refstore.Store
	once *sync.Once
}

func (l lostReply) Create(ctx context.Context, ref refstore.Ref) (err error) {
	err = l.Store.Create(ctx, ref)
	l.once.Do(func() { err = errors.Join(err, teststores.ErrInjected) })
	return err
}

func TestCreateRefLosesReply(t *testing.T) {
	blobs, refs := teststores.New(t)
	r := testrepo.Open(t, blobs, refs.Wrap(func(s refstore.Store) refstore.Store { return lostReply{s, new(sync.Once)} }))
	id := r.Commit(object.ID{}, r.Write("a", "x"))
	ref, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, id))
	if err != nil || ref.Version != 1 || ref.Changeset != id {
		t.Errorf("Create returned %+v, %v", ref, err)
	}
}

func newRef(name string, id object.ID) entity.CreateRefRequest {
	return entity.CreateRefRequest{Repo: testrepo.Name, By: testrepo.Ada, Name: name, Changeset: id}
}

func TestCreateRef(t *testing.T) {
	r := testrepo.New(t)
	first := r.StartMain("a")
	if ref, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, first)); err != nil || ref.Version != 1 {
		t.Errorf("creating main again gave %+v, %v", ref, err)
	}
	other := r.Commit(first, r.Write("a", "x"))
	if _, err := r.Refs.Create(t.Context(), newRef(entity.MainRef, other)); !errors.Is(err, entity.ErrAlreadyExists) {
		t.Errorf("creating main elsewhere gave %v, want ErrAlreadyExists", err)
	}
	for _, name := range []string{"git/x", "a//b"} {
		if _, err := r.Refs.Create(t.Context(), newRef(name, first)); !errors.Is(err, entity.ErrInvalid) {
			t.Errorf("creating %s gave %v, want ErrInvalid", name, err)
		}
	}
	for _, name := range []string{"release/1", "release/2", "Main"} {
		if ref, err := r.Refs.Create(t.Context(), newRef(name, first)); err != nil || ref.Version != 1 {
			t.Errorf("creating %s gave %+v, %v", name, ref, err)
		}
	}
	page, next, err := r.Refs.List(t.Context(), entity.ListRefsRequest{Repo: testrepo.Name, Prefix: "release/", PageSize: 1})
	if err != nil || len(page) != 1 || page[0].Name != "release/1" || next != "release/1" {
		t.Errorf("first page is %+v, %q, %v", page, next, err)
	}
	page, next, err = r.Refs.List(t.Context(), entity.ListRefsRequest{Repo: testrepo.Name, Prefix: "release/", After: next, PageSize: 5})
	if err != nil || len(page) != 1 || page[0].Name != "release/2" || next != "" {
		t.Errorf("second page is %+v, %q, %v", page, next, err)
	}
	if _, _, err := r.Refs.List(t.Context(), entity.ListRefsRequest{Repo: testrepo.Name, Prefix: "\x00"}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("a bad prefix gave %v, want ErrInvalid", err)
	}
}
