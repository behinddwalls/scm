package cli_test

import (
	"cmp"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/behinddwalls/scm/cli/command"
)

// user is one person at one machine, logged in to a server.
type user struct {
	t   *testing.T
	app *testApp
	dir string // the folder that commands run in
}

func newUser(t *testing.T, serverURL string) *user {
	t.Helper()
	u := &user{t: t, app: newTestApp(t), dir: t.TempDir()}
	if got := u.app.runIn(t, u.dir, "secret", "login", serverURL); got.code != command.ExitOK {
		t.Fatalf("login: %s", got.err)
	}
	return u
}

func (u *user) in(dir string) *user {
	return &user{t: u.t, app: u.app, dir: filepath.Join(u.dir, dir)}
}

func (u *user) try(args ...string) result {
	u.t.Helper()
	return u.app.runIn(u.t, u.dir, "", args...)
}

func (u *user) scm(args ...string) string {
	u.t.Helper()
	got := u.try(args...)
	if got.code != command.ExitOK {
		u.t.Fatalf("scm %q: exit %d\n%s%s", args, got.code, got.out, got.err)
	}
	return got.out
}

func (u *user) write(name, content string) {
	u.t.Helper()
	name = filepath.Join(u.dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		u.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		u.t.Fatal(err)
	}
}

func (u *user) read(name string) string {
	u.t.Helper()
	b, err := os.ReadFile(filepath.Join(u.dir, name))
	if err != nil {
		u.t.Fatal(err)
	}
	return string(b)
}

func wantAll(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("output lacks %q:\n%s", p, text)
		}
	}
}

// newProject starts a repository that holds README and src/a, and returns its
// author's checkout.
func newProject(t *testing.T, serverURL string) *user {
	t.Helper()
	u := newUser(t, serverURL)
	u.scm("checkout", "--create", "project")
	u = u.in("project")
	u.write("README", "hello\n")
	u.write("src/a", "1")
	u.scm("commit", "-m", "Start")
	u.scm("land")
	return u
}

// onMain returns the files of a new checkout of main.
func onMain(t *testing.T, serverURL string) map[string]string {
	t.Helper()
	u := newUser(t, serverURL)
	u.scm("checkout", "project")
	u = u.in("project")
	files := make(map[string]string)
	err := fs.WalkDir(os.DirFS(u.dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() == ".scm" {
			return cmp.Or(err, fs.SkipDir)
		}
		if !d.IsDir() {
			files[p] = u.read(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestIgnoreFileForAllCheckouts(t *testing.T) {
	_, url := startServer(t)
	newProject(t, url)
	bob := newUser(t, url)
	bob.scm("checkout", "project")
	bob = bob.in("project")
	bob.write(".DS_Store", "noise")
	wantAll(t, bob.scm("status"), "added     .DS_Store")

	// The file that the help names has to be the one that works.
	var named string
	for line := range strings.Lines(bob.scm("commit", "--help")) {
		if line = strings.TrimSpace(line); filepath.IsAbs(line) {
			named = line
		}
	}
	if err := os.WriteFile(named, []byte(".DS_Store\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantAll(t, bob.scm("status"), "No edits.")
}

func TestEverydayWork(t *testing.T) {
	server, url := startServer(t)
	newProject(t, url)
	bob := newUser(t, url)
	wantAll(t, bob.scm("checkout", "project"), "2 files")
	bob = bob.in("project")
	if bob.read("README") != "hello\n" || bob.read("src/a") != "1" {
		t.Error("the checkout has the wrong content")
	}

	bob.write(".gitignore", "*.log\n")
	bob.write("debug.log", "noise")
	bob.write("src/a", "2")
	bob.write("copy", "2")
	if err := os.Remove(filepath.Join(bob.dir, "README")); err != nil {
		t.Fatal(err)
	}
	out := bob.in("src").scm("commit", "-m", "Change things\n\nIn detail.")
	wantAll(t, out, "added     .gitignore", "added     copy", "modified  src/a", "deleted   README")
	if strings.Contains(out, "debug.log") {
		t.Error("an ignored file was committed")
	}
	if got := bob.try("commit", "-m", "again"); got.code != command.ExitError || !strings.Contains(got.err, "nothing to commit") {
		t.Errorf("an empty commit: %+v", got)
	}

	// Main has it only once it lands.
	want := []string{"Start"}
	if got := server.messages(); !slices.Equal(got, want) {
		t.Errorf("before landing, main has %q", got)
	}
	wantAll(t, bob.scm("land"), "Landed sha256-")
	want = []string{"Change things\n\nIn detail.", "Start"}
	if got := server.messages(); !slices.Equal(got, want) {
		t.Errorf("main has %q, want %q", got, want)
	}
	files := map[string]string{".gitignore": "*.log\n", "src/a": "2", "copy": "2"}
	if got := onMain(t, url); !maps.Equal(got, files) {
		t.Errorf("a new checkout has %q, want %q", got, files)
	}
	if got := bob.try("land"); got.code != command.ExitError || !strings.Contains(got.err, "nothing to land") {
		t.Errorf("landing twice: %+v", got)
	}
}

func TestLandOnTopOfOthers(t *testing.T) {
	server, url := startServer(t)
	ada := newProject(t, url)
	bob := newUser(t, url)
	bob.scm("checkout", "project")
	bob = bob.in("project")

	ada.write("ada", "1")
	ada.scm("commit", "-m", "Ada 1")
	ada.write("ada", "2")
	ada.scm("commit", "-m", "Ada 2")
	bob.write("bob", "1")
	bob.scm("commit", "-m", "Bob 1")
	bob.scm("land")
	wantAll(t, ada.scm("land"), "had moved on")

	// Ada's checkout still has the old base, and can go on from there.
	ada.write("ada", "3")
	ada.scm("commit", "-m", "Ada 3")
	ada.scm("land")
	want := []string{"Ada 3", "Ada 2", "Ada 1", "Bob 1", "Start"}
	if got := server.messages(); !slices.Equal(got, want) {
		t.Errorf("main has %q, want %q", got, want)
	}
	files := map[string]string{"README": "hello\n", "src/a": "1", "ada": "3", "bob": "1"}
	if got := onMain(t, url); !maps.Equal(got, files) {
		t.Errorf("main has the files %q, want %q", got, files)
	}
}

func TestLandConflict(t *testing.T) {
	_, url := startServer(t)
	ada := newProject(t, url)
	bob := newUser(t, url)
	bob.scm("checkout", "project")
	bob = bob.in("project")
	for _, u := range []*user{ada, bob} {
		u.write("README", "changed in "+u.dir)
		u.scm("commit", "-m", "Change README")
	}
	ada.scm("land")
	if got := bob.try("land"); got.code != command.ExitError || !strings.Contains(got.err, "  README\n") {
		t.Errorf("a conflicting land: %+v", got)
	}
}

func TestLandAfterLostReply(t *testing.T) {
	server, url := startServer(t)
	u := newUser(t, url)
	u.scm("checkout", "--create", "project")
	u = u.in("project")
	for _, content := range []string{"1", "2"} { // creates main, then moves it
		u.write("a", content)
		u.scm("commit", "-m", "Write "+content)
		server.loseReply(connect.CodeUnavailable) // which the client tries again
		u.scm("land")
	}
	want := []string{"Write 2", "Write 1"}
	if got := server.messages(); !slices.Equal(got, want) {
		t.Errorf("main has %q, want %q", got, want)
	}
}

// TestLandOnBusyBranch checks that only the server keeps trying when others
// land first.
func TestLandOnBusyBranch(t *testing.T) {
	server, url := startServer(t)
	u := newUser(t, url)
	u.scm("checkout", "--create", "project")
	u = u.in("project")
	u.write("a", "1")
	u.scm("commit", "-m", "A")
	server.loseReply(connect.CodeAborted)
	if got := u.try("land"); got.code != command.ExitError {
		t.Errorf("landing on a busy branch: %+v", got)
	}
	if server.changes != 1 {
		t.Errorf("the client asked %d times, want 1", server.changes)
	}
}

// The server creates main, but the client gives up before it hears of it. The
// next land has more changesets, and must still work.
func TestLandAfterUnknownCreation(t *testing.T) {
	server, url := startServer(t)
	u := newUser(t, url)
	u.scm("checkout", "--create", "project")
	u = u.in("project")
	u.write("a", "1")
	u.scm("commit", "-m", "A")
	server.loseReply(connect.CodeUnknown)
	if got := u.try("land"); got.code != command.ExitError {
		t.Fatalf("land without a reply: %+v", got)
	}
	if got := server.messages(); !slices.Equal(got, []string{"A"}) {
		t.Fatalf("the server has %q, want A", got)
	}

	u.write("b", "1")
	u.scm("commit", "-m", "B")
	u.scm("land")
	if got := server.messages(); !slices.Equal(got, []string{"B", "A"}) {
		t.Errorf("main has %q, want B on top of A", got)
	}
	u.write("c", "1")
	u.scm("commit", "-m", "C")
	u.scm("land")
}

func TestTwoPeopleCreateOneRepository(t *testing.T) {
	server, url := startServer(t)
	ada, bob := newUser(t, url), newUser(t, url)
	for _, u := range []*user{ada, bob} {
		u.scm("checkout", "--create", "project")
		u.in("project").write("a", u.dir)
		u.in("project").scm("commit", "-m", "Start")
	}
	ada.in("project").scm("land")
	if got := bob.in("project").try("land"); got.code != command.ExitError || !strings.Contains(got.err, `"project" exists by now`) {
		t.Errorf("the second one to land: %+v", got)
	}
	if got := server.messages(); len(got) != 1 {
		t.Errorf("main has %q, want one changeset", got)
	}
}

func TestCheckoutRefusals(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	other := newUser(t, url)
	if got := other.try("checkout", "nonsense"); got.code != command.ExitError || !strings.Contains(got.err, "no repository") {
		t.Errorf("a missing repository: %+v", got)
	}
	if got := other.try("checkout", "--create", "project"); got.code != command.ExitError {
		t.Errorf("creating what exists: %+v", got)
	}
	if got := other.try("checkout", "--create", "-b", "dev", "project"); got.code != command.ExitError || !strings.Contains(got.err, "already exists") {
		t.Errorf("creating what exists, with another branch: %+v", got)
	}
	other.write("project/mine", "x")
	if got := other.try("checkout", "project"); got.code != command.ExitError || !strings.Contains(got.err, "not empty") {
		t.Errorf("a folder with files in it: %+v", got)
	}
	if got := u.try("commit"); got.code != command.ExitUsage {
		t.Errorf("a commit without a message: %+v", got)
	}
}
