package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/client/config"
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
	var out, errOut bytes.Buffer
	code := Run(t.Context(), &App{
		In:        strings.NewReader(stdin),
		Out:       &out,
		Err:       &errOut,
		Dir:       t.TempDir(),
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
	app := newTestApp(t)
	got := app.run(t, "secret\n", "login", "http://LOCALHOST:8080/")
	if got.code != ExitOK {
		t.Fatalf("login failed: %s", got.err)
	}
	if strings.Contains(got.out+got.err, "secret") {
		t.Error("login printed the token")
	}
	want := config.Server{URL: "http://localhost:8080", Token: "secret"}
	if s, err := app.config(t).Default(); err != nil || s != want {
		t.Errorf("saved %v, %v; want %v", s, err, want)
	}
}

func TestLoginWarnsAboutPlainHTTP(t *testing.T) {
	for server, want := range map[string]bool{
		"http://localhost:8080": false,
		"http://127.0.0.1:8080": false,
		"http://[::1]:8080":     false,
		"https://example.com":   false,
		"http://example.com":    true,
		"http://10.0.0.1":       true,
	} {
		got := newTestApp(t).run(t, "secret", "login", server)
		if got.code != ExitOK || strings.Contains(got.err, "Warning") != want {
			t.Errorf("login %s: exit %d, printed %q; want a warning: %v", server, got.code, got.err, want)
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
