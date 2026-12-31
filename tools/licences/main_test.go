package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/test/testutil"
)

// Where Bazel put the go command. BUILD.bazel sets it.
var goPath string

// module is a program that needs one library on a Mac, one on Linux, and none of a third.
var module = map[string]string{
	"go.mod": `module example.com/m

go 1.26.0

require (
	example.com/linux v1.0.0
	example.com/mac v1.0.0
	example.com/unused v1.0.0
)

replace (
	example.com/linux => ./libs/linux
	example.com/mac => ./libs/mac
	example.com/unused => ./libs/unused
)
`,
	"go.sum":                 "",
	"program/main.go":        "package main\n\nfunc main() {}\n",
	"program/main_darwin.go": "package main\n\nimport _ \"example.com/mac\"\n",
	"program/main_linux.go":  "package main\n\nimport _ \"example.com/linux\"\n",
	"libs/linux/go.mod":      "module example.com/linux\n",
	"libs/linux/p.go":        "package linux\n",
	"libs/linux/LICENSE":     "linux licence\n",
	"libs/mac/go.mod":        "module example.com/mac\n",
	"libs/mac/p.go":          "package mac\n",
	"libs/mac/licence.md":    "mac licence\n",
	"libs/unused/go.mod":     "module example.com/unused\n",
	"libs/unused/p.go":       "package unused\n",
}

func TestContents(t *testing.T) {
	root := newModule(t)
	got, err := contents(root, "./program")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"example.com/linux " + filepath.Join(root, "libs/linux"),
		"example.com/mac " + filepath.Join(root, "libs/mac"),
	}
	if len(got) != 3 || !slices.Equal(got[:2], want) {
		t.Fatalf("got %q, want %q and Go", got, want)
	}
	goroot, ok := strings.CutPrefix(got[2], "Go ")
	if _, err := os.Stat(filepath.Join(goroot, "bin/go")); !ok || err != nil {
		t.Errorf("%q isn't where Go is: %v", got[2], err)
	}
}

func TestLicences(t *testing.T) {
	// This stands in for the folder of Go, whose licence isn't among a test's files.
	dir := filepath.Join(t.TempDir(), "with a space")
	for name, content := range map[string]string{
		"LICENSE":           "licence of a\n",
		"PATENTS":           "patents of a\n",
		"README":            "about a\n",
		"notice.txt":        "notice of a\n",
		"src/other/LICENSE": "of something inside a\n",
	} {
		write(t, filepath.Join(dir, name), content)
	}
	got, err := licences([]string{"example.com/a " + dir})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("=", 80)
	want := "scm contains the software below, under these licences.\n" +
		"\n" + line + "\nexample.com/a: LICENSE\n" + line + "\n\nlicence of a\n" +
		"\n" + line + "\nexample.com/a: PATENTS\n" + line + "\n\npatents of a\n" +
		"\n" + line + "\nexample.com/a: notice.txt\n" + line + "\n\nnotice of a\n"
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestUpdateRefusesALibraryWithoutALicence(t *testing.T) {
	root := newModule(t)
	if err := os.Remove(filepath.Join(root, "libs/mac/licence.md")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	write(t, out, "before")
	err := update(root, "./program", "out")
	if err == nil || !strings.Contains(err.Error(), "no licence for example.com/mac") {
		t.Errorf("got error %v, want one that names the library", err)
	}
	if got := read(t, out); got != "before" {
		t.Errorf("the file changed to %q", got)
	}
}

func newModule(t *testing.T) string {
	t.Helper()
	if testutil.Find(t, goPath) == "" {
		t.Skip("run this test with ./tools/bazel test")
	}
	// The go command needs these.
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	// The go command prints paths without links, and on a Mac this folder is behind one.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range module {
		write(t, filepath.Join(root, name), content)
	}
	return root
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
