package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestComplete(t *testing.T) {
	const (
		token = `SCM_ADMIN_TOKEN=[0-9a-f]{64}\n`
		port  = `SCM_PORT=2[0-9]{4}\n`
	)
	for _, test := range []struct{ name, old, want string }{
		{"empty", "", token + port},
		{"both are there", "SCM_ADMIN_TOKEN=mine\nSCM_PORT=8080\n", `SCM_ADMIN_TOKEN=mine\nSCM_PORT=8080\n`},
		{"both are there, without a last line end", "SCM_PORT=8080\nSCM_ADMIN_TOKEN=mine", `SCM_PORT=8080\nSCM_ADMIN_TOKEN=mine`},
		{"only a token", "SCM_ADMIN_TOKEN=mine\n", `SCM_ADMIN_TOKEN=mine\n` + port},
		{"only a port, without a last line end", "SCM_PORT=8080", `SCM_PORT=8080\n` + token},
		{"other settings", "# SCM_PORT=1\nMY_SCM_PORT=2\n", `# SCM_PORT=1\nMY_SCM_PORT=2\n` + token + port},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(test.old), 0o600); err != nil {
				t.Fatal(err)
			}
			first := completed(t, path)
			if !regexp.MustCompile(`^` + test.want + `$`).MatchString(first) {
				t.Errorf("got %q, want a match for %q", first, test.want)
			}
			if second := completed(t, path); second != first {
				t.Errorf("a second start changed %q to %q", first, second)
			}
		})
	}
}

func TestCompleteMakesAPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	completed(t, path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the file has mode %v, want 0600", info.Mode())
	}
}

func completed(t *testing.T, path string) string {
	t.Helper()
	if err := complete(path); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
