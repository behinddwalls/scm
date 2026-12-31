// Command try makes a first change on the server at the given address, which "make start"
// started, and then opens a shell where scm works, to go on by hand.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bazelbuild/rules_go/go/runfiles"
	"golang.org/x/term"
)

// Where Bazel put the client. BUILD.bazel sets it.
var scmPath string

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" || len(os.Args) != 2 || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, `usage: ./tools/bazel run //tools/try -- <address of the server>, or "make try"`)
		os.Exit(2)
	}
	if err := try(root, os.Args[1]); err != nil {
		fmt.Fprintf(os.Stderr, "try: %v\n", err)
		os.Exit(1)
	}
}

func try(root, server string) error {
	token := os.Getenv("SCM_ADMIN_TOKEN")
	if token == "" {
		var err error
		if token, err = savedToken(filepath.Join(root, ".env")); err != nil {
			return err
		}
	}
	scm, err := runfiles.Rlocation(scmPath)
	if err != nil {
		return err
	}
	// It stays, because the checkout in it may have work that isn't on the server.
	dir, err := os.MkdirTemp("", "scm-try-")
	if err != nil {
		return err
	}
	// A copy, so that a build doesn't change the client that the shell uses.
	bin := filepath.Join(dir, "bin")
	if err := copyProgram(scm, filepath.Join(bin, "scm")); err != nil {
		return err
	}
	for name, value := range map[string]string{
		"PATH":       bin + string(filepath.ListSeparator) + os.Getenv("PATH"),
		"SCM_SERVER": server,
		"SCM_TOKEN":  token,
	} {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}

	// A name of its own, so that this can run again on the same server.
	repo := time.Now().Format("try-20060102-150405")
	if err := firstChange(os.Stdout, dir, repo); err != nil {
		return err
	}
	fmt.Printf("\n%q is on %s now.\n", repo, server)

	// Without a terminal, there is nobody to go on.
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return nil
	}
	fmt.Print(`This shell is in its checkout. Edit a file, and try "scm diff",
"scm commit -m <message>" and "scm land". "scm --help" lists the rest.
Type "exit" to leave. The server keeps running until "make stop".

`)
	return openShell(filepath.Join(dir, repo))
}

// savedToken returns the token that "make start" keeps in .env.
func savedToken(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := ""
	for line := range strings.Lines(string(content)) {
		if value, ok := strings.CutPrefix(line, "SCM_ADMIN_TOKEN="); ok {
			token = unquote(strings.TrimSpace(value))
		}
	}
	if token == "" {
		return "", fmt.Errorf("%s has no SCM_ADMIN_TOKEN, which \"make start\" adds", path)
	}
	return token, nil
}

// unquote reads a value that someone may have written by hand, with quotes around it or a
// comment behind it. Compose, which gives the token to the server, leaves both out.
func unquote(value string) string {
	for _, quote := range []string{`"`, `'`} {
		if rest, ok := strings.CutPrefix(value, quote); ok {
			value, _, _ = strings.Cut(rest, quote)
			return value
		}
	}
	value, _, _ = strings.Cut(value, " #")
	return strings.TrimSpace(value)
}

func copyProgram(from, to string) error {
	content, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.WriteFile(to, content, 0o755)
}

// firstChange makes a repository, checks it out in dir, and lands a file. It shows each
// command as someone would type it, and what it prints.
func firstChange(out io.Writer, dir, repo string) error {
	checkout := filepath.Join(dir, repo)
	if err := scm(out, dir, "checkout", "--create", repo); err != nil {
		return err
	}
	fmt.Fprintf(out, "\n$ cd %s\n\n$ echo hello > README\n", repo)
	if err := os.WriteFile(filepath.Join(checkout, "README"), []byte("hello\n"), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"status"},
		{"commit", "-m", "Say hello"},
		{"land"},
		{"log"},
	} {
		if err := scm(out, checkout, args...); err != nil {
			return err
		}
	}
	return nil
}

func scm(out io.Writer, dir string, args ...string) error {
	shown := []string{"scm"}
	for _, arg := range args {
		if strings.Contains(arg, " ") {
			arg = `"` + arg + `"`
		}
		shown = append(shown, arg)
	}
	fmt.Fprintf(out, "\n$ %s\n", strings.Join(shown, " "))
	cmd := exec.Command("scm", args...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("scm %s: %w", args[0], err)
	}
	return nil
}

func openShell(dir string) error {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "bash"
	}
	// Ctrl-C is for the shell and what runs in it. If this program ignored the signals
	// instead of receiving them, the shell would ignore them too.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGQUIT)
	defer signal.Stop(signals)

	cmd := exec.Command(shell)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	// A shell ends with the result of its last command, which may well have failed.
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return nil
	}
	return err
}
