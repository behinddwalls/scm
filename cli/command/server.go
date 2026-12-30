package command

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/config"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/cli/core/worktree"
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

// ignoreFile is where the user's own patterns are, for files that no checkout
// should pick up, such as those of an editor. It need not exist.
func (a *App) ignoreFile() string { return filepath.Join(a.ConfigDir, "ignore") }

// ignorePatterns returns what is in the ignoreFile.
func (a *App) ignorePatterns() ([]byte, error) {
	b, err := os.ReadFile(a.ignoreFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// defaultRef is the line of history that commands use unless told otherwise.
const defaultRef = "main"

// source is a revision to read from.
type source struct {
	client   *remote.Client
	repo     string
	revision string
	checkout *worktree.Checkout // nil if the repository was named by a flag
}

// addRepoFlag is for commands that work with or without a checkout.
func addRepoFlag(cmd *cobra.Command, repo *string) {
	cmd.Flags().StringVarP(repo, "repo", "R", "", "read this repository, so that no checkout is needed")
}

// source finds what to read. Without a repository it is the checkout's, and
// without a revision it is the checkout's base, or else the default ref.
func (a *App) source(repo, revision string) (source, error) {
	if repo != "" {
		_, client, err := a.defaultServer()
		if err != nil {
			return source{}, err
		}
		if revision == "" {
			revision = defaultRef
		}
		return source{client: client, repo: repo, revision: revision}, nil
	}
	c, err := worktree.Find(a.Dir)
	if errors.Is(err, worktree.ErrNotFound) {
		return source{}, usagef("%w: go to one, or name a repository with --repo", err)
	}
	if err != nil {
		return source{}, err
	}
	client, err := a.serverOf(c)
	if err != nil {
		return source{}, err
	}
	if revision == "" {
		if c.Base.IsZero() {
			return source{}, errors.New("this repository has no changesets yet")
		}
		revision = c.Base.String()
	}
	return source{client: client, repo: c.Repo, revision: revision, checkout: &c}, nil
}

// pathIn turns the name of a file that the user typed into its path in the
// source's repository. In a checkout, the name is relative to the current
// folder. Otherwise it already is that path.
func (a *App) pathIn(s source, name string) (string, error) {
	if s.checkout == nil {
		return name, nil
	}
	path, err := s.checkout.Rel(a.path(name))
	if err != nil {
		return "", usageError{err}
	}
	return path, nil
}
