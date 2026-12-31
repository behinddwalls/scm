package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain lets this program stand in for scm. CI runs "make try" with the real one.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "scm" {
		os.Exit(fakeSCM(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeSCM(args []string) int {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	fmt.Printf("%q in %s\n", args, filepath.Base(dir))
	if args[0] == os.Getenv("FAKE_SCM_FAILS") {
		return 1
	}
	if args[0] == "checkout" {
		if err := os.Mkdir(args[2], 0o755); err != nil {
			panic(err)
		}
	}
	return 0
}

func TestFirstChange(t *testing.T) {
	dir := withFakeSCM(t)
	var out bytes.Buffer
	if err := firstChange(&out, dir, "demo"); err != nil {
		t.Fatal(err)
	}
	want := `
$ scm checkout --create demo
["checkout" "--create" "demo"] in work

$ cd demo

$ echo hello > README

$ scm status
["status"] in demo

$ scm commit -m "Say hello"
["commit" "-m" "Say hello"] in demo

$ scm land
["land"] in demo

$ scm log
["log"] in demo
`
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", &out, want)
	}
	readme, err := os.ReadFile(filepath.Join(dir, "demo", "README"))
	if err != nil {
		t.Fatal(err)
	}
	if string(readme) != "hello\n" {
		t.Errorf("README has %q", readme)
	}
}

func TestFirstChangeStopsWhenACommandFails(t *testing.T) {
	dir := withFakeSCM(t)
	t.Setenv("FAKE_SCM_FAILS", "commit")
	var out bytes.Buffer
	if err := firstChange(&out, dir, "demo"); err == nil {
		t.Error("there is no error")
	}
	if bytes.Contains(out.Bytes(), []byte("$ scm land")) {
		t.Errorf("it went on after the failure:\n%s", &out)
	}
}

// withFakeSCM puts this program on the path as scm, and returns a folder to work in.
func withFakeSCM(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := copyProgram(self, filepath.Join(bin, "scm")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSavedToken(t *testing.T) {
	for _, test := range []struct{ name, content, want string }{
		{"as make start writes it", "SCM_ADMIN_TOKEN=abc\nSCM_PORT=1\n", "abc"},
		{"with quotes", "SCM_ADMIN_TOKEN=\"abc\"\n", "abc"},
		{"with single quotes", "SCM_ADMIN_TOKEN='abc'\n", "abc"},
		{"with a comment", "SCM_ADMIN_TOKEN=abc  # mine\n", "abc"},
		{"with quotes and a comment", "SCM_ADMIN_TOKEN=\"abc\" # mine\n", "abc"},
		{"with a # inside", "SCM_ADMIN_TOKEN=a#bc\n", "a#bc"},
		{"twice", "SCM_ADMIN_TOKEN=abc\nSCM_ADMIN_TOKEN=def", "def"},
		{"none", "# SCM_ADMIN_TOKEN=abc\nSCM_PORT=1\n", ""},
		{"empty", "SCM_ADMIN_TOKEN=\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := savedToken(path)
			if got != test.want || (err == nil) != (test.want != "") {
				t.Errorf("got %q and error %v, want %q", got, err, test.want)
			}
		})
	}
}
