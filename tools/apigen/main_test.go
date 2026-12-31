package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/behinddwalls/scm/test/testutil"
)

// Where Bazel put the programs. BUILD.bazel sets these.
var bufPath, pluginPath string

const definition = `syntax = "proto3";

package example.v1;

option go_package = "example.com/m/example/v1;examplev1";

message Thing {
  string name = 1;
}
`

func TestGenerate(t *testing.T) {
	out, err := generateFrom(t, definition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "example/v1/example.pb.go")); err != nil {
		t.Error(err)
	}
}

func TestGenerateRefusesWhatTheLinterFinds(t *testing.T) {
	out, err := generateFrom(t, definition+"\nmessage badly_named {}\n")
	if err == nil {
		t.Error("there is no error")
	}
	if _, err := os.Stat(filepath.Join(out, "example")); !os.IsNotExist(err) {
		t.Errorf("it generated code all the same (%v)", err)
	}
}

// generateFrom runs generate on an API with one file, and returns the output folder.
func generateFrom(t *testing.T, proto string) (string, error) {
	t.Helper()
	buf, plugin := testutil.Find(t, bufPath), testutil.Find(t, pluginPath)
	if buf == "" || plugin == "" {
		t.Skip("run this test with ./tools/bazel test")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"api/buf.yaml":                 "version: v2\n",
		"api/buf.gen.yaml":             "version: v2\nplugins:\n  - local: protoc-gen-go\n    out: .\n    opt: paths=source_relative\n",
		"api/example/v1/example.proto": proto,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Bazel gives it relative paths.
	t.Chdir(dir)
	return filepath.Join(dir, "out"), generate(buf, "api", "out", []string{plugin})
}
