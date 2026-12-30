// Package testrepo has a repository for tests to work on through the controllers.
package testrepo

import (
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// Name is the name of the repository.
const Name = "test"

// Ada makes all changes.
var Ada = entity.Person{Name: "Ada", Email: "ada@example.com"}

// Repo is a repository on a server of its own, which has nothing in its cache.
type Repo struct {
	*controller.Controllers
	// The stores of the repository, to look behind the controllers.
	BlobStore blobstore.Store
	RefStore  refstore.Store

	t *testing.T
}

// Open opens the repository that is in the given stores.
func Open(t *testing.T, blobs teststores.Blobs, refs teststores.Refs) *Repo {
	t.Helper()
	c, err := controller.New(controller.Options{Blobs: blobs, Refs: refs, MaxBlobSize: 32 << 20})
	if err != nil {
		t.Fatal(err)
	}
	r := &Repo{Controllers: c, t: t}
	if r.BlobStore, err = blobs(Name); err != nil {
		t.Fatal(err)
	}
	if r.RefStore, err = refs(Name); err != nil {
		t.Fatal(err)
	}
	return r
}

// New returns an empty repository on the local disk.
func New(t *testing.T) *Repo {
	t.Helper()
	blobs, refs := teststores.New(t)
	return Open(t, blobs, refs)
}

// Write returns the change that puts text at a path, storing it if needed.
func (r *Repo) Write(path, text string) object.Change {
	r.t.Helper()
	ids, err := r.Blobs.PutAll(r.t.Context(), Name, [][]byte{[]byte(text)})
	if err != nil {
		r.t.Fatal(err)
	}
	return object.Change{Path: path, Mode: object.ModeFile, ID: ids[0]}
}

// Remove returns the change that deletes a file.
func Remove(path string) object.Change { return object.Change{Path: path, Deleted: true} }

// Commit makes a changeset.
func (r *Repo) Commit(base object.ID, changes ...object.Change) object.ID {
	r.t.Helper()
	c, err := r.Changesets.Create(r.t.Context(), entity.CreateChangesetRequest{Repo: Name, By: Ada, Base: base, Changes: changes, Message: "change"})
	if err != nil {
		r.t.Fatal(err)
	}
	return c.ID
}

// StartMain makes a first changeset with some files and points main at it. Each file
// holds the text "original" and its path.
func (r *Repo) StartMain(files ...string) object.ID {
	r.t.Helper()
	var changes []object.Change
	for _, f := range files {
		changes = append(changes, r.Write(f, "original "+f))
	}
	id := r.Commit(object.ID{}, changes...)
	r.CreateRef(entity.MainRef, id)
	return id
}

// CreateRef creates a ref.
func (r *Repo) CreateRef(name string, id object.ID) {
	r.t.Helper()
	if _, err := r.Refs.Create(r.t.Context(), entity.CreateRefRequest{Repo: Name, By: Ada, Name: name, Changeset: id}); err != nil {
		r.t.Fatal(err)
	}
}

// Landing is a request to land a changeset on main.
func Landing(id object.ID, requestID string) entity.LandRequest {
	return entity.LandRequest{Repo: Name, By: Ada, Ref: entity.MainRef, Changeset: id, RequestID: requestID}
}

// Land lands a changeset on main.
func (r *Repo) Land(id object.ID, requestID string) entity.LandResult {
	r.t.Helper()
	result, err := r.Refs.Land(r.t.Context(), Landing(id, requestID))
	if err != nil {
		r.t.Fatalf("land: %v", err)
	}
	return result
}

// Main returns the changeset that main points at.
func (r *Repo) Main() object.ID {
	r.t.Helper()
	ref, err := r.Refs.Get(r.t.Context(), Name, entity.MainRef)
	if err != nil {
		r.t.Fatal(err)
	}
	return ref.Changeset
}

// Changeset returns a changeset.
func (r *Repo) Changeset(id object.ID) entity.Changeset {
	r.t.Helper()
	c, err := r.Changesets.Get(r.t.Context(), Name, id.String())
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// Contents returns every file in a changeset, by path, with its text.
func (r *Repo) Contents(id object.ID) map[string]string {
	r.t.Helper()
	out := map[string]string{}
	var walk func(tree object.ID, prefix string)
	walk = func(tree object.ID, prefix string) {
		for dir, err := range r.Files.Trees(r.t.Context(), Name, []object.ID{tree}) {
			if err != nil {
				r.t.Fatal(err)
			}
			if len(dir.Entries) == 0 && prefix != "" {
				r.t.Errorf("directory %s is empty", prefix)
			}
			for _, e := range dir.Entries {
				if e.Mode == object.ModeDir {
					walk(e.ID, prefix+e.Name+"/")
					continue
				}
				text, err := r.Read(e.ID)
				if err != nil {
					r.t.Fatal(err)
				}
				out[prefix+e.Name] = string(text)
			}
		}
	}
	walk(r.Changeset(id).Tree, "")
	return out
}

// Read returns the content of one blob.
func (r *Repo) Read(id object.ID) (content []byte, err error) {
	for piece, err := range r.Blobs.Read(r.t.Context(), Name, []object.ID{id}) {
		if err != nil {
			return nil, err
		}
		content = append(content, piece.Data...)
	}
	return content, nil
}

// OpenFlaky opens the repository on a server of its own, whose storage calls fail at
// the given rate.
func OpenFlaky(t *testing.T, blobs teststores.Blobs, refs teststores.Refs, rate float64) *Repo {
	t.Helper()
	return Open(t, blobs.Flaky(rate), refs.Flaky(rate))
}
