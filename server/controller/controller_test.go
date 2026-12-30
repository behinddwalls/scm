package controller_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// altered is a blob store that returns other content for some keys than was
// stored. Content of nil means that there is none.
type altered struct {
	blobstore.Store
	contents map[string][]byte
}

func (a altered) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	content, ok := a.contents[key]
	switch {
	case !ok:
		return a.Store.Get(ctx, key)
	case content == nil:
		return nil, blobstore.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// TestDamagedData checks that damaged data and missing data are told apart from
// mistakes in the request.
func TestDamagedData(t *testing.T) {
	blobs, refs := teststores.New(t)
	r := testrepo.Open(t, blobs, refs)
	first := r.StartMain("dir/a")
	mine := r.Commit(first, r.Write("dir/a", "x"))
	_, dir, err := r.Files.Directory(t.Context(), testrepo.Name, entity.MainRef, "dir")
	if err != nil {
		t.Fatal(err)
	}
	pack := func(content []byte) []byte { return teststores.Packed(t, content) }
	blob := object.Sum(object.KindBlob, []byte("original dir/a"))
	large := pack(bytes.Repeat([]byte("large"), 1<<20))

	readFile := func(r *testrepo.Repo) error {
		for _, err := range r.Files.Read(t.Context(), testrepo.Name, entity.MainRef, "dir/a") {
			if err != nil {
				return err
			}
		}
		return nil
	}
	readDir := func(r *testrepo.Repo) error {
		_, _, err := r.Files.Directory(t.Context(), testrepo.Name, entity.MainRef, "dir")
		return err
	}
	resolve := func(revision string) func(*testrepo.Repo) error {
		return func(r *testrepo.Repo) error {
			_, err := r.Changesets.Get(t.Context(), testrepo.Name, revision)
			return err
		}
	}
	reading := func(r *testrepo.Repo) error {
		_, _, err := r.Changesets.History(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: mine, PageSize: 5})
		return err
	}
	landing := func(r *testrepo.Repo) error {
		_, err := r.Refs.Land(t.Context(), testrepo.Landing(mine, "r"))
		return err
	}
	creating := func(r *testrepo.Repo) error {
		_, err := r.Refs.Create(t.Context(), newRef("release", first))
		return err
	}

	blobKey, dirKey, firstKey := objectKey(object.KindBlob, blob), objectKey(object.KindTree, dir.ID), objectKey(object.KindChangeset, first)
	for name, tt := range map[string]struct {
		key     string
		content []byte
		do      func(*testrepo.Repo) error
		want    error
	}{
		"file with other content":          {blobKey, pack([]byte("other")), readFile, entity.ErrDamaged},
		"file that is cut off":             {blobKey, large[:len(large)/2], readFile, entity.ErrDamaged},
		"file without content":             {blobKey, []byte{}, readFile, entity.ErrDamaged},
		"file is missing":                  {blobKey, nil, readFile, entity.ErrDamaged},
		"directory with other content":     {dirKey, pack([]byte("other")), readDir, entity.ErrDamaged},
		"directory is missing":             {dirKey, nil, readDir, entity.ErrDamaged},
		"changeset of a ref is missing":    {firstKey, nil, resolve(entity.MainRef), entity.ErrDamaged},
		"changeset in a request":           {firstKey, nil, resolve(first.String()), entity.ErrNotFound},
		"new ref to a damaged changeset":   {firstKey, pack([]byte("other")), creating, entity.ErrDamaged},
		"parent is missing":                {firstKey, nil, reading, entity.ErrDamaged},
		"ancestry is missing":              {ancestryKey(mine), nil, landing, entity.ErrDamaged},
		"ancestry is not JSON":             {ancestryKey(mine), pack([]byte("other")), landing, entity.ErrDamaged},
		"copy that is not an ID":           {copyKey(entity.MainRef, mine), pack([]byte("other")), landing, entity.ErrDamaged},
		"land record that is not a record": {landKey(entity.MainRef, "r"), pack([]byte("other")), landing, entity.ErrDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			r := testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store {
				return altered{s, map[string][]byte{tt.key: tt.content}}
			}), refs)
			if err := tt.do(r); !errors.Is(err, tt.want) || errors.Is(err, entity.ErrInvalid) || errors.Is(err, object.ErrInvalid) {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
}

// TestReady checks that a repository need not exist, and that both stores count.
func TestReady(t *testing.T) {
	blobs, refs := teststores.New(t)
	down := errors.New("down")
	for name, tt := range map[string]struct {
		blobs teststores.Blobs
		refs  teststores.Refs
		want  error
	}{
		"both answer": {blobs, refs, nil},
		"no blobs":    {func(string) (blobstore.Store, error) { return nil, down }, refs, down},
		"no refs":     {blobs, func(string) (refstore.Store, error) { return nil, down }, down},
	} {
		s, err := controller.New(controller.Options{Blobs: tt.blobs, Refs: tt.refs})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Ready(t.Context(), "nothing-here"); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", name, err, tt.want)
		}
	}
}

func TestDefaults(t *testing.T) {
	blobs, refs := teststores.New(t)
	if _, err := controller.New(controller.Options{Blobs: blobs}); err == nil {
		t.Error("New accepted no ref stores")
	}
	s, err := controller.New(controller.Options{Blobs: blobs, Refs: refs})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MaxBlobSize(); got != 2<<30 {
		t.Errorf("the largest file is %d bytes, want 2 GiB", got)
	}
}
