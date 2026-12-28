package ignore

import (
	"bytes"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		patterns string
		path     string // a slash at the end marks a directory
		want     bool
	}{
		{"", "a", false},
		{"# a\n\n  \n", "a", false},
		{"a", "a", true},
		{"a", "x/y/a", true},
		{"a", "ab", false},
		{"/a", "a", true},
		{"/a", "x/a", false},
		{"x/a", "x/a", true},
		{"x/a", "y/x/a", false},
		{"a/", "a", false},
		{"a/", "a/", true},
		{"a/", "x/a/", true},
		{"*.log", "x/y.log", true},
		{"*.log", ".log", true},
		{"x/*", "x/y", true},
		{"x/*.c", "x/y/z.c", false},
		{"**/a", "a", true},
		{"**/a", "x/y/a", true},
		{"x/**", "x/", false},
		{"x/**", "x/y/z", true},
		{"x/**/a", "x/a", true},
		{"x/**/a", "x/1/2/a", true},
		{"a**b", "a123b", true},
		{"/a**b", "a/b", false},
		{"*.log\n!keep.log", "keep.log", false},
		{"!keep.log\n*.log", "keep.log", true},
		{`\!a`, "!a", true},
		{`\#a`, "#a", true},
		{"a  ", "a", true},
		{`a\ `, "a ", true},
		{"a\r\nb\r\n", "a", true},
		{"\ufeffa", "a", true},
		{"[a-c]x", "bx", true},
		{"[!a-c]x", "bx", false},
		{"[]]", "]", true},
		{"[[:digit:]]", "7", true},
		{"[a", "[a", false},
		{`a\`, `a\`, false},
		{"?", "\u00e9", false}, // git counts bytes
	} {
		var r *Rules
		path, isDir := strings.CutSuffix(tc.path, "/")
		if got := r.Add("", []byte(tc.patterns)).Match(path, isDir); got != tc.want {
			t.Errorf("%q on %q = %v, want %v", tc.patterns, tc.path, got, tc.want)
		}
	}
}

func TestNestedRules(t *testing.T) {
	var none *Rules
	root := none.Add("", []byte("*.log\n/top"))
	sub := root.Add("sub", []byte("!keep.log\n/top"))
	for path, want := range map[string]bool{
		"sub/x.log":    true,
		"sub/keep.log": false,
		"sub/top":      true,
		"sub/x/top":    false,
		"sub/x":        false,
	} {
		if got := sub.Match(path, false); got != want {
			t.Errorf("Match(%q) = %v, want %v", path, got, want)
		}
	}
	if !root.Match("keep.log", false) {
		t.Error("a directory's rules changed those of its parent")
	}
}

func TestHostilePatternIsFast(t *testing.T) {
	var r *Rules
	r = r.Add("", []byte(strings.Repeat("*a", 50)+"b\n"+strings.Repeat("**/a/", 50)+"b"))
	start := time.Now()
	r.Match(strings.Repeat("a", 250), false)
	r.Match(strings.Repeat("a/", 2000)+"a", false)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("matching took %v", d)
	}
}

// TestAgainstGit compares random patterns with what git itself does.
func TestAgainstGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	run := func(stdin string, args ...string) string {
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "XDG_CONFIG_HOME="+dir)
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		// check-ignore exits with 1 when nothing is ignored.
		if exit, ok := err.(*exec.ExitError); err != nil && !(ok && exit.ExitCode() == 1 && args[0] == "check-ignore") {
			t.Fatalf("git %q: %v\n%s", args, err, stderr.Bytes())
		}
		return string(out)
	}
	run("", "init", "-q")

	rng := rand.New(rand.NewPCG(1, 2))
	random := func(alphabet []string, max int) string {
		var b strings.Builder
		for range 1 + rng.IntN(max) {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		return b.String()
	}
	pieces := []string{"a", "b", "a", "b", "/", "/", "*", "**", "**/", "/**", "?", "[ab]", "[!a]", "[a-", "]", `\`, "!", " ", "#", "[[:alpha:]]"}

	// Real directories, because git looks at the disk to tell them from files.
	var paths []string
	for _, a := range []string{"a", "b", "ab", "ba"} {
		for _, b := range []string{"a", "b", "aab"} {
			for _, c := range []string{"a", "b", "bab"} {
				paths = append(paths, a+"/"+b+"/"+c)
			}
			if err := os.MkdirAll(filepath.Join(dir, a, b), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Doubled slashes, and slashes between square brackets, follow accidents of
	// git's code that nobody relies on.
	accident := regexp.MustCompile(`//|\[[^\]\n]*/`)
	for range 400 {
		content := random(pieces, 6) + "\n" + random(pieces, 6) + "\n"
		if accident.MatchString(content) {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		ignored := make(map[string]bool)
		for line := range strings.Lines(run(strings.Join(paths, "\n")+"\n", "check-ignore", "--no-index", "--stdin")) {
			ignored[strings.TrimSuffix(line, "\n")] = true
		}
		var none *Rules
		rules := none.Add("", []byte(content))
		for _, path := range paths {
			got := false
			for i, c := range path {
				if c == '/' && rules.Match(path[:i], true) {
					got = true
				}
			}
			got = got || rules.Match(path, false)
			if got != ignored[path] {
				t.Errorf("patterns %q on %q: ignored = %v, git says %v", content, path, got, ignored[path])
			}
		}
	}
}
