package cli_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/behinddwalls/scm/cli/command"
	"github.com/behinddwalls/scm/test/testutil/testgit"
)

// git runs git in the user's folder.
func (u *user) git(args ...string) {
	u.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = u.dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com",
		"GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		u.t.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

func (u *user) gitCommit(name, content string) {
	u.t.Helper()
	u.write(name, content)
	u.git("add", "-A")
	u.git("commit", "-q", "-m", "Write "+name)
}

// TestImport follows a git repository through an import, work on the result,
// and an import of what changed in git meanwhile.
func TestImport(t *testing.T) {
	testgit.Use(t)
	server, url := startServer(t)
	u := newUser(t, url)
	repo := u.in("Project")
	repo.write("README", "one\n")
	repo.git("init", "-q", "-b", "trunk")
	repo.gitCommit("src/a", "a\n")

	wantAll(t, u.scm("import", "Project"), "Imported trunk into project", "1 new commits, 0 already there")
	u.scm("checkout", "project", "work")
	work := u.in("work")
	if got := work.read("README") + work.read("src/a"); got != "one\na\n" {
		t.Errorf("the checkout holds %q", got)
	}

	repo.gitCommit("src/b", "b\n")
	wantAll(t, u.scm("import", "file://"+repo.dir), "1 new commits, 1 already there")
	if server.ref("main") != server.ref("git/trunk") {
		t.Error("the second import did not move main")
	}

	u.scm("checkout", "project", "newer")
	newer := u.in("newer")
	newer.write("README", "two\n")
	newer.scm("commit", "-m", "Edit here")
	newer.scm("land")
	landed := server.ref("main")
	repo.gitCommit("src/c", "c\n")
	got := u.try("import", "Project")
	wantAll(t, got.err, "main has changes that were landed here", "git/trunk")
	if got.code != command.ExitOK || server.ref("main") != landed {
		t.Errorf("importing over a landed change exited with %d and moved main to %s", got.code, server.ref("main"))
	}
}

func TestImportFailures(t *testing.T) {
	testgit.Use(t)
	server, url := startServer(t)
	u := newUser(t, url)
	repo := u.in("project")
	repo.write("a", "a\n")
	repo.git("init", "-q", "-b", "main")
	repo.gitCommit("b", "b\n")

	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"import"}, command.ExitUsage, "Usage"},
		{[]string{"import", "project", "Not A Name"}, command.ExitUsage, `"Not A Name"`},
		{[]string{"import", "nothing-here"}, command.ExitError, "neither a folder nor a git URL"},
		{[]string{"import", "project", "--branch", "gone"}, command.ExitError, `no branch "gone"`},
	} {
		got := u.try(tt.args...)
		if got.code != tt.code || !strings.Contains(got.err, tt.want) {
			t.Errorf("scm %q exited with %d and printed\n%s", tt.args, got.code, got.err)
		}
	}

	const advice = "Run the same command again"
	writer := &user{t: t, app: newTestApp(t), dir: u.dir}
	writer.app.runIn(t, u.dir, "writer", "login", url)
	got := writer.try("import", "project")
	wantAll(t, got.err, "Will may not do this in repository project")
	if got.code != command.ExitError || strings.Contains(got.err, advice) {
		t.Errorf("an import that is not allowed exited with %d and printed\n%s", got.code, got.err)
	}
	server.loseReply(connect.CodeUnavailable)
	got = u.try("import", "project")
	wantAll(t, got.err, advice)
	if got.code != command.ExitError {
		t.Errorf("an import that lost its server exited with %d", got.code)
	}
	wantAll(t, u.scm("import", "project"), "0 new commits, 1 already there")

	another := u.in("another")
	another.write("c", "c\n")
	another.git("init", "-q", "-b", "main")
	another.gitCommit("d", "d\n")
	got = u.try("import", "another", "project")
	wantAll(t, got.err, "project already holds another history", "add it to the end")
	if got.code != command.ExitError || strings.Contains(got.err, advice) {
		t.Errorf("importing over another repository exited with %d and printed\n%s", got.code, got.err)
	}
}
