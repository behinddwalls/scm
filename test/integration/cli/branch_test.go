package cli_test

import (
	"strings"
	"testing"

	"github.com/behinddwalls/scm/cli/command"
)

func TestBranch(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	u.scm("branch", "release")
	wantAll(t, u.scm("branch"), "  main\n", "  release\n")
	u.write("src/a", "2")
	u.scm("commit", "-m", "Only on main")
	u.scm("land")

	other := newUser(t, url)
	other.scm("checkout", "--branch", "release", "project")
	other = other.in("project")
	if other.read("src/a") != "1" {
		t.Error("the branch moved along with main")
	}
	other.write("fix", "")
	other.scm("commit", "-m", "Only on release")
	other.scm("land")
	if got := u.scm("log", "main"); strings.Contains(got, "Only on release") {
		t.Error("landing on the branch moved main")
	}
	wantAll(t, u.scm("log", "release"), "Only on release", "Start")
	u.scm("branch", "hotfix", "release")
	wantAll(t, u.scm("log", "hotfix"), "Only on release")
	if got := u.try("branch", "release"); got.code != command.ExitError {
		t.Errorf("creating a branch twice: %+v", got)
	}
}
