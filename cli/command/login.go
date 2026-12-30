package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/behinddwalls/scm/cli/core/config"
)

func newLoginCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "login <server>",
		Short: "Connect to a server",
		Long: `Connect to a server, and save its address and your access token.

The token is asked for, or read from standard input when that is not a
terminal. It is never taken as an argument, because other programs on the
machine can see those.

In CI, set SCM_SERVER and SCM_TOKEN instead of logging in.`,
		Example: `  scm login http://localhost:8080
  scm login https://scm.example.com < token.txt`,
		Args: args(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			serverURL, err := config.NormalizeURL(args[0])
			if err != nil {
				return usageError{err}
			}
			cfg, err := app.config()
			if err != nil {
				return err
			}
			if !isPrivate(serverURL) {
				fmt.Fprintln(app.Err, "Warning: this address uses plain http, so anyone on the network can read your token and files.")
			}
			token, err := app.readToken(cmd.Context())
			if err != nil {
				return err
			}
			server := config.Server{URL: serverURL, Token: token}
			info, err := app.connect(server).GetInfo(cmd.Context())
			if err != nil {
				return err
			}
			if err := cfg.SaveLogin(server); err != nil {
				return err
			}
			fmt.Fprintf(app.Out, "Logged in to %s as %s.\n", serverURL, person(info.UserName, info.UserEmail))
			return nil
		},
	}
}

// isPrivate reports whether traffic to a server is encrypted or never leaves
// this machine.
func isPrivate(serverURL string) bool {
	u, err := url.Parse(serverURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || host == "localhost" || net.ParseIP(host).IsLoopback()
}

const maxTokenLen = 64 << 10

// readToken asks for a token without showing it, or reads it from a pipe.
func (a *App) readToken(ctx context.Context) (string, error) {
	var b []byte
	var err error
	if f, ok := a.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(a.Err, "Access token: ")
		b, err = readHidden(ctx, int(f.Fd()))
		fmt.Fprintln(a.Err)
	} else {
		b, err = io.ReadAll(io.LimitReader(a.In, maxTokenLen+1))
	}
	if err != nil {
		return "", fmt.Errorf("read the token: %w", err)
	}
	token := strings.TrimSpace(string(b))
	switch {
	case token == "":
		return "", errors.New("no token given")
	case len(token) > maxTokenLen:
		return "", errors.New("the token is too long")
	case strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }):
		// It is sent in an HTTP header, which allows nothing else.
		return "", errors.New("the token contains a space or an unusual character")
	}
	return token, nil
}

// readHidden reads a line from a terminal without showing it, until ctx ends.
// The terminal then shows again what people type.
func readHidden(ctx context.Context, terminal int) ([]byte, error) {
	before, err := term.GetState(terminal)
	if err != nil {
		return nil, err
	}
	type line struct {
		text []byte
		err  error
	}
	read := make(chan line, 1)
	go func() {
		text, err := term.ReadPassword(terminal)
		read <- line{text, err}
	}()
	select {
	case l := <-read:
		return l.text, l.err
	case <-ctx.Done():
		// Nothing can interrupt ReadPassword, so it is left behind. It may not
		// have begun to hide yet, and must not do so after Restore.
		for range 100 {
			if now, err := term.GetState(terminal); err != nil || *now != *before {
				break
			}
			time.Sleep(time.Millisecond)
		}
		// Otherwise the next program, such as a shell, gets the half-typed line.
		dropInput(terminal)
		return nil, errors.Join(ctx.Err(), term.Restore(terminal, before))
	}
}
