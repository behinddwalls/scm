package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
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

// listed returns the first lines of the messages that log printed.
func listed(log string) (messages []string) {
	for entry := range strings.SplitSeq(log, "changeset ") {
		if _, message, ok := strings.Cut(entry, "\n\n    "); ok {
			first, _, _ := strings.Cut(message, "\n")
			messages = append(messages, first)
		}
	}
	return messages
}

func TestLogOfFile(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url) // README and src/a
	u.write("src/a", "2")
	u.land("Change a")
	u.write("README", "more\n")
	u.land("Change README")
	must(t, os.Remove(u.path("src/a")))
	u.land("Delete a")
	u.write("src/a", "3")
	u.land("Add a again")
	u.write("README", "even more\n")
	u.land("Change README again")

	outside := u.in("..")
	for _, tc := range []struct {
		in   *user
		args []string
		want []string
	}{
		{u, []string{"--file", "src/a"}, []string{"Add a again", "Delete a", "Change a", "Start"}},
		{u.in("src"), []string{"--file", "a"}, []string{"Add a again", "Delete a", "Change a", "Start"}},
		{u.in("src"), []string{"--file", "../README", "main"}, []string{"Change README again", "Change README", "Start"}},
		{u, []string{"--file", "src/a", "-n", "2"}, []string{"Add a again", "Delete a"}},
		{outside, []string{"--repo", "project", "--file", "src/a", "-n", "1"}, []string{"Add a again"}},
	} {
		if got := listed(tc.in.scm(append([]string{"log"}, tc.args...)...)); !slices.Equal(got, tc.want) {
			t.Errorf("log %q lists %q, want %q", tc.args, got, tc.want)
		}
	}
	if whole, one := u.scm("log", "-n", "1"), u.scm("log", "-n", "1", "--file", "README"); one != whole {
		t.Errorf("log --file printed\n%s\nand log\n%s", one, whole)
	}

	for _, tc := range []struct {
		in   *user
		file string
		code int
		says string
	}{
		{u, "src/missing", ExitError, "src/missing"},
		{u.in("src"), "missing", ExitError, "src/missing"},
		{u, "src", ExitError, "src"},
		{u, "../x", ExitUsage, "outside the checkout"},
	} {
		if got := tc.in.try("log", "--file", tc.file); got.code != tc.code || got.out != "" || !strings.Contains(got.err, tc.says) {
			t.Errorf("log --file %s: %+v, want exit %d and %q", tc.file, got, tc.code, tc.says)
		}
	}
	if got := outside.try("log", "--repo", "project", "--file", ""); got.code != ExitError || got.out != "" {
		t.Errorf("log of a file without a name: %+v", got)
	}
}

// The server searches a long history in several calls, some of which find
// nothing.
func TestLogOfFileInLongHistory(t *testing.T) {
	s, url := startServer(t)
	u := newProject(t, url)
	ctx := t.Context()
	ids, err := s.client().Blobs.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "long", Contents: [][]byte{[]byte("0"), []byte("1")}}))
	if err != nil {
		t.Fatal(err)
	}
	var commits []*scmv1.GitCommit
	for i := range 1000 {
		busy := &scmv1.Change{Path: "busy", Mode: scmv1.Mode_MODE_FILE, BlobId: ids.Msg.Ids[i%2]}
		c := &scmv1.GitCommit{GitCommit: fmt.Sprintf("%040x", i), Message: fmt.Sprint("Commit ", i), Changes: []*scmv1.Change{busy}}
		if i > 0 {
			c.ParentGitCommits = []string{commits[i-1].GitCommit}
		}
		if i < 2 {
			c.Changes = append(c.Changes, &scmv1.Change{Path: "old", Mode: scmv1.Mode_MODE_FILE, BlobId: ids.Msg.Ids[i]})
		}
		commits = append(commits, c)
	}
	if _, err := s.client().Import.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{Repo: "long", Commits: commits})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.client().Import.FinishImport(ctx, connect.NewRequest(&scmv1.FinishImportRequest{
		Repo: "long", Branch: "trunk", HeadGitCommit: commits[999].GitCommit, UpdateMain: true,
	})); err != nil {
		t.Fatal(err)
	}

	if got, want := listed(u.scm("log", "--repo", "long", "--file", "old")), []string{"Commit 1", "Commit 0"}; !slices.Equal(got, want) {
		t.Errorf("log lists %q, want %q", got, want)
	}
	var want []string
	for i := 999; i >= 10; i-- {
		want = append(want, fmt.Sprint("Commit ", i))
	}
	if got := listed(u.scm("log", "--repo", "long", "--file", "busy", "-n", "990")); !slices.Equal(got, want) {
		t.Errorf("log -n 990 lists %d changesets, or not the newest ones in order", len(got))
	}
	if got := u.try("log", "--repo", "long", "--file", "never"); got.code != ExitError || !strings.Contains(got.err, "never") {
		t.Errorf("log of a file that never was: %+v", got)
	}
}

// A server from before ListFileHistory must not seem to list a file's history.
func TestLogOfFileOnOldServer(t *testing.T) {
	_, address := startServer(t)
	newProject(t, address)
	target, err := url.Parse(address)
	must(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == scmv1connect.ChangesetServiceListFileHistoryProcedure {
			http.NotFound(w, r) // as for any call that a server doesn't have
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(old.Close)
	u := newUser(t, old.URL)
	wantAll(t, u.scm("log", "--repo", "project"), "Start")
	if got := u.try("log", "--repo", "project", "--file", "README"); got.code != ExitError || got.out != "" || !strings.Contains(got.err, "too old") {
		t.Errorf("log --file on an old server: %+v", got)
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
