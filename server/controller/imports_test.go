package controller_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
)

// gitID makes a fake but well-formed git commit ID.
func gitID(n int) string { return fmt.Sprintf("%040x", n) }

// finishing is a request to finish the import of a commit.
func finishing(branch, commit string, updateMain bool) entity.FinishImportRequest {
	return entity.FinishImportRequest{Repo: testrepo.Name, By: testrepo.Ada, Branch: branch, Commit: commit, UpdateMain: updateMain}
}

func TestImport(t *testing.T) {
	r := testrepo.New(t)
	when := object.Signature{Name: "Linus", Unix: 1e9, OffsetMinutes: -420}
	gitCommit := func(n int, parents []int, changes ...object.Change) entity.GitCommit {
		c := entity.GitCommit{ID: gitID(n), Changes: changes, Author: when, Committer: when, Message: fmt.Sprint("commit ", n)}
		for _, p := range parents {
			c.Parents = append(c.Parents, gitID(p))
		}
		return c
	}
	// 1 - 2 - 4 (merge) - 5 (empty), with 3 on the side.
	commits := []entity.GitCommit{
		gitCommit(1, nil, r.Write("a", "1")),
		gitCommit(2, []int{1}, r.Write("a", "2")),
		gitCommit(3, []int{1}, r.Write("b", "3")),
		gitCommit(4, []int{2, 3}, r.Write("b", "3")),
		gitCommit(5, []int{4}),
	}
	ids, err := r.Imports.Commits(t.Context(), testrepo.Name, commits[:3])
	if err != nil {
		t.Fatal(err)
	}
	rest, err := r.Imports.Commits(t.Context(), testrepo.Name, commits[2:])
	if err != nil {
		t.Fatal(err)
	}
	if rest[0] != ids[2] {
		t.Error("importing a commit again gave another changeset")
	}
	ids = append(ids, rest[1:]...)
	if merge := r.Changeset(ids[3]); !slices.Equal(merge.Parents, []object.ID{ids[1], ids[2]}) || merge.Labels[entity.GitCommitLabel] != gitID(4) || merge.Author != when {
		t.Errorf("merge was imported as %+v", merge)
	}
	if f := r.Contents(ids[4]); len(f) != 2 || f["a"] != "2" || f["b"] != "3" {
		t.Errorf("files are %v", f)
	}
	// The merge changed b, but a is as in its first parent.
	for path, want := range map[string][]object.ID{"a": {ids[1], ids[0]}, "b": {ids[3]}} {
		if got, _ := fileHistory(t, r, ids[4], path, 10); !slices.Equal(got, want) {
			t.Errorf("history of %s is %v, want %v", path, got, want)
		}
	}
	found, err := r.Imports.Find(t.Context(), testrepo.Name, []string{gitID(9), gitID(4)})
	if err != nil || !found[0].IsZero() || found[1] != ids[3] {
		t.Errorf("Find returned %v, %v", found, err)
	}

	if _, err := r.Imports.Commits(t.Context(), testrepo.Name, []entity.GitCommit{gitCommit(7, []int{8})}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("unknown parent gave %v, want ErrInvalid", err)
	}
	if _, err := r.Imports.Commits(t.Context(), testrepo.Name, []entity.GitCommit{{ID: "abc"}}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("short commit ID gave %v, want ErrInvalid", err)
	}

	finish := func(n int, updateMain bool) (git, main object.ID) {
		t.Helper()
		g, m, err := r.Imports.Finish(t.Context(), finishing("trunk", gitID(n), updateMain))
		if err != nil {
			t.Fatal(err)
		}
		return g.Changeset, m.Changeset
	}
	if git, main := finish(2, false); git != ids[1] || !main.IsZero() {
		t.Errorf("without updateMain: git at %s, main at %s", git, main)
	}
	for range 2 { // repeating is harmless
		if git, main := finish(4, true); git != ids[3] || main != ids[3] {
			t.Errorf("first import: git at %s, main at %s", git, main)
		}
	}
	// Git's history may be rewritten.
	if git, main := finish(3, true); git != ids[2] || main != ids[2] {
		t.Errorf("rewritten: git at %s, main at %s", git, main)
	}
	// Once something lands here, main is no longer git's to move.
	local := r.Commit(ids[2], r.Write("local", "x"))
	r.Land(local, "local")
	if git, main := finish(5, true); git != ids[4] || main != local {
		t.Errorf("after a local change: git at %s, main at %s", git, main)
	}
}

// TestRebasedImportIsLocal checks that an imported changeset that was rebased
// here no longer counts as git's.
func TestRebasedImportIsLocal(t *testing.T) {
	r := testrepo.New(t)
	ids, err := r.Imports.Commits(t.Context(), testrepo.Name, []entity.GitCommit{
		{ID: gitID(1), Changes: []object.Change{r.Write("a", "1")}},
		{ID: gitID(2), Parents: []string{gitID(1)}, Changes: []object.Change{r.Write("b", "2")}},
		{ID: gitID(3), Parents: []string{gitID(1)}, Changes: []object.Change{r.Write("c", "3")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Imports.Finish(t.Context(), finishing("main", gitID(2), true)); err != nil {
		t.Fatal(err)
	}
	landed := r.Land(ids[2], "side").Changeset
	if _, main, err := r.Imports.Finish(t.Context(), finishing("main", gitID(2), true)); err != nil || main.Changeset != landed {
		t.Errorf("main moved from %s to %s, %v", landed, main.Changeset, err)
	}
}

func TestConcurrentImports(t *testing.T) {
	r := testrepo.New(t)
	commits := []entity.GitCommit{{ID: gitID(1), Changes: []object.Change{r.Write("a", "0")}}}
	for i := 2; i <= 40; i++ {
		commits = append(commits, entity.GitCommit{ID: gitID(i), Parents: []string{gitID(i - 1)}, Changes: []object.Change{r.Write("a", fmt.Sprint(i))}})
	}
	results := make([][]object.ID, 4)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			var err error
			if results[i], err = r.Imports.Commits(t.Context(), testrepo.Name, commits); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, ids := range results[1:] {
		if !slices.Equal(ids, results[0]) {
			t.Error("importing the same commits at once gave different changesets")
		}
	}
}
