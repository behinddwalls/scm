package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/test/testutil"
)

// Where Bazel put the go command. BUILD.bazel sets it.
var goPath string

const (
	passes = `package p

import "testing"

func FuzzPasses(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }

func TestNotFuzzed(t *testing.T) { t.Fatal("only fuzz targets should run") }
`
	fails = `package p

import "testing"

func FuzzFails(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) { t.Fatal("always") })
}
`
	empty = "package p\n"
)

func TestFuzz(t *testing.T) {
	if testutil.Find(t, goPath) == "" {
		t.Skip("run this test with ./tools/bazel test")
	}
	// The go command needs these, and all cases share what it builds.
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	for _, test := range []struct {
		name     string
		packages map[string]string
		want     []string
		err      string
	}{
		{
			name:     "every target passes",
			packages: map[string]string{"a": passes, "b": passes, "c": empty},
			want:     []string{"== example.com/m/a FuzzPasses", "== example.com/m/b FuzzPasses", "2 targets, 0 failed"},
		},
		{
			name:     "goes on after a target fails",
			packages: map[string]string{"a": fails, "b": passes},
			want:     []string{"== example.com/m/a FuzzFails", "== example.com/m/b FuzzPasses", "2 targets, 1 failed"},
			err:      "1 of 2 targets failed",
		},
		{
			name:     "no targets",
			packages: map[string]string{"a": empty},
			err:      "no fuzz targets",
		},
		{
			name:     "tests that don't build",
			packages: map[string]string{"a": "package p\n\nvar x int = \"\"\n", "b": passes},
			err:      "go test -list ^Fuzz example.com/m/a",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, "go.mod"), "module example.com/m\n\ngo 1.26.0\n")
			write(t, filepath.Join(root, "go.sum"), "")
			for name, source := range test.packages {
				write(t, filepath.Join(root, name, "p_test.go"), source)
			}
			var out, stderr bytes.Buffer
			err := fuzz(root, "10x", &out, &stderr)
			if test.err == "" && err != nil {
				t.Fatalf("%v\n%s%s", err, &out, &stderr)
			}
			if test.err != "" && (err == nil || !strings.Contains(err.Error(), test.err)) {
				t.Fatalf("got error %v, want one with %q", err, test.err)
			}
			for _, want := range test.want {
				if !strings.Contains(out.String(), want+"\n") {
					t.Errorf("the output has no line %q:\n%s%s", want, &out, &stderr)
				}
			}
		})
	}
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
