// Package gitimport_test imports git repositories into a server.
package gitimport_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/gitimport"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/test/testutil/testgit"
)

// repo is a git repository to import.
type repo struct {
	*testgit.Repo
	t *testing.T
}

func newRepo(t *testing.T) *repo { return &repo{testgit.NewRepo(t), t} }

// These match the constants of the same names in package gitimport.
const (
	maxItems   = 1000
	maxCommits = 200
)

func (r *repo) importTo(s *server, branch string) (gitimport.Report, error) {
	r.t.Helper()
	src, err := gitimport.Open(r.t.Context(), r.Dir, gitimport.SourceOptions{Branch: branch})
	if err != nil {
		r.t.Fatal(err)
	}
	defer src.Close()
	return gitimport.Import(r.t.Context(), src, s.client, testRepo, nil)
}

func (r *repo) mustImport(s *server, branch string) gitimport.Report {
	r.t.Helper()
	report, err := r.importTo(s, branch)
	if err != nil {
		r.t.Fatal(err)
	}
	return report
}

// fill adds commits to trunk that each write one file, except that the first
// writes firstFiles of them.
func (r *repo) fill(commits, firstFiles int) {
	r.t.Helper()
	var stream strings.Builder
	for i := range commits {
		fmt.Fprintf(&stream, "commit refs/heads/trunk\ncommitter A <a@example.com> %d +0000\ndata 1\nx", i)
		files := 1
		if i == 0 {
			files = firstFiles
		}
		for f := range files {
			content := fmt.Sprint(i, " ", f)
			fmt.Fprintf(&stream, "\nM 100644 inline f%d\ndata %d\n%s", f, len(content), content)
		}
		stream.WriteString("\n")
	}
	r.GitInput(stream.String(), "fast-import", "--quiet")
}

// check compares commits, given as git rev-list takes them, with the changesets
// that the server has for them. It asks git in other ways than the import does.
func (r *repo) check(s *server, revisions string) {
	r.t.Helper()
	modes := map[string]object.Mode{"100644": object.ModeFile, "100755": object.ModeExecutable, "120000": object.ModeSymlink}
	for _, commit := range strings.Fields(r.Git("rev-list", revisions)) {
		parents := strings.Fields(r.Git("log", "-1", "--format=%P", commit))
		ids := s.imported(append(parents, commit)...)
		if ids[commit] == "" {
			r.t.Errorf("commit %s was not imported", commit)
			continue
		}
		got := s.changeset(ids[commit])
		var wantParents []string
		for _, p := range parents {
			wantParents = append(wantParents, ids[p])
		}
		if !slices.Equal(got.ParentIds, wantParents) {
			r.t.Errorf("commit %s has parents %v, want %v", commit, got.ParentIds, wantParents)
		}
		want := make(map[string]remote.File)
		for entry := range strings.SplitSeq(r.Git("ls-tree", "-r", "-z", commit), "\x00") {
			if entry == "" {
				continue
			}
			meta, path, _ := strings.Cut(entry, "\t")
			fields := strings.Fields(meta)
			mode, ok := modes[fields[0]]
			if !ok || object.ValidatePath(path) != nil {
				continue
			}
			content, err := exec.Command("git", "-C", r.Dir, "cat-file", "blob", fields[2]).Output()
			if err != nil {
				r.t.Fatal(err)
			}
			if len(content) <= testMaxBlobSize {
				want[path] = remote.File{Mode: mode, ID: object.Sum(object.KindBlob, content)}
			}
		}
		if files := s.files(got); !maps.Equal(files, want) {
			r.t.Errorf("commit %s has files\n%v\nwant\n%v", commit, files, want)
		}
	}
}

func TestImportEveryKindOfChange(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)

	r.Write("a", "one\n")
	r.Write("a.b", "sorts between a and a/ in git\n")
	r.Write("dir/x", "x\n")
	r.Write("dir/y", "y\n")
	r.Write("empty", "")
	r.Write("line\nbreak é", "odd name\n")
	r.Write("large", strings.Repeat("0123456789abcdef", 100<<10)) // over maxBuffered
	first := r.Commit("First\n\nWith a body.\n")

	r.Write("a", "two\n")
	os.Chmod(filepath.Join(r.Dir, "dir/x"), 0o755)
	os.Symlink("dir/y", filepath.Join(r.Dir, "link"))
	os.Remove(filepath.Join(r.Dir, "empty"))
	r.Commit("Edit, chmod, link and delete")

	// A file becomes a directory, and a directory a file.
	os.Remove(filepath.Join(r.Dir, "a"))
	r.Write("a/inner", "one\n")
	os.RemoveAll(filepath.Join(r.Dir, "dir"))
	r.Write("dir", "now a file\n")
	r.Commit("Swap files and directories")
	r.Commit("Nothing changed")

	r.Git("checkout", "-q", "-b", "side", first)
	r.Write("side", "side\n")
	r.Commit("On a side branch")
	r.Git("checkout", "-q", "trunk")
	r.Git("merge", "-q", "--no-commit", "side")
	r.Write("merged", "only in the merge\n")
	r.Commit("Merge")
	r.Git("checkout", "-q", "--orphan", "other")
	r.Git("rm", "-rfq", ".")
	r.Write("unrelated", "root\n")
	r.Commit("A second root")
	r.Git("checkout", "-q", "trunk")
	r.Git("merge", "-q", "--allow-unrelated-histories", "-m", "Join", "other")

	report := r.mustImport(s, "")
	r.check(s, "trunk")
	head := r.Git("rev-parse", "trunk")
	ids := s.imported(head, first)
	if want := (gitimport.Report{Imported: 8, Head: ids[head], MainUpdated: true}); !reflect.DeepEqual(report, want) {
		t.Errorf("got report %+v\nwant %+v", report, want)
	}
	if want := map[string]string{"main": ids[head], "git/trunk": ids[head]}; !maps.Equal(s.refs(), want) {
		t.Errorf("got refs %v, want %v", s.refs(), want)
	}
	got := s.changeset(ids[first])
	who := &scmv1.Signature{Name: "Ada AUTHOR", Email: "ada@example.com", UnixSeconds: 1700000000, OffsetMinutes: -210}
	if !proto.Equal(got.Author, who) {
		t.Errorf("author is %+v, want %+v", got.Author, who)
	}
	if who.Name = "Ada COMMITTER"; !proto.Equal(got.Committer, who) {
		t.Errorf("committer is %+v, want %+v", got.Committer, who)
	}
	if want := "First\n\nWith a body.\n"; got.Message != want {
		t.Errorf("message is %q, want %q", got.Message, want)
	}
}

func TestImportLeavesOut(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)
	// blob and tree build what git add refuses or a file system can't hold.
	blob := func(content string) string { return r.GitInput(content, "hash-object", "-w", "--stdin") }
	index := func(entries ...string) {
		r.Git("read-tree", "--empty")
		for _, e := range entries {
			mode, rest, _ := strings.Cut(e, " ")
			id, path, _ := strings.Cut(rest, " ")
			r.Git("update-index", "--add", "--cacheinfo", mode+","+id+","+path)
		}
	}
	var commits []string
	commit := func() {
		r.Git("commit", "-q", "--allow-empty", "-m", "x")
		commits = append(commits, r.Git("rev-parse", "HEAD"))
	}
	small := blob("small\n")
	large := blob(strings.Repeat("x", testMaxBlobSize+1))
	lfs := blob("version https://git-lfs.github.com/spec/v1\noid sha256:00\nsize 1\n")
	module, module2 := strings.Repeat("1", 40), strings.Repeat("2", 40)

	index("100644 "+small+" file", "160000 "+module+" sub", "100644 "+small+" x/.scm/y", "100644 "+small+" bad\xff", "100644 "+large+" big", "100644 "+lfs+" asset")
	commit()
	index("100644 "+small+" file", "160000 "+module2+" sub", "100644 "+lfs+" x/.scm/y", "100644 "+small+" big", "100755 "+lfs+" asset")
	commit()
	index("160000 "+module+" file", "100644 "+small+" sub", "100644 "+large+" big")
	commit()
	index("100644 "+small+" file", "100644 "+lfs+" sub")
	commit()

	report := r.mustImport(s, "")
	r.check(s, "trunk")
	slices.SortFunc(report.Notices, func(a, b gitimport.Notice) int { return strings.Compare(a.Path, b.Path) })
	want := []gitimport.Notice{
		{Reason: gitimport.LFSPointer, Path: "asset", GitCommit: commits[0]},
		{Reason: gitimport.SkippedPath, Path: "bad\xff", GitCommit: commits[0]},
		{Reason: gitimport.SkippedSize, Path: "big", GitCommit: commits[0]},
		{Reason: gitimport.SkippedSubmodule, Path: "file", GitCommit: commits[2]},
		{Reason: gitimport.SkippedSubmodule, Path: "sub", GitCommit: commits[0]},
		{Reason: gitimport.LFSPointer, Path: "sub", GitCommit: commits[3]},
		{Reason: gitimport.SkippedPath, Path: "x/.scm/y", GitCommit: commits[0]},
	}
	if !slices.Equal(report.Notices, want) {
		t.Errorf("got notices\n%v\nwant\n%v", report.Notices, want)
	}
}

func TestImportOddCommits(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)
	tree := r.GitInput("", "mktree")
	raw := func(content string) string {
		return r.GitInput(content, "hash-object", "-t", "commit", "-w", "--stdin", "--literally")
	}
	latin1 := raw("tree " + tree + "\nauthor Jos\xe9 <j@example.com> 5 +0530\ncommitter J <j@example.com> 6 +0000\nencoding ISO-8859-1\ngpgsig -----BEGIN\n more\n\n\n\nCaf\xe9")
	invalid := raw("tree " + tree + "\nparent " + latin1 + "\nauthor A <> 5 +051800\ncommitter  <a@example.com> 6 +0000\n\n\xff\n")
	r.Git("update-ref", "refs/heads/trunk", invalid)

	report := r.mustImport(s, "")
	ids := s.imported(latin1, invalid)
	c := s.changeset(ids[latin1])
	want := &scmv1.Signature{Name: "José", Email: "j@example.com", UnixSeconds: 5, OffsetMinutes: 330}
	if !proto.Equal(c.Author, want) || strings.TrimSpace(c.Message) != "Café" {
		t.Errorf("got author %v and message %q", c.Author, c.Message)
	}
	c = s.changeset(ids[invalid])
	want = &scmv1.Signature{Name: "A", UnixSeconds: 5}
	if !proto.Equal(c.Author, want) || c.Message != "\uFFFD\n" {
		t.Errorf("got author %v and message %q", c.Author, c.Message)
	}
	if want := []gitimport.Notice{{Reason: gitimport.AlteredText, Path: "", GitCommit: invalid}}; !slices.Equal(report.Notices, want) {
		t.Errorf("got notices %v, want %v", report.Notices, want)
	}
}

func TestImportAgain(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)
	r.fill(maxCommits+5, 1)

	s.limit(map[string]int{"ImportCommits": 1})
	if _, err := r.importTo(s, ""); connect.CodeOf(err) != connect.CodeUnavailable || len(s.refs()) != 0 {
		t.Fatalf("got error %v and refs %v from an interrupted import", err, s.refs())
	}
	s.limit(nil)
	if report := r.mustImport(s, ""); report.Existing != maxCommits || report.Imported != 5 {
		t.Errorf("resuming gave %+v", report)
	}
	s.limit(map[string]int{"ImportCommits": 0, "UploadBlobs": 0})
	if report := r.mustImport(s, ""); report.Existing != maxCommits+5 || report.Imported != 0 || !report.MainUpdated {
		t.Errorf("importing with nothing new gave %+v", report)
	}
	s.limit(nil)

	// Rewritten history replaces what the branch pointed to.
	r.Git("reset", "-q", "--hard", "HEAD~2")
	r.Write("file", "rewritten")
	head := r.Commit("y")
	report := r.mustImport(s, "")
	if report.Existing != maxCommits+3 || report.Imported != 1 || s.refs()["git/trunk"] != s.imported(head)[head] {
		t.Errorf("importing rewritten history gave %+v", report)
	}
	r.check(s, "trunk~3..trunk")

	// A named branch leaves main alone, and so does a landed change.
	r.Git("checkout", "-q", "-b", "release")
	r.Commit("release")
	r.Git("checkout", "-q", "trunk")
	if report := r.mustImport(s, "release"); report.MainUpdated {
		t.Error("importing another branch moved main")
	}
	if fresh := newServer(t); !r.mustImport(fresh, "release").MainUpdated {
		t.Error("importing a named branch into a new repository left it without main")
	}
	s.land("file", "landed")
	landed := s.refs()["main"]
	head = r.Commit("z")
	report = r.mustImport(s, "")
	if refs := s.refs(); report.MainUpdated || refs["main"] != landed || refs["git/trunk"] != s.imported(head)[head] {
		t.Errorf("importing over a landed change gave %+v and refs %v", report, refs)
	}
}

func TestImportUnrelatedHistory(t *testing.T) {
	s := newServer(t)
	first := newRepo(t)
	first.Write("a", "a")
	first.Commit("x")
	first.mustImport(s, "")

	second := newRepo(t)
	second.Write("b", "b")
	head := second.Commit("y")
	before := s.refs()
	s.limit(map[string]int{"ImportCommits": 0, "UploadBlobs": 0, "FinishImport": 0})
	if _, err := second.importTo(s, ""); !errors.Is(err, gitimport.ErrNameTaken) {
		t.Errorf("importing another repository returned %v, want gitimport.ErrNameTaken", err)
	}
	s.limit(nil)

	// A branch without shared history is fine as long as it replaces nothing.
	second.Git("branch", "pages")
	report := second.mustImport(s, "pages")
	want := map[string]string{"main": before["main"], "git/trunk": before["git/trunk"], "git/pages": s.imported(head)[head]}
	if report.MainUpdated || !maps.Equal(s.refs(), want) {
		t.Errorf("importing a new branch gave %+v and refs\n%v\nwant\n%v", report, s.refs(), want)
	}
}

func TestImportManyCommitsAndFiles(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)
	r.fill(2*maxItems+5, maxItems+5) // more than one batch of each

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var last [2]int
	src, err := gitimport.Open(t.Context(), "file://"+r.Dir, gitimport.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = gitimport.Import(t.Context(), src, s.client, testRepo, func(done, total int) { last = [2]int{done, total} })
	if err != nil {
		t.Fatal(err)
	}
	if want := [2]int{2*maxItems + 5, 2*maxItems + 5}; last != want {
		t.Errorf("progress ended at %v, want %v", last, want)
	}
	if got := len(s.files(s.changeset("git/trunk"))); got != maxItems+5 {
		t.Errorf("head has %d files", got)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("the temporary clone is still there: %v, %v", left, err)
	}
}

func TestImportFailures(t *testing.T) {
	r := newRepo(t)
	r.Write("file", "x")
	head := r.Commit("x")

	s := newServer(t)
	s.limit(map[string]int{"UploadBlobs": 0})
	_, err := r.importTo(s, "")
	if imported := s.imported(head); err == nil || !strings.Contains(err.Error(), "connection lost") || len(imported) != 0 {
		t.Errorf("got %v after a failed upload, with changesets %v", err, imported)
	}

	src, err := gitimport.Open(t.Context(), r.Dir, gitimport.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := gitimport.Import(ctx, src, newServer(t).client, testRepo, nil); connect.CodeOf(err) != connect.CodeCanceled {
		t.Errorf("got %v after cancelling", err)
	}

	blob := r.Git("rev-parse", "HEAD:file")
	if err := os.Remove(filepath.Join(r.Dir, ".git/objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := r.importTo(newServer(t), ""); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("got %v from a damaged repository", err)
	}
}
