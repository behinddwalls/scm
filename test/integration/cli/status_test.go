package cli_test

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/cli/command"
	"github.com/behinddwalls/scm/test/testutil/testgit"
)

func (u *user) path(name string) string { return filepath.Join(u.dir, name) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestStatus(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	if got := u.scm("status"); got != "project, branch main\nNo edits.\n" {
		t.Errorf("status = %q", got)
	}
	u.write("src/a", "2")
	u.scm("commit", "-m", "Edit")
	u.write("new", "")
	want := "project, branch main\nCommitted but not landed: 1\n  added     new\n"
	if got := u.in("src").scm("status"); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
}

// tree reads every file below a folder, except the client's own.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	must(t, filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d.Name() == ".scm" {
				return fs.SkipDir
			}
			return err
		}
		rel, _ := filepath.Rel(dir, name)
		if d.Type() == fs.ModeSymlink {
			target, err := os.Readlink(name)
			files[rel] = "-> " + target
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(name)
		files[rel] = map[bool]string{true: "x ", false: "- "}[info.Mode()&0o100 != 0] + string(b)
		return err
	}))
	return files
}

// TestDiffIsAPatch has git apply the output of diff to a second checkout.
func TestDiffIsAPatch(t *testing.T) {
	testgit.Use(t)
	_, url := startServer(t)
	u := newProject(t, url)
	long := strings.Repeat("line\n", 50)
	u.write("long", "first\n"+long+"last")
	u.write("run.sh", "#!/bin/sh\n")
	u.write("with space", "1\n")
	u.write("becomes-link", "text\n")
	must(t, os.Symlink("README", u.path("link")))
	u.scm("commit", "-m", "More")
	u.scm("land")
	other := newUser(t, url)
	other.scm("checkout", "project")
	other = other.in("project")

	u.write("long", "FIRST\n"+long+"more\nlast\n")
	u.write("with space", "2\n")
	u.write("odd\t\"name\"", "x\n")
	u.write("empty", "")
	must(t, os.Remove(u.path("src/a")))
	must(t, os.Chmod(u.path("run.sh"), 0o755))
	must(t, os.Remove(u.path("becomes-link")))
	must(t, os.Symlink("long", u.path("becomes-link")))
	must(t, os.Remove(u.path("link")))
	must(t, os.Symlink("long", u.path("link")))

	cmd := exec.Command("git", "apply", "-")
	cmd.Dir = other.dir
	patch := u.scm("diff")
	cmd.Stdin = strings.NewReader(patch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply: %v\n%s\n%s", err, out, patch)
	}
	want, got := tree(t, u.dir), tree(t, other.dir)
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%q is %q after the patch, want %q", name, got[name], want[name])
		}
	}
	if len(got) != len(want) {
		t.Errorf("the patch gives %d files, want %d", len(got), len(want))
	}
}

// Old versions are fetched in groups, and none may be missed in between.
func TestDiffOfManyFiles(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	const files = 120
	for i := range files {
		u.write(fmt.Sprintf("many/%d", i), fmt.Sprintf("old %d\n", i))
	}
	u.scm("commit", "-m", "Many")
	for i := range files {
		u.write(fmt.Sprintf("many/%d", i), fmt.Sprintf("new %d\n", i))
	}
	got := u.scm("diff")
	for i := range files {
		if n := strings.Count(got, fmt.Sprintf("-old %d\n+new %d\n", i, i)); n != 1 {
			t.Errorf("file %d is in the diff %d times", i, n)
		}
	}
}

func TestDiffOfSomeFiles(t *testing.T) {
	_, url := startServer(t)
	u := newProject(t, url)
	u.write("README", "bye\n")
	u.write("src/a", "bin\x00ary")
	got := u.try("diff", "src")
	if got.code != command.ExitOK || !strings.Contains(got.out, "Binary files a/src/a and b/src/a differ") || strings.Contains(got.out, "README") {
		t.Errorf("diff src = %+v", got)
	}
	wantAll(t, got.err, "Warning: the diff lacks the content of src/a")
	if got := u.in("src").scm("diff", "../README"); !strings.Contains(got, "-hello\n+bye\n") || strings.Contains(got, "src/a") {
		t.Errorf("diff ../README = %q", got)
	}
}
