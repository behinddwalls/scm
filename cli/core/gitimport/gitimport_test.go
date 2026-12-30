package gitimport

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/test/testutil/testgit"
)

func TestOpen(t *testing.T) {
	r := testgit.NewRepo(t)
	open := func(source, branch string) (*Source, error) {
		var stderr bytes.Buffer
		src, err := Open(t.Context(), source, SourceOptions{Branch: branch, Stderr: &stderr})
		if err == nil {
			t.Cleanup(func() { src.Close() })
		}
		return src, err
	}
	if _, err := open(r.Dir, ""); err == nil || !strings.Contains(err.Error(), "no branch") {
		t.Errorf("got %v from a repository without commits", err)
	}
	r.Write("sub/file", "x")
	r.Commit("x")
	r.Commit("y")
	r.Git("branch", "other")
	r.Git("tag", "v1")
	shallow := filepath.Join(t.TempDir(), "shallow")
	r.Git("clone", "-q", "--depth=1", "file://"+r.Dir, shallow)
	bare := filepath.Join(t.TempDir(), "bare")
	r.Git("clone", "-q", "--bare", r.Dir, bare)

	for _, source := range []string{r.Dir, r.Dir + "/.git", bare, "file://" + r.Dir} {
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
		{r.Dir + "/sub", "", "inside a git repository"},
		{r.Dir + "/sub/file", "", "is a file"},
		{r.Dir, "gone", `no branch "gone"`},
		{r.Dir, "v1", `no branch "v1"`},
		{"file://" + r.Dir, "gone", "git clone"},
		{shallow, "", "shallow"},
		{"github.com/you/project", "", "neither a folder nor a git URL"},
	} {
		if _, err := open(tt.source, tt.branch); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Open(%q, %q) returned %v, want %q", tt.source, tt.branch, err, tt.want)
		}
	}
	r.Git("checkout", "-q", "--detach")
	if _, err := open(r.Dir, ""); err == nil || !strings.Contains(err.Error(), "no default branch") {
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
