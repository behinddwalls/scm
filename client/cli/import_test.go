package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/client/gitimport"
)

func (f *fakeServer) FindImportedCommits(_ context.Context, r *connect.Request[scmv1.FindImportedCommitsRequest]) (*connect.Response[scmv1.FindImportedCommitsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &scmv1.FindImportedCommitsResponse{}
	for _, c := range r.Msg.GitCommits {
		if id, ok := f.imported[c]; ok {
			resp.Commits = append(resp.Commits, &scmv1.ImportedCommit{GitCommit: c, ChangesetId: id})
		}
	}
	return connect.NewResponse(resp), nil
}

func (f *fakeServer) ImportCommits(_ context.Context, r *connect.Request[scmv1.ImportCommitsRequest]) (*connect.Response[scmv1.ImportCommitsResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Msg.Repo != "project" {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("you may not import into "+r.Msg.Repo))
	}
	for _, c := range r.Msg.Commits {
		parent := ""
		if len(c.ParentGitCommits) > 0 {
			parent = f.imported[c.ParentGitCommits[0]]
		}
		f.imported[c.GitCommit] = f.addChangeset(parent, c.Changes, c.Message)
	}
	return reply(f, &scmv1.ImportCommitsResponse{})
}

func (f *fakeServer) FinishImport(_ context.Context, r *connect.Request[scmv1.FinishImportRequest]) (*connect.Response[scmv1.FinishImportResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	head := f.imported[r.Msg.HeadGitCommit]
	clean := f.refs["main"] == ""
	for _, id := range f.imported {
		clean = clean || id == f.refs["main"]
	}
	if r.Msg.UpdateMain && clean {
		f.refs["main"] = head
	}
	f.refs["git/"+r.Msg.Branch] = head
	return connect.NewResponse(&scmv1.FinishImportResponse{
		GitRef: &scmv1.Ref{ChangesetId: head}, MainUpdated: f.refs["main"] == head,
	}), nil
}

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
	f, url := startServer(t)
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
	if f.refs["main"] != f.refs["git/trunk"] {
		t.Error("the second import did not move main")
	}

	u.scm("checkout", "project", "newer")
	newer := u.in("newer")
	newer.write("README", "two\n")
	newer.scm("commit", "-m", "Edit here")
	newer.scm("land")
	landed := f.refs["main"]
	repo.gitCommit("src/c", "c\n")
	got := u.try("import", "Project")
	wantAll(t, got.err, "main has changes that were landed here", "git/trunk")
	if got.code != ExitOK || f.refs["main"] != landed {
		t.Errorf("importing over a landed change exited with %d and moved main to %s", got.code, f.refs["main"])
	}
}

func TestImportFailures(t *testing.T) {
	f, url := startServer(t)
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
		{[]string{"import"}, ExitUsage, "Usage"},
		{[]string{"import", "project", "Not A Name"}, ExitUsage, `"Not A Name"`},
		{[]string{"import", "nothing-here"}, ExitError, "neither a folder nor a git URL"},
		{[]string{"import", "project", "--branch", "gone"}, ExitError, `no branch "gone"`},
		{[]string{"import", "project", "other"}, ExitError, "you may not import into other"},
	} {
		got := u.try(tt.args...)
		if got.code != tt.code || !strings.Contains(got.err, tt.want) {
			t.Errorf("scm %q exited with %d and printed\n%s", tt.args, got.code, got.err)
		}
	}

	const advice = "Run the same command again"
	if got := u.try("import", "project", "other"); strings.Contains(got.err, advice) {
		t.Errorf("an import that is not allowed says to try again:\n%s", got.err)
	}
	f.loseReply(connect.CodeUnavailable)
	got := u.try("import", "project")
	wantAll(t, got.err, advice)
	if got.code != ExitError {
		t.Errorf("an import that lost its server exited with %d", got.code)
	}
	wantAll(t, u.scm("import", "project"), "0 new commits, 1 already there")

	another := u.in("another")
	another.write("c", "c\n")
	another.git("init", "-q", "-b", "main")
	another.gitCommit("d", "d\n")
	got = u.try("import", "another", "project")
	wantAll(t, got.err, "project already holds another history", "add it to the end")
	if got.code != ExitError || strings.Contains(got.err, advice) {
		t.Errorf("importing over another repository exited with %d and printed\n%s", got.code, got.err)
	}
}

func TestRepoName(t *testing.T) {
	for source, want := range map[string]string{
		"https://github.com/you/Project.git": "project",
		"https://github.com/you/project/":    "project",
		"git@github.com:project.git":         "project",
		"/home/you/project/.git":             "project",
		"/home/you/project":                  "project",
	} {
		if got := repoName(source); got != want {
			t.Errorf("repoName(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestPrintNotices(t *testing.T) {
	var out strings.Builder
	notices := []gitimport.Notice{{Reason: gitimport.AlteredText, GitCommit: "0123456789abcdef"}}
	for i := range maxNotices + 2 {
		notices = append(notices, gitimport.Notice{Reason: gitimport.SkippedPath, Path: fmt.Sprintf("p%d\x1b", i), GitCommit: "fedcba9876543210"})
	}
	printNotices(&out, notices)
	wantAll(t, out.String(), "  0123456789ab\n", "  p0\uFFFD (since fedcba987654)\n", "  and 2 more\n")
	if strings.Contains(out.String(), "p10") {
		t.Errorf("too many paths are listed:\n%s", &out)
	}
}
