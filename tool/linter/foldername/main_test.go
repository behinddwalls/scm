package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/behinddwalls/scm/test/testutil/testgit"
)

func TestPlurals(t *testing.T) {
	files := []string{
		"README.md", "docs.md", "doc/rfc/stores.md", "test/e2e/e2e_test.go", // only folders count
		"server/access/a.go", "server/status/a.go", "server/analysis/a.go", "server/extension/refstore/postgres/a.go",
		".github/workflows/ci.yml", ".claude/skills/find-gaps/SKILL.md",
		"docs/a.md", "docs/b.md", "tool/linters/a/b.go", "Tools/a.go", "server/open-refs/a.go",
	}
	want := []string{"Tools", "docs", "server/open-refs", "tool/linters"}
	if got := plurals(files); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestList checks that a folder counts from before it is committed until it is gone.
func TestList(t *testing.T) {
	r := testgit.NewRepo(t)
	r.Write(".gitignore", "/bazel-*\n")
	r.Write("old/a", "")
	r.Write("moved/a", "")
	r.Git("add", "--all")
	if err := os.Rename(filepath.Join(r.Dir, "moved"), filepath.Join(r.Dir, "new name")); err != nil {
		t.Fatal(err)
	}
	r.Write("bazel-outs/a", "")
	got, err := list(r.Dir)
	slices.Sort(got)
	if want := []string{".gitignore", "new name/a", "old/a"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}
