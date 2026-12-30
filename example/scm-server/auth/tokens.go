package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// AllRepos in Token.Repos stands for every repository.
const AllRepos = "*"

// Token describes one access token. It holds the token's hash, so that a leaked
// list lets nobody in.
type Token struct {
	SHA256 string // the hash of the token, in lower-case hex
	Name   string
	Email  string
	Access Access
	Repos  []string // repository names, or AllRepos
}

// Hash returns the value of Token.SHA256 for a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Tokens is a list of access tokens. It is safe for concurrent use.
type Tokens struct{ byHash map[string]Token }

// New returns Tokens that knows the given ones.
func New(tokens []Token) (*Tokens, error) {
	ts := &Tokens{byHash: map[string]Token{}}
	for i, t := range tokens {
		if b, err := hex.DecodeString(t.SHA256); err != nil || len(b) != sha256.Size || hex.EncodeToString(b) != t.SHA256 {
			return nil, fmt.Errorf("access token %d: the hash is not 64 lower-case hex digits", i+1)
		}
		if t.SHA256 == Hash("") {
			return nil, fmt.Errorf("access token %d is empty", i+1)
		}
		if _, ok := ts.byHash[t.SHA256]; ok {
			return nil, fmt.Errorf("access token %d is listed twice", i+1)
		}
		if t.Name == "" {
			return nil, fmt.Errorf("access token %d has no name", i+1)
		}
		ts.byHash[t.SHA256] = t
	}
	return ts, nil
}

// Authenticate looks the token up by its hash. How long that takes says
// nothing useful about the tokens in the list.
func (ts *Tokens) Authenticate(_ context.Context, token string) (Identity, error) {
	t, ok := ts.byHash[Hash(token)]
	if !ok {
		return Identity{}, ErrUnauthenticated
	}
	return Identity{ID: t.SHA256, Name: t.Name, Email: t.Email}, nil
}

// Access returns what a caller may do in a repository, which need not exist.
func (ts *Tokens) Access(_ context.Context, caller Identity, repo string) (Access, error) {
	t, ok := ts.byHash[caller.ID]
	if !ok || !slices.Contains(t.Repos, repo) && !slices.Contains(t.Repos, AllRepos) {
		return None, nil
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
	levels := map[string]Access{"read": Read, "write": Write, "import": Import}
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
