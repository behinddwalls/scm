// Package e2e runs the released parts together: the server's container image
// and the scm program, as someone would use them. It needs Docker, so Bazel
// runs it only when it is named:
//
//	./bazel test //test/e2e:e2e_test
package e2e

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/behinddwalls/scm/internal/testtools"
	"github.com/behinddwalls/scm/internal/testtools/testgit"
)

const token = "e2e-token"

// Where Bazel put what is tested. BUILD.bazel sets these.
var composeFile, composePath, loadPath, scmPath string

// find returns one of those files. This test only works with Bazel, and
// "go test" skips it.
func find(t *testing.T, path string) string {
	t.Helper()
	file := testtools.Find(t, path)
	if file == "" {
		t.Skip("run this test with ./bazel test")
	}
	return file
}

// loadImage gives the server's image to Docker.
func loadImage(t *testing.T) { command(t, find(t, loadPath)) }

// TestSingleContainer runs the server alone, with SQLite and local disk.
func TestSingleContainer(t *testing.T) {
	loadImage(t)
	name := "scm-e2e-single"
	port := freePort(t)
	remove := func() {
		exec.Command("docker", "rm", "-f", name).Run()
		exec.Command("docker", "volume", "rm", "-f", name).Run()
	}
	remove() // what an interrupted run left behind
	t.Cleanup(remove)

	command(t, "docker", "run", "-d", "--name", name, "-p", "127.0.0.1:"+port+":8080",
		"-v", name+":/data", "-e", "SCM_ADMIN_TOKEN="+token, "scm-server")
	use(t, port, func() { command(t, "docker", "restart", name) })

	// Docker kills a server that takes too long to stop, and then the code is
	// 137.
	command(t, "docker", "stop", name)
	code, err := exec.Command("docker", "inspect", "-f", "{{.State.ExitCode}}", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(code)); got != "0" {
		t.Errorf("the server stopped with exit code %s, want 0", got)
	}
}

// TestCompose runs the server with Postgres and an S3-compatible store.
func TestCompose(t *testing.T) {
	loadImage(t)
	bin := find(t, composePath)
	file := find(t, composeFile)
	port := freePort(t)
	t.Setenv("SCM_ADMIN_TOKEN", token)
	t.Setenv("SCM_PORT", port)
	t.Setenv("SCM_POSTGRES_PORT", freePort(t))
	t.Setenv("SCM_S3_PORT", freePort(t))
	compose := func(args ...string) []string {
		return append([]string{"-f", file, "-p", "scm-e2e", "--profile", "server"}, args...)
	}
	remove := func() { exec.Command(bin, compose("down", "-v")...).Run() }
	remove()
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command(bin, compose("logs", "--no-color", "--tail", "100")...).CombinedOutput()
			t.Logf("%s", logs)
		}
		remove()
	})

	command(t, bin, compose("up", "-d", "--wait", "--wait-timeout", "120")...)
	use(t, port, func() { command(t, bin, compose("restart")...) })
}

// use does what people do with a server, which restarts part of the way.
func use(t *testing.T, port string, restart func()) {
	waitReady(t, port)
	server := "http://127.0.0.1:" + port
	testgit.Use(t)
	bin := find(t, scmPath)
	ada, ben := newUser(t, bin, server), newUser(t, bin, server)

	share(ada, ben, func() {
		restart()
		waitReady(t, port)
	})
	importFromGit(ada, ben)
}

// share has two people work in one repository.
func share(ada, ben *user, restart func()) {
	ada.scm("", "checkout", "--create", "project")
	ada.write("project/README.md", "hello\n")
	ada.write("project/src/main.go", "package main\n")
	ada.scm("project", "commit", "-m", "Start the project")
	ada.scm("project", "land")

	restart()

	ben.scm("", "checkout", "project")
	ben.expect("project/README.md", "hello\n")
	ben.expect("project/src/main.go", "package main\n")

	// Edits to different files both land, whoever is first.
	ada.write("project/README.md", "hello from Ada\n")
	ada.scm("project", "commit", "-m", "Greet from Ada")
	ben.write("project/src/main.go", "package main // Ben\n")
	ben.scm("project", "commit", "-m", "Sign as Ben")
	ben.scm("project", "land")
	ada.scm("project", "land")

	ada.scm("", "checkout", "project", "latest")
	ada.expect("latest/README.md", "hello from Ada\n")
	ada.expect("latest/src/main.go", "package main // Ben\n")

	// Edits to the same file don't. Main keeps the one that landed first.
	ada.write("latest/README.md", "Ada again\n")
	ada.scm("latest", "commit", "-m", "Greet again")
	ben.write("project/README.md", "hello from Ben\n")
	ben.scm("project", "commit", "-m", "Greet from Ben")
	ada.scm("latest", "land")
	if out := ben.scmFails("project", "land"); !strings.Contains(out, "README.md") {
		ben.t.Errorf("the conflict doesn't name README.md:\n%s", out)
	}
	ben.scm("", "checkout", "project", "latest")
	ben.expect("latest/README.md", "Ada again\n")
}

// importFromGit copies a git repository in, and later its new commits.
func importFromGit(ada, ben *user) {
	ada.write("legacy/docs/guide.md", "one\n")
	ada.write("legacy/run.sh", "#!/bin/sh\n")
	ada.git("init", "--quiet", "--initial-branch=main")
	ada.git("add", ".")
	ada.git("commit", "--quiet", "--message=First")
	ada.scm("", "import", "legacy")

	ben.scm("", "checkout", "legacy")
	ben.expect("legacy/docs/guide.md", "one\n")
	ben.expect("legacy/run.sh", "#!/bin/sh\n")

	ada.write("legacy/docs/guide.md", "two\n")
	ada.git("commit", "--quiet", "--all", "--message=Second")
	ada.scm("", "import", "legacy")

	ben.scm("", "checkout", "legacy", "legacy-again")
	ben.expect("legacy-again/docs/guide.md", "two\n")
}

// user is someone with a machine of their own.
type user struct {
	t        *testing.T
	bin, dir string
	env      []string
}

func newUser(t *testing.T, bin, server string) *user {
	u := &user{t: t, bin: bin, dir: t.TempDir()}
	home := t.TempDir()
	// Without a server from the environment, which could be a real one.
	u.env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "SCM_SERVER=", "SCM_TOKEN=")
	login := exec.Command(bin, "login", server)
	login.Env = u.env
	login.Stdin = strings.NewReader(token)
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("scm login: %v\n%s", err, out)
	}
	return u
}

func (u *user) run(dir string, args []string) (string, error) {
	cmd := exec.Command(u.bin, args...)
	cmd.Dir = filepath.Join(u.dir, dir)
	cmd.Env = u.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (u *user) scm(dir string, args ...string) {
	u.t.Helper()
	if out, err := u.run(dir, args); err != nil {
		u.t.Fatalf("scm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// scmFails expects the command to fail, and returns what it printed.
func (u *user) scmFails(dir string, args ...string) string {
	u.t.Helper()
	out, err := u.run(dir, args)
	if err == nil {
		u.t.Fatalf("scm %s succeeded:\n%s", strings.Join(args, " "), out)
	}
	return out
}

// git runs git in the folder "legacy", whatever the machine's own settings are.
func (u *user) git(args ...string) {
	u.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", filepath.Join(u.dir, "legacy"),
		"-c", "user.name=Ada", "-c", "user.email=ada@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		u.t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
}

func (u *user) write(name, content string) {
	u.t.Helper()
	path := filepath.Join(u.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		u.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		u.t.Fatal(err)
	}
}

func (u *user) expect(name, want string) {
	u.t.Helper()
	got, err := os.ReadFile(filepath.Join(u.dir, name))
	if err != nil {
		u.t.Fatal(err)
	}
	if string(got) != want {
		u.t.Errorf("%s is %q, want %q", name, got, want)
	}
}

func command(t *testing.T, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
}

// freePort picks a port up front, because the address must stay the same when
// a container restarts.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
}

func waitReady(t *testing.T, port string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		resp, err := http.Get("http://127.0.0.1:" + port + "/readyz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			err = fmt.Errorf("status %s", resp.Status)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server is not ready: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
