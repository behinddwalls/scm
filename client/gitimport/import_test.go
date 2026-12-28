package gitimport

import (
	"bytes"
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
	"github.com/behinddwalls/scm/client/remote"
	"github.com/behinddwalls/scm/internal/testtools/testgit"
	"github.com/behinddwalls/scm/object"
)

// repo is a git repository made for a test.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	testgit.Use(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "Ada "+who)
		t.Setenv("GIT_"+who+"_EMAIL", "ada@example.com")
		t.Setenv("GIT_"+who+"_DATE", "1700000000 -0330")
	}
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "trunk")
	return r
}

func (r *repo) gitInput(input string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	return r.gitInput("", args...)
}

func (r *repo) write(path, content string) {
	r.t.Helper()
	full := filepath.Join(r.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commit(message string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func (r *repo) importTo(s *server, branch string) (Report, error) {
	r.t.Helper()
	src, err := Open(r.t.Context(), r.dir, SourceOptions{Branch: branch})
	if err != nil {
		r.t.Fatal(err)
	}
	defer src.Close()
	return Import(r.t.Context(), src, s.client, testRepo, nil)
}

func (r *repo) mustImport(s *server, branch string) Report {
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
	r.gitInput(stream.String(), "fast-import", "--quiet")
}

// check compares commits, given as git rev-list takes them, with the changesets
// that the server has for them. It asks git in other ways than the import does.
func (r *repo) check(s *server, revisions string) {
	r.t.Helper()
	modes := map[string]object.Mode{"100644": object.ModeFile, "100755": object.ModeExecutable, "120000": object.ModeSymlink}
	for _, commit := range strings.Fields(r.git("rev-list", revisions)) {
		parents := strings.Fields(r.git("log", "-1", "--format=%P", commit))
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
		for entry := range strings.SplitSeq(r.git("ls-tree", "-r", "-z", commit), "\x00") {
			if entry == "" {
				continue
			}
			meta, path, _ := strings.Cut(entry, "\t")
			fields := strings.Fields(meta)
			mode, ok := modes[fields[0]]
			if !ok || object.ValidatePath(path) != nil {
				continue
			}
			content, err := exec.Command("git", "-C", r.dir, "cat-file", "blob", fields[2]).Output()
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

	r.write("a", "one\n")
	r.write("a.b", "sorts between a and a/ in git\n")
	r.write("dir/x", "x\n")
	r.write("dir/y", "y\n")
	r.write("empty", "")
	r.write("line\nbreak é", "odd name\n")
	r.write("large", strings.Repeat("0123456789abcdef", 100<<10)) // over maxBuffered
	first := r.commit("First\n\nWith a body.\n")

	r.write("a", "two\n")
	os.Chmod(filepath.Join(r.dir, "dir/x"), 0o755)
	os.Symlink("dir/y", filepath.Join(r.dir, "link"))
	os.Remove(filepath.Join(r.dir, "empty"))
	r.commit("Edit, chmod, link and delete")

	// A file becomes a directory, and a directory a file.
	os.Remove(filepath.Join(r.dir, "a"))
	r.write("a/inner", "one\n")
	os.RemoveAll(filepath.Join(r.dir, "dir"))
	r.write("dir", "now a file\n")
	r.commit("Swap files and directories")
	r.commit("Nothing changed")

	r.git("checkout", "-q", "-b", "side", first)
	r.write("side", "side\n")
	r.commit("On a side branch")
	r.git("checkout", "-q", "trunk")
	r.git("merge", "-q", "--no-commit", "side")
	r.write("merged", "only in the merge\n")
	r.commit("Merge")
	r.git("checkout", "-q", "--orphan", "other")
	r.git("rm", "-rfq", ".")
	r.write("unrelated", "root\n")
	r.commit("A second root")
	r.git("checkout", "-q", "trunk")
	r.git("merge", "-q", "--allow-unrelated-histories", "-m", "Join", "other")

	report := r.mustImport(s, "")
	r.check(s, "trunk")
	head := r.git("rev-parse", "trunk")
	ids := s.imported(head, first)
	if want := (Report{Imported: 8, Head: ids[head], MainUpdated: true}); !reflect.DeepEqual(report, want) {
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
	blob := func(content string) string { return r.gitInput(content, "hash-object", "-w", "--stdin") }
	index := func(entries ...string) {
		r.git("read-tree", "--empty")
		for _, e := range entries {
			mode, rest, _ := strings.Cut(e, " ")
			id, path, _ := strings.Cut(rest, " ")
			r.git("update-index", "--add", "--cacheinfo", mode+","+id+","+path)
		}
	}
	var commits []string
	commit := func() {
		r.git("commit", "-q", "--allow-empty", "-m", "x")
		commits = append(commits, r.git("rev-parse", "HEAD"))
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
	slices.SortFunc(report.Notices, func(a, b Notice) int { return strings.Compare(a.Path, b.Path) })
	want := []Notice{
		{LFSPointer, "asset", commits[0]},
		{SkippedPath, "bad\xff", commits[0]},
		{SkippedSize, "big", commits[0]},
		{SkippedSubmodule, "file", commits[2]},
		{SkippedSubmodule, "sub", commits[0]},
		{LFSPointer, "sub", commits[3]},
		{SkippedPath, "x/.scm/y", commits[0]},
	}
	if !slices.Equal(report.Notices, want) {
		t.Errorf("got notices\n%v\nwant\n%v", report.Notices, want)
	}
}

func TestImportOddCommits(t *testing.T) {
	r := newRepo(t)
	s := newServer(t)
	tree := r.gitInput("", "mktree")
	raw := func(content string) string {
		return r.gitInput(content, "hash-object", "-t", "commit", "-w", "--stdin", "--literally")
	}
	latin1 := raw("tree " + tree + "\nauthor Jos\xe9 <j@example.com> 5 +0530\ncommitter J <j@example.com> 6 +0000\nencoding ISO-8859-1\ngpgsig -----BEGIN\n more\n\n\n\nCaf\xe9")
	invalid := raw("tree " + tree + "\nparent " + latin1 + "\nauthor A <> 5 +051800\ncommitter  <a@example.com> 6 +0000\n\n\xff\n")
	r.git("update-ref", "refs/heads/trunk", invalid)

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
	if want := []Notice{{AlteredText, "", invalid}}; !slices.Equal(report.Notices, want) {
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
	r.git("reset", "-q", "--hard", "HEAD~2")
	r.write("file", "rewritten")
	head := r.commit("y")
	report := r.mustImport(s, "")
	if report.Existing != maxCommits+3 || report.Imported != 1 || s.refs()["git/trunk"] != s.imported(head)[head] {
		t.Errorf("importing rewritten history gave %+v", report)
	}
	r.check(s, "trunk~3..trunk")

	// A named branch leaves main alone, and so does a landed change.
	r.git("checkout", "-q", "-b", "release")
	r.commit("release")
	r.git("checkout", "-q", "trunk")
	if report := r.mustImport(s, "release"); report.MainUpdated {
		t.Error("importing another branch moved main")
	}
	if fresh := newServer(t); !r.mustImport(fresh, "release").MainUpdated {
		t.Error("importing a named branch into a new repository left it without main")
	}
	s.land("file", "landed")
	landed := s.refs()["main"]
	head = r.commit("z")
	report = r.mustImport(s, "")
	if refs := s.refs(); report.MainUpdated || refs["main"] != landed || refs["git/trunk"] != s.imported(head)[head] {
		t.Errorf("importing over a landed change gave %+v and refs %v", report, refs)
	}
}

func TestImportUnrelatedHistory(t *testing.T) {
	s := newServer(t)
	first := newRepo(t)
	first.write("a", "a")
	first.commit("x")
	first.mustImport(s, "")

	second := newRepo(t)
	second.write("b", "b")
	head := second.commit("y")
	before := s.refs()
	s.limit(map[string]int{"ImportCommits": 0, "UploadBlobs": 0, "FinishImport": 0})
	if _, err := second.importTo(s, ""); !errors.Is(err, ErrNameTaken) {
		t.Errorf("importing another repository returned %v, want ErrNameTaken", err)
	}
	s.limit(nil)

	// A branch without shared history is fine as long as it replaces nothing.
	second.git("branch", "pages")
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

	var last [2]int
	src, err := Open(t.Context(), "file://"+r.dir, SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tmp := src.tmp
	_, err = Import(t.Context(), src, s.client, testRepo, func(done, total int) { last = [2]int{done, total} })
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
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary clone is still there: %v", err)
	}
}

func TestImportFailures(t *testing.T) {
	r := newRepo(t)
	r.write("file", "x")
	head := r.commit("x")

	s := newServer(t)
	s.limit(map[string]int{"UploadBlobs": 0})
	_, err := r.importTo(s, "")
	if imported := s.imported(head); err == nil || !strings.Contains(err.Error(), "connection lost") || len(imported) != 0 {
		t.Errorf("got %v after a failed upload, with changesets %v", err, imported)
	}

	src, err := Open(t.Context(), r.dir, SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Import(ctx, src, newServer(t).client, testRepo, nil); connect.CodeOf(err) != connect.CodeCanceled {
		t.Errorf("got %v after cancelling", err)
	}

	blob := r.git("rev-parse", "HEAD:file")
	if err := os.Remove(filepath.Join(r.dir, ".git/objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := r.importTo(newServer(t), ""); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("got %v from a damaged repository", err)
	}
}

func TestOpen(t *testing.T) {
	r := newRepo(t)
	open := func(source, branch string) (*Source, error) {
		var stderr bytes.Buffer
		src, err := Open(t.Context(), source, SourceOptions{Branch: branch, Stderr: &stderr})
		if err == nil {
			t.Cleanup(func() { src.Close() })
		}
		return src, err
	}
	if _, err := open(r.dir, ""); err == nil || !strings.Contains(err.Error(), "no branch") {
		t.Errorf("got %v from a repository without commits", err)
	}
	r.write("sub/file", "x")
	r.commit("x")
	r.commit("y")
	r.git("branch", "other")
	r.git("tag", "v1")
	shallow := filepath.Join(t.TempDir(), "shallow")
	r.git("clone", "-q", "--depth=1", "file://"+r.dir, shallow)
	bare := filepath.Join(t.TempDir(), "bare")
	r.git("clone", "-q", "--bare", r.dir, bare)

	for _, source := range []string{r.dir, r.dir + "/.git", bare, "file://" + r.dir} {
		for branch, isDefault := range map[string]bool{"": true, "trunk": true, "other": false} {
			src, err := open(source, branch)
			if err != nil {
				t.Errorf("Open(%q, %q): %v", source, branch, err)
			} else if src.IsDefault != isDefault || branch != "" && src.Branch != branch {
				t.Errorf("Open(%q, %q) chose %q, default %t", source, branch, src.Branch, src.IsDefault)
			}
		}
	}

	for _, tt := range []struct{ source, branch, want string }{
		{t.TempDir(), "", "not a git repository"},
		{r.dir + "/sub", "", "inside a git repository"},
		{r.dir + "/sub/file", "", "is a file"},
		{r.dir, "gone", `no branch "gone"`},
		{r.dir, "v1", `no branch "v1"`},
		{"file://" + r.dir, "gone", "git clone"},
		{shallow, "", "shallow"},
		{"github.com/you/project", "", "neither a folder nor a git URL"},
	} {
		if _, err := open(tt.source, tt.branch); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Open(%q, %q) returned %v, want %q", tt.source, tt.branch, err, tt.want)
		}
	}
	r.git("checkout", "-q", "--detach")
	if _, err := open(r.dir, ""); err == nil || !strings.Contains(err.Error(), "no default branch") {
		t.Errorf("got %v with no branch checked out", err)
	}
}

func TestConvertMode(t *testing.T) {
	for _, tt := range []struct {
		path    string
		gitMode uint32
		mode    scmv1.Mode
		reason  Reason
	}{
		{"a", 0o100644, scmv1.Mode_MODE_FILE, ""},
		{"a", 0o100664, scmv1.Mode_MODE_FILE, ""},
		{"a", 0o100755, scmv1.Mode_MODE_EXECUTABLE, ""},
		{"a", 0o120000, scmv1.Mode_MODE_SYMLINK, ""},
		{"a", 0o160000, 0, SkippedSubmodule},
		{"a", 0, 0, ""},
		{"a/.scm/b", 0o100644, 0, SkippedPath},
		{"a\xff", 0, 0, SkippedPath},
	} {
		mode, reason, err := convertMode(tt.path, tt.gitMode)
		if mode != tt.mode || reason != tt.reason || err != nil {
			t.Errorf("convertMode(%q, %o) returned %v, %q, %v", tt.path, tt.gitMode, mode, reason, err)
		}
	}
	if _, _, err := convertMode("a", 0o040000); err == nil {
		t.Error("convertMode accepted a directory")
	}
}
