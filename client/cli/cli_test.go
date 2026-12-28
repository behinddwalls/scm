package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/client/config"
	"github.com/behinddwalls/scm/client/workflow"
)

type result struct {
	code     int
	out, err string
}

// testApp runs commands against settings of its own.
type testApp struct {
	configDir string
	env       map[string]string
}

func newTestApp(t *testing.T) *testApp {
	return &testApp{configDir: t.TempDir(), env: map[string]string{}}
}

func (a *testApp) run(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return a.runIn(t, t.TempDir(), stdin, args...)
}

func (a *testApp) runIn(t *testing.T, dir, stdin string, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(t.Context(), &App{
		In:        strings.NewReader(stdin),
		Out:       &out,
		Err:       &errOut,
		Dir:       dir,
		ConfigDir: a.configDir,
		Getenv:    func(k string) string { return a.env[k] },
		Version:   "test",
	}, args)
	return result{code: code, out: out.String(), err: errOut.String()}
}

func (a *testApp) config(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Load(a.configDir, func(k string) string { return a.env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return c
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
		got := newTestApp(t).run(t, "", tc.args...)
		if got.code != tc.want {
			t.Errorf("scm %q exited with %d, want %d\n%s", tc.args, got.code, tc.want, got.err)
		}
		if (got.code == ExitOK) != (got.err == "") {
			t.Errorf("scm %q exited with %d and printed %q", tc.args, got.code, got.err)
		}
	}
}

func TestLogin(t *testing.T) {
	_, url := startServer(t)
	app := newTestApp(t)
	got := app.run(t, "secret\n", "login", url+"/")
	if got.code != ExitOK || !strings.Contains(got.out, "as Ada <ada@example.com>") {
		t.Fatalf("login: %+v", got)
	}
	if strings.Contains(got.out+got.err, "secret") {
		t.Error("login printed the token")
	}
	want := config.Server{URL: url, Token: "secret"}
	if s, err := app.config(t).Default(); err != nil || s != want {
		t.Errorf("saved %v, %v; want %v", s, err, want)
	}

	// A token that does not work is not saved over one that does.
	got = app.run(t, "wrong", "login", url)
	if got.code != ExitError || !strings.Contains(got.err, "did not accept your token") {
		t.Errorf("login with a wrong token: %+v", got)
	}
	if s, err := app.config(t).Default(); err != nil || s != want {
		t.Errorf("after a failed login the settings hold %v, %v", s, err)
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
		app := newTestApp(t)
		if got := app.run(t, token, "login", "http://localhost"); got.code != ExitError {
			t.Errorf("token %.20q: exit %d, want %d", token, got.code, ExitError)
		}
		if _, err := app.config(t).Default(); err == nil {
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
