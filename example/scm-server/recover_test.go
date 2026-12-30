package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"

	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// TestRecoverCommand checks what the command says about each ref of a restored
// database.
func TestRecoverCommand(t *testing.T) {
	ctx := t.Context()
	c, err := readConfig(env{"SCM_DATA_DIR": filepath.Join(t.TempDir(), "data")}.get)
	if err != nil {
		t.Fatal(err)
	}
	backup := landAndRestore(t, c, "main", "release")

	recovered := func(ref, want string) {
		t.Helper()
		var out bytes.Buffer
		if err := recoverRefs(ctx, c, &out, "demo", ref); err != nil {
			t.Errorf("recovering %q: %v", ref, err)
		}
		if out.String() != want {
			t.Errorf("recovering %q printed\n%swant\n%s", ref, &out, want)
		}
	}
	const hint = "Refs made after the backup are not in this list. For each of them, run: scm-server recover demo <ref>\n"
	recovered("main", "main moved from version 1 to 2\n")
	recovered("", "main was already at the end of its log, version 2\nrelease moved from version 1 to 2\n"+hint)

	// A row that is not the one in the log can't be recovered, but others can.
	refs, closeRefs, err := newRefs(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRefs()
	store, err := refs.For(refstore.Config{Repo: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	wrong := backup["main"]
	wrong.Entry = []byte("{}")
	if err := store.Update(ctx, wrong, 2); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := recoverRefs(ctx, c, &out, "demo", ""); err == nil || !strings.Contains(err.Error(), "1 of the 2 refs") {
		t.Errorf("got %v, want an error about one ref", err)
	}
	if text := out.String(); !strings.Contains(text, "main was not recovered: ") || !strings.Contains(text, "release was already at the end") {
		t.Errorf("the command printed\n%s", text)
	}
}

// landAndRestore makes refs, lands a change on each, and puts back the rows from
// before the change. It returns those rows.
func landAndRestore(t *testing.T, c config, names ...string) map[string]refstore.Ref {
	t.Helper()
	ctx := context.Background()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	blobs, err := newBlobs(ctx, c)
	check(err)
	refs, closeRefs, err := newRefs(ctx, c)
	check(err)
	defer closeRefs()
	controllers, err := controller.New(controller.Options{Blobs: blobs, Refs: refs})
	check(err)
	store, err := refs.For(refstore.Config{Repo: "demo"})
	check(err)

	by := entity.Person{Name: "Ada"}
	files, err := controllers.Blobs.PutAll(ctx, "demo", [][]byte{[]byte("hello")})
	check(err)
	commit := func(base object.ID, path string) object.ID {
		c, err := controllers.Changesets.Create(ctx, entity.CreateChangesetRequest{
			Repo: "demo", By: by, Base: base, Changes: []object.Change{{Path: path, Mode: object.ModeFile, ID: files[0]}},
		})
		check(err)
		return c.ID
	}
	first := commit(object.ID{}, "a")
	second := commit(first, "b")
	backup := map[string]refstore.Ref{}
	for _, name := range names {
		_, err := controllers.Refs.Create(ctx, entity.CreateRefRequest{Repo: "demo", By: by, Name: name, Changeset: first})
		check(err)
		backup[name], err = store.Get(ctx, name)
		check(err)
		_, err = controllers.Refs.Land(ctx, entity.LandRequest{Repo: "demo", By: by, Ref: name, Changeset: second, RequestID: "one"})
		check(err)
		check(store.Update(ctx, backup[name], 2))
	}
	return backup
}
