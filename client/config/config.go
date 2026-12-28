// Package config keeps the client's settings: which servers it knows and the
// token for each.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const fileName = "config.json"

// Environment variables that stand in for a login, for CI jobs and agents.
// The token is only ever sent to the server named beside it.
const (
	EnvServer = "SCM_SERVER"
	EnvToken  = "SCM_TOKEN"
)

// ErrNoServer means that no login has been saved for what was asked.
var ErrNoServer = errors.New("not logged in")

// Server is one saved login.
type Server struct {
	URL   string
	Token string
}

type login struct {
	Token string `json:"token"`
}

type file struct {
	Default string           `json:"default,omitempty"`
	Servers map[string]login `json:"servers,omitempty"`
}

// Config is the saved settings, overlaid with the login from the environment.
type Config struct {
	path string
	file file
	env  *Server
}

// DefaultDir is where the settings live unless a caller says otherwise.
func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the settings folder: %w", err)
	}
	return filepath.Join(dir, "scm"), nil
}

// Load reads the settings in dir, which need not exist yet. The getenv
// argument is os.Getenv outside tests.
func Load(dir string, getenv func(string) string) (*Config, error) {
	c := &Config{path: filepath.Join(dir, fileName)}
	b, err := os.ReadFile(c.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read settings: %w", err)
	default:
		if err := json.Unmarshal(b, &c.file); err != nil {
			return nil, fmt.Errorf("read settings in %s: %w", c.path, err)
		}
	}

	server, token := getenv(EnvServer), getenv(EnvToken)
	if server == "" {
		if token != "" {
			return nil, fmt.Errorf("%s is set without %s, so there is no telling which server it is for", EnvToken, EnvServer)
		}
		return c, nil
	}
	u, err := NormalizeURL(server)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvServer, err)
	}
	c.env = &Server{URL: u, Token: token}
	return c, nil
}

// Default returns the server to use outside a checkout: the one in the
// environment, or else the latest login.
func (c *Config) Default() (Server, error) {
	if c.env != nil {
		return *c.env, nil
	}
	if c.file.Default == "" {
		return Server{}, ErrNoServer
	}
	return c.Lookup(c.file.Default)
}

// Lookup returns the login for one server, whose URL must be normalized.
func (c *Config) Lookup(serverURL string) (Server, error) {
	if c.env != nil && c.env.URL == serverURL {
		return *c.env, nil
	}
	l, ok := c.file.Servers[serverURL]
	if !ok {
		return Server{}, fmt.Errorf("%w to %s", ErrNoServer, serverURL)
	}
	return Server{URL: serverURL, Token: l.Token}, nil
}

// SaveLogin stores a login and makes its server the default.
func (c *Config) SaveLogin(s Server) error {
	if c.file.Servers == nil {
		c.file.Servers = make(map[string]login)
	}
	c.file.Servers[s.URL] = login{Token: s.Token}
	c.file.Default = s.URL
	if err := c.write(); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}

// write replaces the file in one step. Only the user may read it, because it
// holds tokens.
func (c *Config) write() (err error) {
	b, err := json.MarshalIndent(c.file, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, fileName+".*") // created with mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), c.path)
}

// NormalizeURL checks a server address and gives it one spelling, so that a
// login is found again however the address was typed.
func NormalizeURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid server address: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid server address %q: want something like https://scm.example.com", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid server address: it must not hold a user name, a query or a fragment")
	}
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); port == "" || u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443" {
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}
