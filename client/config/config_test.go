package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func load(t *testing.T, dir string, vars map[string]string) *Config {
	t.Helper()
	c, err := Load(dir, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSaveLogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scm")
	if _, err := load(t, dir, nil).Default(); !errors.Is(err, ErrNoServer) {
		t.Fatalf("Default before login: %v, want ErrNoServer", err)
	}
	a := Server{URL: "https://a.example", Token: "ta"}
	b := Server{URL: "https://b.example", Token: "tb"}
	for _, s := range []Server{a, b} {
		if err := load(t, dir, nil).SaveLogin(s); err != nil {
			t.Fatal(err)
		}
	}

	c := load(t, dir, nil)
	if got, err := c.Default(); err != nil || got != b {
		t.Errorf("Default = %v, %v; want the latest login", got, err)
	}
	if got, err := c.Lookup(a.URL); err != nil || got != a {
		t.Errorf("Lookup = %v, %v; want the first login", got, err)
	}
	if _, err := c.Lookup("https://c.example"); !errors.Is(err, ErrNoServer) {
		t.Errorf("Lookup of an unknown server: %v, want ErrNoServer", err)
	}

	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("settings have mode %v, want 0600", info.Mode().Perm())
	}
}

func TestEnvironment(t *testing.T) {
	dir := t.TempDir()
	saved := Server{URL: "https://saved.example", Token: "saved"}
	if err := load(t, dir, nil).SaveLogin(saved); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{EnvServer: "https://CI.example/", EnvToken: "ci"}
	c := load(t, dir, vars)
	if got, err := c.Default(); err != nil || got != (Server{URL: "https://ci.example", Token: "ci"}) {
		t.Errorf("Default = %v, %v; want the environment's server", got, err)
	}
	// The environment's token must not leak to another server.
	if got, err := c.Lookup(saved.URL); err != nil || got != saved {
		t.Errorf("Lookup = %v, %v; want the saved login", got, err)
	}
	if _, err := Load(dir, env(map[string]string{EnvToken: "ci"})); err == nil {
		t.Error("a token without a server was accepted")
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:8080":    "http://localhost:8080",
		"http://localhost:8080/":   "http://localhost:8080",
		"HTTPS://SCM.Example.com":  "https://scm.example.com",
		"https://example.com:443/": "https://example.com",
		"http://example.com:80":    "http://example.com",
		"http://example.com:443":   "http://example.com:443",
		"https://example.com:":     "https://example.com",
		"https://example.com/scm/": "https://example.com/scm",
		"http://[::1]:8080":        "http://[::1]:8080",
		"http://[::1]":             "http://[::1]",
		"localhost:8080":           "",
		"example.com":              "",
		"ftp://example.com":        "",
		"https://":                 "",
		"https://user:pw@host":     "",
		"https://host?x=1":         "",
	} {
		got, err := NormalizeURL(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
