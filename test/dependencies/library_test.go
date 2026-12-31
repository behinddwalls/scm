// Package dependencies tests the rules in AGENTS.md about what depends on what. Most
// of them are in BUILD.bazel.
package dependencies

import (
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/test/testutil"
)

// Where Bazel put the source files of the library, with a space between them.
// BUILD.bazel sets it.
var libraryPaths string

// TestLibraryLeavesHTTPAndLogsToTheHost looks at what the library itself imports. What
// it needs from outside may still use HTTP for something.
func TestLibraryLeavesHTTPAndLogsToTheHost(t *testing.T) {
	paths := strings.Fields(libraryPaths)
	if len(paths) == 0 {
		testutil.Find(t, "") // fails if Bazel runs this
		t.Skip("run this test with ./tools/bazel test")
	}
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), testutil.Find(t, path), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"net/http", "connectrpc.com", "log"} {
				if strings.HasPrefix(imported+"/", forbidden+"/") {
					t.Errorf("%s imports %s. AGENTS.md says why it may not.", path, imported)
				}
			}
		}
	}
}
