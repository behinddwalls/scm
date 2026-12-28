// Package testtools gives tests the other programs they need: git, Postgres
// and an S3 server. Bazel downloads a fixed version of each, so nothing has to
// be installed or started first. "go test" doesn't have them. There, git is the
// installed one, and a test that needs a server is skipped.
package testtools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bazelbuild/rules_go/go/runfiles"
)

// Where Bazel put the programs. BUILD.bazel sets these.
var gitPath, postgresPath, weedPath string

// UseGit makes the test, and the code it calls, run the downloaded git.
func UseGit(t *testing.T) {
	t.Helper()
	if gitPath == "" {
		return
	}
	bin := filepath.Dir(find(t, gitPath))
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	// Without these, it looks in the folder that it was built for.
	t.Setenv("GIT_EXEC_PATH", filepath.Join(bin, "../libexec/git-core"))
	t.Setenv("GIT_TEMPLATE_DIR", filepath.Join(bin, "../share/git-core/templates"))
}

func find(t *testing.T, path string) string {
	t.Helper()
	file, err := runfiles.Rlocation(path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
