package cli

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/behinddwalls/scm/client/config"
	"github.com/behinddwalls/scm/client/remote"
	"github.com/behinddwalls/scm/client/worktree"
)

// config loads the saved logins.
func (a *App) config() (*config.Config, error) {
	return config.Load(a.ConfigDir, a.Getenv)
}

func (a *App) connect(s config.Server) *remote.Client {
	httpClient := a.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return remote.New(httpClient, s.URL, s.Token)
}

// defaultServer connects to the server for work outside a checkout.
func (a *App) defaultServer() (config.Server, *remote.Client, error) {
	cfg, err := a.config()
	if err != nil {
		return config.Server{}, nil, err
	}
	s, err := cfg.Default()
	if err != nil {
		return config.Server{}, nil, err
	}
	return s, a.connect(s), nil
}

// serverOf connects to the server that a checkout came from.
func (a *App) serverOf(c worktree.Checkout) (*remote.Client, error) {
	cfg, err := a.config()
	if err != nil {
		return nil, err
	}
	s, err := cfg.Lookup(c.Server)
	if err != nil {
		return nil, err
	}
	return a.connect(s), nil
}

// path resolves a file name that the user typed.
func (a *App) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(a.Dir, name)
}

// ignorePatterns returns the user's own patterns, for files that no checkout
// should pick up, such as those of an editor.
func (a *App) ignorePatterns() ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(a.ConfigDir, "ignore"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// defaultRef is the line of history that commands use unless told otherwise.
const defaultRef = "main"
