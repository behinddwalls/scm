package workflow

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// lines turns "abc" into three lines.
func lines(s string) string {
	var b strings.Builder
	for _, c := range s {
		b.WriteString(string(c) + "\n")
	}
	return b.String()
}

func TestMerge(t *testing.T) {
	for _, tc := range []struct {
		base, ours, theirs string
		want               string // "" means a conflict
	}{
		{"abcde", "Abcde", "abcdE", "AbcdE"},
		{"abcde", "abcde", "abxde", "abxde"},
		{"abcde", "abxde", "abxde", "abxde"},
		{"abcde", "bcde", "abcdef", "bcdef"},
		{"abcde", "Abxde", "abxdE", "AbxdE"},
		{"abcde", "abXde", "abYde", ""},
		{"abcde", "abXde", "abde", ""},
		{"abcde", "abXde", "abcYe", ""}, // neighbouring lines
		{"", "a", "b", ""},
	} {
		got, conflict := merge(lines(tc.base), lines(tc.ours), lines(tc.theirs), "yours", "main")
		if conflict != (tc.want == "") || !conflict && got != lines(tc.want) {
			t.Errorf("merge(%q, %q, %q) = %q, %v; want %q", tc.base, tc.ours, tc.theirs, got, conflict, tc.want)
		}
		if conflict != hasMarkers(got) {
			t.Errorf("hasMarkers(%q) = %v", got, !conflict)
		}
	}
}

func TestMergeConflictText(t *testing.T) {
	got, conflict := merge("a\nb\nc", "a\nb\nours", "a\nb\ntheirs", "yours", "main")
	want := "a\nb\n<<<<<<< yours\nours\n=======\ntheirs\n>>>>>>> main\n"
	if !conflict || got != want {
		t.Errorf("merge = %q, %v; want %q", got, conflict, want)
	}
}

func TestMergeProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	text := func() string {
		var b strings.Builder
		for range rng.IntN(8) {
			b.WriteString(string("abc"[rng.IntN(3)]) + "\n")
		}
		return strings.TrimSuffix(b.String(), map[bool]string{true: "\n"}[rng.IntN(4) == 0])
	}
	for range 20000 {
		base, x, y := text(), text(), text()
		for _, tc := range [][3]string{{base, x, base}, {base, base, x}, {base, x, x}} {
			if got, conflict := merge(tc[0], tc[1], tc[2], "", ""); conflict || got != x {
				t.Fatalf("merge(%q) = %q, %v; want %q", tc, got, conflict, x)
			}
		}
		one, c1 := merge(base, x, y, "", "")
		two, c2 := merge(base, y, x, "", "")
		if c1 != c2 || !c1 && one != two {
			t.Fatalf("merging %q and %q over %q depends on the order: %q and %q", x, y, base, one, two)
		}
	}
}
