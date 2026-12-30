package cli_test

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/cli/command"
)

func TestPartialCheckout(t *testing.T) {
	_, url := startServer(t)
	ada := newProject(t, url) // README and src/a
	ada.write("src/app/main", "1")
	ada.write("src/lib/util", "1")
	ada.write("docs/deep/x", "1")
	ada.write("media/big", "1")
	ada.write(".gitignore", "*.log\n")
	ada.land("Grow")

	bob := newUser(t, url)
	bob.scm("checkout", "project", "--only", "src/app", "--only", "docs/")
	bob = bob.in("project")
	want := map[string]string{
		"README": "- hello\n", ".gitignore": "- *.log\n", "src/a": "- 1", "src/app/main": "- 1", "docs/deep/x": "- 1",
	}
	if got := tree(t, bob.dir); !maps.Equal(got, want) {
		t.Fatalf("a partial checkout has %v, want %v", got, want)
	}
	if got := bob.scm("status"); got != "project, branch main\nPartial checkout of: docs, src/app\nNo edits.\n" {
		t.Errorf("status = %q", got)
	}

	// Others change files on both sides of the line.
	ada.write("media/big", "2")
	ada.write("docs/new", "ada's")
	ada.land("More")
	bob.scm("sync")
	want["docs/new"] = "- ada's"
	if got := tree(t, bob.dir); !maps.Equal(got, want) {
		t.Errorf("after a sync it has %v, want %v", got, want)
	}

	// New files count only where the rest of the folder is known.
	bob.write("top", "bob's")
	bob.write("src/app/new", "bob's")
	bob.write("src/lib/lost", "bob's")
	got := bob.try("commit", "-m", "Bob's")
	if got.code != command.ExitOK || !strings.Contains(got.err, "leaving out src/lib/lost") || strings.Contains(got.out, "lost") {
		t.Fatalf("commit: %+v", got)
	}
	must(t, os.RemoveAll(bob.path("src/lib")))
	bob.scm("land")
	ada.scm("sync")
	all := tree(t, ada.dir)
	for name, content := range map[string]string{
		"media/big": "- 2", "src/lib/util": "- 1", "top": "- bob's", "src/app/new": "- bob's",
	} {
		if all[name] != content {
			t.Errorf("on main %s is %q, want %q", name, all[name], content)
		}
	}

	// A file named like a folder that is not here would delete that folder.
	bob.write("media", "bob's")
	if got := bob.try("commit", "-m", "Oops"); got.code != command.ExitError || !strings.Contains(got.err, "media: is a directory") || !strings.Contains(got.err, "rename the file") {
		t.Errorf("a file in place of a hidden folder: %+v", got)
	}
	must(t, os.Remove(bob.path("media")))

	// A folder that is here can make way for a file, as in a full checkout.
	must(t, os.RemoveAll(bob.path("docs")))
	bob.write("docs", "bob's")
	bob.land("Replace a folder")
	if got := ada.scm("cat", "--revision", "main", "docs"); got != "bob's" {
		t.Errorf("docs is %q", got)
	}
}

func TestPartialCheckoutRefusals(t *testing.T) {
	_, url := startServer(t)
	newProject(t, url)
	other := newUser(t, url)
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"checkout", "project", "--only", "nonsense"}, command.ExitError},
		{[]string{"checkout", "project", "--only", "../x"}, command.ExitUsage},
		{[]string{"checkout", "--create", "other", "--only", "src"}, command.ExitUsage},
	} {
		if got := other.try(tc.args...); got.code != tc.code {
			t.Errorf("scm %q: %+v, want exit %d", tc.args, got, tc.code)
		}
	}
	if left := tree(t, other.dir); len(left) != 0 {
		t.Errorf("a refused checkout left %v", left)
	}
}
