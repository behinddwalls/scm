package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/behinddwalls/scm/cli/command"
)

// newTerminal returns both ends of a pseudo-terminal: what a person types into,
// and what a program reads.
func newTerminal(t *testing.T) (person, program *os.File) {
	t.Helper()
	open := func(name string) *os.File {
		f, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	person = open("/dev/ptmx")
	if err := unix.IoctlSetPointerInt(int(person.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(person.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return person, open(fmt.Sprintf("/dev/pts/%d", n))
}

func echoes(t *testing.T, terminal *os.File) bool {
	t.Helper()
	settings, err := unix.IoctlGetTermios(int(terminal.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return settings.Lflag&unix.ECHO != 0
}

// waiting returns how many typed characters the next program would read.
func waiting(t *testing.T, terminal *os.File) int {
	t.Helper()
	// Unfinished lines don't count while the terminal collects whole lines.
	settings, err := unix.IoctlGetTermios(int(terminal.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	settings.Lflag &^= unix.ICANON
	if err := unix.IoctlSetTermios(int(terminal.Fd()), unix.TCSETS, settings); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(terminal.Fd()), unix.TIOCINQ)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLoginOnATerminal(t *testing.T) {
	_, url := startServer(t)
	app := newTestApp(t)

	run := func(ctx context.Context, program *os.File) result {
		var out, errOut bytes.Buffer
		code := command.Run(ctx, &command.App{
			In:        program,
			Out:       &out,
			Err:       &errOut,
			Dir:       t.TempDir(),
			ConfigDir: app.configDir,
			Getenv:    func(string) string { return "" },
		}, []string{"login", url})
		return result{code: code, out: out.String(), err: errOut.String()}
	}
	// login starts the command, and returns once it hides what is typed.
	login := func(ctx context.Context) (person, program *os.File, done <-chan result) {
		person, program = newTerminal(t)
		ended := make(chan result, 1)
		go func() { ended <- run(ctx, program) }()
		for deadline := time.Now().Add(10 * time.Second); echoes(t, program); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the terminal still shows what is typed")
			}
		}
		return person, program, ended
	}
	wait := func(done <-chan result) result {
		select {
		case got := <-done:
			return got
		case <-time.After(10 * time.Second):
			t.Fatal("the command did not end")
			return result{}
		}
	}

	person, program, done := login(t.Context())
	if _, err := person.WriteString("secret\n"); err != nil {
		t.Fatal(err)
	}
	if got := wait(done); got.code != command.ExitOK || !strings.Contains(got.out, "as Ada") {
		t.Fatalf("login: %+v", got)
	}
	if !echoes(t, program) {
		t.Error("after a login the terminal does not show what is typed")
	}
	saved, err := app.config(t).Default()
	if err != nil {
		t.Fatal(err)
	}

	ctx, interrupt := context.WithCancel(t.Context())
	person, program, done = login(ctx)
	if _, err := person.WriteString("half a tok"); err != nil {
		t.Fatal(err)
	}
	interrupt()
	if got := wait(done); got.code != command.ExitError || !strings.HasSuffix(got.err, "\nscm: stopped\n") {
		t.Errorf("interrupted login: %+v", got)
	}
	if !echoes(t, program) {
		t.Error("after an interrupt the terminal does not show what is typed")
	}
	if n := waiting(t, program); n != 0 {
		t.Errorf("the next program would get %d characters of the token", n)
	}
	if s, err := app.config(t).Default(); err != nil || s != saved {
		t.Errorf("after an interrupt the settings hold %v, %v; want %v", s, err, saved)
	}

	// The interrupt can also come before the prompt.
	_, program = newTerminal(t)
	if got := run(ctx, program); got.code != command.ExitError || !strings.HasSuffix(got.err, "\nscm: stopped\n") {
		t.Errorf("login after an interrupt: %+v", got)
	}
	if !echoes(t, program) {
		t.Error("after an early interrupt the terminal does not show what is typed")
	}
}
