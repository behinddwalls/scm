package command

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/config"
	"github.com/behinddwalls/scm/cli/core/gitimport"
	"github.com/behinddwalls/scm/cli/core/workflow"
)

type result struct {
	code     int
	out, err string
}

// run runs a command that finds its settings in configDir.
func run(t *testing.T, configDir, stdin string, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(t.Context(), &App{
		In:        strings.NewReader(stdin),
		Out:       &out,
		Err:       &errOut,
		Dir:       t.TempDir(),
		ConfigDir: configDir,
		Getenv:    func(string) string { return "" },
		Version:   "test",
	}, args)
	return result{code: code, out: out.String(), err: errOut.String()}
}

func TestExitCodes(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{}, ExitOK},
		{[]string{"--version"}, ExitOK},
		{[]string{"login", "--help"}, ExitOK},
		{[]string{"nonsense"}, ExitUsage},
		{[]string{"--nonsense"}, ExitUsage},
		{[]string{"login"}, ExitUsage},
		{[]string{"login", "--nonsense", "http://localhost"}, ExitUsage},
		{[]string{"login", "not-a-url"}, ExitUsage},
		{[]string{"login", "http://localhost"}, ExitError}, // no token on stdin
	} {
		got := run(t, t.TempDir(), "", tc.args...)
		if got.code != tc.want {
			t.Errorf("scm %q exited with %d, want %d\n%s", tc.args, got.code, tc.want, got.err)
		}
		if (got.code == ExitOK) != (got.err == "") {
			t.Errorf("scm %q exited with %d and printed %q", tc.args, got.code, got.err)
		}
	}
}

func TestIsPrivate(t *testing.T) {
	for server, want := range map[string]bool{
		"http://localhost:8080": true,
		"http://127.0.0.1:8080": true,
		"http://[::1]:8080":     true,
		"https://example.com":   true,
		"http://example.com":    false,
		"http://10.0.0.1":       false,
	} {
		if got := isPrivate(server); got != want {
			t.Errorf("isPrivate(%q) = %v, want %v", server, got, want)
		}
	}
}

func TestLoginRejectsBadTokens(t *testing.T) {
	for _, token := range []string{"", " \n", "two words", "line\nbreak", "caf\u00e9", strings.Repeat("a", maxTokenLen+1)} {
		configDir := t.TempDir()
		if got := run(t, configDir, token, "login", "http://localhost"); got.code != ExitError {
			t.Errorf("token %.20q: exit %d, want %d", token, got.code, ExitError)
		}
		c, err := config.Load(configDir, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Default(); err == nil {
			t.Errorf("token %.20q was saved", token)
		}
	}
}

// Paths come from other people, and must not add lines to a message.
func TestDescribeConflict(t *testing.T) {
	got := describe(&workflow.ConflictError{Ref: "main", Paths: []string{"a\nEverything landed."}})
	if strings.Contains(got, "\nEverything") {
		t.Errorf("a path added a line to %q", got)
	}
}

func TestPrintChangeset(t *testing.T) {
	var out strings.Builder
	printChangeset(&out, &scmv1.Changeset{
		Id: "sha256-1", Message: "Fix it\n\nAt last.\n",
		Author: &scmv1.Signature{Name: "Ada", Email: "ada@example.com", UnixSeconds: 1e9, OffsetMinutes: 120},
	})
	want := `changeset sha256-1
Author: Ada <ada@example.com>
Date:   Sun Sep 9 03:46:40 2001 +0200

    Fix it
    
    At last.
`
	if out.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", out.String(), want)
	}
}

func TestRepoName(t *testing.T) {
	for source, want := range map[string]string{
		"https://github.com/you/Project.git": "project",
		"https://github.com/you/project/":    "project",
		"git@github.com:project.git":         "project",
		"/home/you/project/.git":             "project",
		"/home/you/project":                  "project",
	} {
		if got := repoName(source); got != want {
			t.Errorf("repoName(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestPrintNotices(t *testing.T) {
	var out strings.Builder
	notices := []gitimport.Notice{{Reason: gitimport.AlteredText, GitCommit: "0123456789abcdef"}}
	for i := range maxNotices + 2 {
		notices = append(notices, gitimport.Notice{Reason: gitimport.SkippedPath, Path: fmt.Sprintf("p%d\x1b", i), GitCommit: "fedcba9876543210"})
	}
	printNotices(&out, notices)
	for _, want := range []string{"  0123456789ab\n", "  p0\uFFFD (since fedcba987654)\n", "  and 2 more\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, &out)
		}
	}
	if strings.Contains(out.String(), "p10") {
		t.Errorf("too many paths are listed:\n%s", &out)
	}
}
