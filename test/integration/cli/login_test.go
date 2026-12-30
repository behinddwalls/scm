// Package cli_test runs the commands of the client against a server.
package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/cli/command"
	"github.com/behinddwalls/scm/cli/core/config"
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
	code := command.Run(t.Context(), &command.App{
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

func TestLogin(t *testing.T) {
	_, url := startServer(t)
	app := newTestApp(t)
	got := app.run(t, "secret\n", "login", url+"/")
	if got.code != command.ExitOK || !strings.Contains(got.out, "as Ada <ada@example.com>") {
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
	if got.code != command.ExitError || !strings.Contains(got.err, "did not accept your token") {
		t.Errorf("login with a wrong token: %+v", got)
	}
	if s, err := app.config(t).Default(); err != nil || s != want {
		t.Errorf("after a failed login the settings hold %v, %v", s, err)
	}
}
