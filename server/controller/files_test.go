package controller_test

import (
	"testing"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
)

// TestTreesTwice checks that a caller can go through the same directories again.
func TestTreesTwice(t *testing.T) {
	r := testrepo.New(t)
	root := r.Changeset(r.StartMain("dir/a")).Tree
	trees := r.Files.Trees(t.Context(), testrepo.Name, []object.ID{root, root})
	for i := range 2 {
		n := 0
		for tree, err := range trees {
			if err != nil || tree.ID != root {
				t.Fatalf("got %v, %v, want %v", tree.ID, err, root)
			}
			n++
		}
		if n != 2 {
			t.Errorf("pass %d gave %d directories, want 2", i+1, n)
		}
	}
}
