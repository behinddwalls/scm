package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/behinddwalls/scm/client/config"
)

func newLoginCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "login <server>",
		Short: "Save a server address and access token",
		Long: `Save a server address and access token.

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
			token, err := app.readToken()
			if err != nil {
				return err
			}
			if err := cfg.SaveLogin(config.Server{URL: serverURL, Token: token}); err != nil {
				return err
			}
			fmt.Fprintf(app.Err, "Saved the login for %s.\n", serverURL)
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
func (a *App) readToken() (string, error) {
	var b []byte
	var err error
	if f, ok := a.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(a.Err, "Access token: ")
		b, err = term.ReadPassword(int(f.Fd()))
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
