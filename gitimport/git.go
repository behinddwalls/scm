package gitimport

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// gitDir is the folder that holds a repository's git data. Its methods run the
// installed git, which already knows every storage format and access method.
type gitDir string

// gitCommand prepares a git command that ignores settings which would point it
// at another repository or change what the history looks like.
func gitCommand(ctx context.Context, args ...string) *exec.Cmd {
	// Git warns about the empty graft file that is set below.
	args = append([]string{"-c", "advice.graftFileDeprecated=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE":
			return true
		}
		return false
	})
	// The installed git may be a script that starts the real one, which then
	// survives a kill and holds the output open.
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)
	return cmd
}

func (g gitDir) command(ctx context.Context, args ...string) *exec.Cmd {
	return gitCommand(ctx, append([]string{"--git-dir=" + string(g)}, args...)...)
}

func (g gitDir) output(ctx context.Context, args ...string) (string, error) {
	return run(g.command(ctx, args...))
}

func (g gitDir) clone(ctx context.Context, url string, opts SourceOptions) error {
	args := []string{"clone", "--bare", "--single-branch", "--no-tags", "--template="}
	if opts.Branch != "" {
		args = append(args, "--branch="+opts.Branch)
	}
	cmd := gitCommand(ctx, append(args, "--", url, string(g))...)
	cmd.Stderr = opts.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git clone: %w", cmp.Or(ctx.Err(), err))
	}
	return nil
}

// run returns what a command prints, without the last line break.
func run(cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", gitError(cmd, &stderr, err)
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}

func gitError(cmd *exec.Cmd, stderr *bytes.Buffer, err error) error {
	text := strings.TrimSpace(stderr.String())
	if text == "" {
		return fmt.Errorf("git failed: %w", err)
	}
	return fmt.Errorf("git failed: %w: %s", err, text)
}

// process is a git command that is read, and perhaps written to, while it runs.
type process struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	ctx    context.Context
	stdin  *bufio.Writer // nil if the process was started with its input
	stdout *bufio.Reader
	stderr bytes.Buffer
	pipes  []io.Closer // our ends of stdin and stdout
	wait   func() error
}

// start runs a git command. With a nil input, the caller writes to stdin. The
// caller must close the process, which also stops it if it is still running.
func (g gitDir) start(ctx context.Context, input io.Reader, args ...string) (*process, error) {
	ctx, cancel := context.WithCancel(ctx)
	p := &process{cmd: g.command(ctx, args...), cancel: cancel, ctx: ctx}
	p.wait = sync.OnceValue(p.cmd.Wait)
	p.cmd.Stderr = &p.stderr
	p.cmd.Stdin = input
	if input == nil {
		stdin, err := p.cmd.StdinPipe()
		if err != nil {
			cancel()
			return nil, err
		}
		p.stdin = bufio.NewWriter(stdin)
		p.pipes = append(p.pipes, stdin)
	}
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	p.stdout = bufio.NewReaderSize(stdout, 64<<10)
	p.pipes = append(p.pipes, stdout)
	if err := p.cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("git failed: %w", err)
	}
	return p, nil
}

func (p *process) close() {
	// Git stops by itself once its pipes are closed.
	for _, c := range p.pipes {
		c.Close()
	}
	p.cancel()
	p.wait() // the exit status of a process that was stopped says nothing
}

// ended explains why the output stopped before the caller had what it needed.
func (p *process) ended(err error) error {
	if ctxErr := p.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, syscall.EPIPE) {
		return fmt.Errorf("reading from git: %w", err)
	}
	return gitError(p.cmd, &p.stderr, cmp.Or(p.wait(), io.ErrUnexpectedEOF))
}

// field reads up to the next zero byte, and leaves that byte out.
func (p *process) field() (string, error) {
	s, err := p.stdout.ReadString(0)
	if err != nil {
		return "", p.ended(err)
	}
	return s[:len(s)-1], nil
}
