package cli

import (
	"strings"
	"testing"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
)

func TestPrintChangeset(t *testing.T) {
	var out strings.Builder
	printChangeset(&out, &scmv1.Changeset{
		Id: "sha256-1", Message: "Fix it\n\nAt last.\n",
		Author: &scmv1.Signature{Name: "Ada", Email: "ada@example.com", UnixSeconds: 1e9, OffsetMinutes: 120},
	})
	want := `changeset sha256-1
Author: Ada <ada@example.com>
Date:   Sun Sep 9 03:46:40 2001 +0200

    Fix it
    
    At last.
`
	if out.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", out.String(), want)
	}
}

func TestLogAndShow(t *testing.T) {
	_, url := startServer(t)
	ada := newProject(t, url)
	bob := newUser(t, url)
	bob.scm("checkout", "project")
	bob = bob.in("project")
	bob.write("src/a", "2")
	bob.scm("commit", "-m", "Change a\n\nIn detail.")

	if got := ada.scm("log", "main"); strings.Contains(got, "Change a") {
		t.Error("the commit is on main before landing")
	}
	bob.write("b", "1")
	bob.scm("commit", "-m", "Add b")
	bob.scm("land")

	log := ada.scm("log", "main")
	wantAll(t, log,
		"Author: Ada <ada@example.com>\nDate:   ",
		"    Change a\n    \n    In detail.\n")
	last := -1
	for _, m := range []string{"Add b", "Change a", "Start"} {
		i := strings.Index(log, "    "+m+"\n")
		if i <= last {
			t.Errorf("%q is missing or out of order:\n%s", m, log)
		}
		last = i
	}
	if got := ada.scm("log"); strings.Contains(got, "Change a") {
		t.Error("log without a revision goes past what is checked out")
	}
	if got := ada.scm("log", "main", "-n", "1"); strings.Count(got, "changeset ") != 1 {
		t.Errorf("log -n 1 printed\n%s", got)
	}
	wantAll(t, bob.scm("show"), "    Add b\n", "  changed  b\n")
	wantAll(t, ada.scm("show", "main"), "    Add b\n")

	outside := ada.in("..")
	wantAll(t, outside.scm("log", "--repo", "project"), "Add b")
	if got := outside.try("log"); got.code != ExitUsage || !strings.Contains(got.err, "--repo") {
		t.Errorf("log with no repository: %+v", got)
	}
	if got := ada.try("log", "nonsense"); got.code != ExitError {
		t.Errorf("log of a missing revision: %+v", got)
	}
	if got := ada.try("log", "-n", "0"); got.code != ExitUsage {
		t.Errorf("log -n 0: %+v", got)
	}
}

func TestHistoryOfNewRepository(t *testing.T) {
	_, url := startServer(t)
	u := newUser(t, url)
	u.scm("checkout", "--create", "project")
	if got := u.in("project").try("log"); got.code != ExitError || !strings.Contains(got.err, "no changesets yet") {
		t.Errorf("log before the first commit: %+v", got)
	}
}

// Messages come from other people, and must not control the terminal.
func TestLogHidesControlCharacters(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	u.write("a", "1")
	u.scm("commit", "-m", "Clear\x1b[2J the screen")
	if got := u.scm("log"); strings.Contains(got, "\x1b") {
		t.Errorf("log printed an escape character: %q", got)
	}
}

func TestCat(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	u.write("src/a", "edited")
	if got := u.in("src").scm("cat", "a"); got != "1" {
		t.Errorf("cat in a folder of the checkout = %q", got)
	}
	if got := u.scm("cat", "--revision", "main", "src/a"); got != "1" {
		t.Errorf("cat --revision = %q", got)
	}
	outside := &user{t: t, app: u.app, dir: t.TempDir()}
	if got := outside.scm("cat", "--repo", "project", "src/a"); got != "1" {
		t.Errorf("cat --repo = %q", got)
	}
	if got := outside.try("cat", "src/a"); got.code != ExitUsage {
		t.Errorf("cat with no repository: %+v", got)
	}
	if got := u.try("cat", "../x"); got.code != ExitUsage {
		t.Errorf("cat outside the checkout: %+v", got)
	}
	if got := u.try("cat", "missing"); got.code != ExitError {
		t.Errorf("cat of a missing file: %+v", got)
	}
}
