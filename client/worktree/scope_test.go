package worktree

import (
	"slices"
	"testing"
)

func TestScope(t *testing.T) {
	s, err := NewScope([]string{"src/app/", "docs", "docs"})
	if err != nil || !slices.Equal(s, Scope{"docs", "src/app"}) {
		t.Fatalf("NewScope = %q, %v", s, err)
	}
	for file, want := range map[string]bool{
		"README":        true,
		"docs/a":        true,
		"docs/deep/a":   true,
		"src/a":         true, // directly in a folder above src/app
		"src/app/a/b":   true,
		"src/other/a":   false,
		"src/apple/a":   false,
		"documents/a":   false,
		"other/docs/a":  false,
		"src/app.go":    true,
		"docs2":         true,
		"src/ap/file":   false,
		"src/app/x.go":  true,
		"src/other/b/c": false,
	} {
		if got := s.Has(file); got != want {
			t.Errorf("Has(%q) = %v, want %v", file, got, want)
		}
		if !(Scope{}).Has(file) {
			t.Errorf("the empty scope lacks %q", file)
		}
	}
	for dir, want := range map[string]bool{".": false, "src": false, "src/app": true, "docs/deep": true} {
		if got := s.HasAllOf(dir); got != want {
			t.Errorf("HasAllOf(%q) = %v, want %v", dir, got, want)
		}
	}
	for _, all := range [][]string{nil, {"."}, {"src", "/"}, {""}} {
		if s, err := NewScope(all); err != nil || len(s) != 0 {
			t.Errorf("NewScope(%q) = %q, %v; want everything", all, s, err)
		}
	}
	for _, bad := range []string{"..", "a/../../b", ".scm", "a//.git"} {
		if s, err := NewScope([]string{bad}); err == nil {
			t.Errorf("NewScope(%q) = %q", bad, s)
		}
	}
}
