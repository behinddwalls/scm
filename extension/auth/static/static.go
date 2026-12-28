// Package static authenticates callers against a fixed list of access tokens.
// Changing the list takes a restart. It suits one team, or a trial.
package static

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/behinddwalls/scm/extension/auth"
)

// AllRepos in Token.Repos stands for every repository.
const AllRepos = "*"

// Token describes one access token. It holds the token's hash, so that a leaked
// list lets nobody in.
type Token struct {
	SHA256 string // the hash of the token, in lower-case hex
	Name   string
	Email  string
	Access auth.Access
	Repos  []string // repository names, or AllRepos
}

// Hash returns the value of Token.SHA256 for a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type provider struct{ tokens map[string]Token }

// New returns a Provider that knows the given tokens.
func New(tokens []Token) (auth.Provider, error) {
	p := &provider{tokens: map[string]Token{}}
	for i, t := range tokens {
		if b, err := hex.DecodeString(t.SHA256); err != nil || len(b) != sha256.Size || hex.EncodeToString(b) != t.SHA256 {
			return nil, fmt.Errorf("access token %d: the hash is not 64 lower-case hex digits", i+1)
		}
		if t.SHA256 == Hash("") {
			return nil, fmt.Errorf("access token %d is empty", i+1)
		}
		if _, ok := p.tokens[t.SHA256]; ok {
			return nil, fmt.Errorf("access token %d is listed twice", i+1)
		}
		if t.Name == "" {
			return nil, fmt.Errorf("access token %d has no name", i+1)
		}
		p.tokens[t.SHA256] = t
	}
	return p, nil
}

// Authenticate looks the token up by its hash. How long that takes says
// nothing useful about the tokens in the list.
func (p *provider) Authenticate(_ context.Context, token string) (auth.Identity, error) {
	t, ok := p.tokens[Hash(token)]
	if !ok {
		return auth.Identity{}, auth.ErrUnauthenticated
	}
	return auth.Identity{ID: t.SHA256, Name: t.Name, Email: t.Email}, nil
}

func (p *provider) Access(_ context.Context, caller auth.Identity, repo string) (auth.Access, error) {
	t, ok := p.tokens[caller.ID]
	if !ok || !slices.Contains(t.Repos, repo) && !slices.Contains(t.Repos, AllRepos) {
		return auth.None, nil
	}
	return t.Access, nil
}

// ReadTokens reads a list of tokens as JSON:
//
//	[{"sha256": "9f86d0...", "name": "Ada", "email": "ada@example.com",
//	  "access": "write", "repos": ["*"]}]
//
// access is "read", "write" or "import".
func ReadTokens(r io.Reader) ([]Token, error) {
	var list []struct {
		SHA256 string   `json:"sha256"`
		Name   string   `json:"name"`
		Email  string   `json:"email"`
		Access string   `json:"access"`
		Repos  []string `json:"repos"`
	}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields() // a misspelt field must not pass unnoticed
	if err := d.Decode(&list); err != nil {
		return nil, fmt.Errorf("read access tokens: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("read access tokens: there is more after the list")
	}
	levels := map[string]auth.Access{"read": auth.Read, "write": auth.Write, "import": auth.Import}
	tokens := make([]Token, len(list))
	for i, t := range list {
		access, ok := levels[t.Access]
		if !ok {
			return nil, fmt.Errorf("access token %d has access %q, not read, write or import", i+1, t.Access)
		}
		tokens[i] = Token{SHA256: t.SHA256, Name: t.Name, Email: t.Email, Access: access, Repos: t.Repos}
	}
	return tokens, nil
}
