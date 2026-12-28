// Package testtools finds the programs that tests run. Bazel downloads a fixed
// version of each, so nothing has to be installed or started first.
package testtools

import (
	"os"
	"testing"

	"github.com/bazelbuild/rules_go/go/runfiles"
)

// Find returns the file at a path that BUILD.bazel put in a variable. Under
// "go test", which leaves the variable empty, it returns "".
func Find(t *testing.T, path string) string {
	t.Helper()
	if path == "" {
		// The linker says nothing when BUILD.bazel names the wrong variable.
		if os.Getenv("BAZEL_TEST") != "" {
			t.Fatal("BUILD.bazel doesn't set the path of a program that this test needs")
		}
		return ""
	}
	file, err := runfiles.Rlocation(path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
