package cli_test

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/cli/command"
)

const poem = "one\ntwo\nthree\nfour\nfive\nsix\nseven\n"

// pair returns two checkouts of a project that also has a poem.
func pair(t *testing.T) (*testServer, *user, *user) {
	t.Helper()
	f, url := startServer(t)
	ada := newProject(t, url)
	ada.write("poem", poem)
	ada.write("docs/x", "x")
	ada.scm("commit", "-m", "Poem")
	ada.scm("land")
	bob := newUser(t, url)
	bob.scm("checkout", "project")
	return f, ada, bob.in("project")
}

func (u *user) land(message string) {
	u.t.Helper()
	u.scm("commit", "-m", message)
	u.scm("land")
}

func TestSyncTakesNewFiles(t *testing.T) {
	_, ada, bob := pair(t)
	must(t, os.RemoveAll(ada.path("docs")))
	ada.write("docs", "now a file")
	must(t, os.Remove(ada.path("README")))
	ada.write("README/a", "now a folder")
	ada.write("src/a", "2")
	must(t, os.Chmod(ada.path("poem"), 0o755))
	ada.land("Move things")

	wantAll(t, bob.scm("sync"), "Now at sha256-")
	if want, got := tree(t, ada.dir), tree(t, bob.dir); !maps.Equal(got, want) {
		t.Errorf("after a sync the files are %v, want %v", got, want)
	}
	wantAll(t, bob.scm("status"), "No edits.")
	wantAll(t, bob.scm("sync"), "Already up to date.")
}

func TestSyncKeepsEdits(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("poem", strings.Replace(poem, "one", "ONE", 1))
	ada.write("src/a", "same")
	ada.write("docs/x", "ada's")
	must(t, os.Remove(ada.path("README")))
	ada.land("Ada's edits")

	bob.write("poem", strings.Replace(poem, "seven", "SEVEN", 1))
	bob.write("src/a", "same")
	bob.write("README", "bob's")
	must(t, os.Remove(bob.path("docs/x")))
	bob.write("new", "bob's")
	out := bob.scm("sync")
	wantAll(t, out, "combined with new ones in:\n  poem\n", "your next commit replaces theirs:\n  README\n  docs/x\n")

	want := strings.NewReplacer("one", "ONE", "seven", "SEVEN").Replace(poem)
	if got := bob.read("poem"); got != want {
		t.Errorf("the merged file is %q, want %q", got, want)
	}
	if got := bob.scm("status"); got != "project, branch main\n  added     README\n  deleted   docs/x\n  added     new\n  modified  poem\n" {
		t.Errorf("status after the sync:\n%s", got)
	}
	bob.land("Bob's edits")
	if got := ada.scm("cat", "--revision", "main", "poem"); got != want {
		t.Errorf("main has %q, want %q", got, want)
	}
}

func TestSyncResolvesALandConflict(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("poem", strings.Replace(poem, "four", "ada", 1))
	ada.land("Ada's line")

	bob.write("poem", strings.Replace(poem, "four", "bob", 1))
	bob.scm("commit", "-m", "Bob's line")
	bob.write("other", "bob's")
	bob.scm("commit", "-m", "Bob's file")
	bob.write("uncommitted", "bob's")
	if got := bob.try("land"); got.code != command.ExitError || !strings.Contains(got.err, "scm sync") {
		t.Fatalf("land: %+v", got)
	}
	wantAll(t, bob.scm("sync"), "Conflicts.", "  poem\n", "edits again (2)")
	wantAll(t, bob.read("poem"), "three\n<<<<<<< yours\nbob\n=======\nada\n>>>>>>> main\nfive\n")
	for _, args := range [][]string{{"commit", "-m", "Oops"}, {"sync"}} {
		if got := bob.try(args...); got.code != command.ExitError || !strings.Contains(got.err, "  poem\n") {
			t.Errorf("%s with a conflict left: %+v", args[0], got)
		}
	}
	bob.write("poem", strings.Replace(poem, "four", "both", 1))
	wantAll(t, bob.scm("status"), "modified  poem", "added     other", "added     uncommitted")
	bob.land("Both lines")
	ada.scm("sync")
	if want, got := tree(t, bob.dir), tree(t, ada.dir); !maps.Equal(got, want) {
		t.Errorf("the checkouts differ: %v and %v", got, want)
	}
}

func TestSyncAfterRebasedLand(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("ada", "1")
	ada.land("Ada's file")
	bob.write("bob", "1")
	bob.land("Bob's file") // lands on top of Ada's
	bob.scm("sync")
	wantAll(t, bob.scm("status"), "No edits.")
	if bob.read("ada") != "1" || bob.read("bob") != "1" {
		t.Error("the sync lost a file")
	}
}

func TestSyncRefusesFileAgainstFolder(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("thing/a", "ada's")
	ada.land("A folder")
	bob.write("thing", "bob's")
	before := tree(t, bob.dir)
	if got := bob.try("sync"); got.code != command.ExitError || !strings.Contains(got.err, "thing is a file on one side") {
		t.Errorf("sync: %+v", got)
	}
	if got := tree(t, bob.dir); !maps.Equal(got, before) {
		t.Errorf("a refused sync changed files: %v", got)
	}
}

// If a sync is interrupted after it wrote a file with a conflict, the next one
// must not merge that file again, which would put markers inside markers.
func TestSyncInterruptedAfterConflict(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("poem", strings.Replace(poem, "four", "ada", 1))
	ada.write("z.log", "ada's")
	ada.land("Change a line")
	bob.write("poem", strings.Replace(poem, "four", "bob", 1))
	bob.write(".gitignore", "*.log\n")
	bob.write("z.log", "mine") // stops the sync before it writes the poem
	if got := bob.try("sync"); got.code != command.ExitError {
		t.Fatalf("sync: %+v", got)
	}
	conflict := "one\ntwo\nthree\n<<<<<<< yours\nbob\n=======\nada\n>>>>>>> main\nfive\nsix\nseven\n"
	bob.write("poem", conflict) // as if it had come that far
	must(t, os.Remove(bob.path("z.log")))
	wantAll(t, bob.scm("sync"), "Conflicts.", "  poem\n")
	if got := bob.read("poem"); got != conflict {
		t.Errorf("the file is now\n%s", got)
	}
	wantAll(t, bob.scm("status"), "Conflicts.", "marker lines:\n  poem\n")
	if got := bob.try("commit", "-m", "Oops"); got.code != command.ExitError || !strings.Contains(got.err, "  poem\n") {
		t.Errorf("commit with a conflict left: %+v", got)
	}
}

// A file that was combined before the interruption must not be combined again.
// Its repeated lines can match the old version in another way than they did the
// first time, and then the same change is applied twice.
func TestSyncInterruptedAfterCombining(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("list", "milk\neggs\n")
	ada.land("A list")
	bob.scm("sync")
	ada.write("list", "milk\neggs\neggs\n")
	ada.write("z.log", "ada's")
	ada.land("More eggs")
	bob.write("list", "eggs\n")
	bob.write(".gitignore", "*.log\n")
	bob.write("z.log", "mine") // stops the sync before it writes the list
	if got := bob.try("sync"); got.code != command.ExitError {
		t.Fatalf("sync: %+v", got)
	}
	bob.write("list", "eggs\neggs\n") // as if it had come that far
	must(t, os.Remove(bob.path("z.log")))
	wantAll(t, bob.scm("sync"), "combined with new ones in:\n  list\n")
	if got := bob.read("list"); got != "eggs\neggs\n" {
		t.Errorf("the list is now %q", got)
	}
}

// An ignored file in the way stops a sync halfway. It must not be lost, and
// the sync has to finish properly once it is gone.
func TestInterruptedSync(t *testing.T) {
	_, ada, bob := pair(t)
	ada.write("src/a", "2")
	ada.write("poem", strings.Replace(poem, "one", "ONE", 1))
	ada.write("z.log", "ada's")
	ada.land("Add a log")
	bob.write("poem", strings.Replace(poem, "seven", "SEVEN", 1))
	bob.write(".gitignore", "*.log\n")
	bob.write("z.log", "mine")
	if got := bob.try("sync"); got.code != command.ExitError || !strings.Contains(got.err, "z.log") {
		t.Fatalf("sync: %+v", got)
	}
	if bob.read("z.log") != "mine" {
		t.Error("the sync replaced an ignored file")
	}
	for _, args := range [][]string{{"commit", "-m", "Too early"}, {"land"}} {
		if got := bob.try(args...); got.code != command.ExitError || !strings.Contains(got.err, "interrupted") {
			t.Errorf("%s during a sync: %+v", args[0], got)
		}
	}
	wantAll(t, bob.scm("status"), "A sync was interrupted.")
	must(t, os.Remove(bob.path("z.log")))
	ada.write("src/a", "3") // main moves on in the meantime
	ada.land("Another edit")
	wantAll(t, bob.scm("sync"), "combined with new ones in:\n  poem\n")
	if bob.read("z.log") != "ada's" || bob.read("src/a") != "3" {
		t.Error("the sync did not finish")
	}
	wantAll(t, bob.scm("status"), "added     .gitignore\n  modified  poem\n")
	if want := strings.NewReplacer("one", "ONE", "seven", "SEVEN").Replace(poem); bob.read("poem") != want {
		t.Errorf("the merged file is %q", bob.read("poem"))
	}
}
