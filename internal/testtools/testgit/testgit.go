// Package testgit has tests run a fixed version of git.
package testgit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/internal/testtools"
)

// path is where Bazel put git. BUILD.bazel sets it.
var path string

// Use makes the test, and the code it calls, run Bazel's git. Under "go test",
// they run the installed one.
func Use(t *testing.T) {
	t.Helper()
	git := testtools.Find(t, path)
	if git == "" {
		return
	}
	bin := filepath.Dir(git)
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	// Without these, it looks in the folder that it was built for.
	t.Setenv("GIT_EXEC_PATH", filepath.Join(bin, "../libexec/git-core"))
	t.Setenv("GIT_TEMPLATE_DIR", filepath.Join(bin, "../share/git-core/templates"))
}
