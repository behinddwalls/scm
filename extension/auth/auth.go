// Package auth defines the contract for deciding who a caller is and what they
// may do.
//
// To add another way of signing in, implement Provider in a package of your
// own. Implementations expose a New function and are chosen in the server's
// main package. There is no registry.
package auth

import (
	"context"
	"errors"
)

// ErrUnauthenticated means that a token is missing, unknown or expired.
var ErrUnauthenticated = errors.New("the access token is missing or not valid")

// Identity is who a caller is. The name and email are recorded in the
// changesets they create.
type Identity struct {
	// ID never changes and is never given to someone else. Only the Provider
	// that made it knows what it means.
	ID    string
	Name  string
	Email string
}

// Access is what a caller may do in a repository. Each level includes the ones
// before it.
type Access int

const (
	None   Access = iota
	Read          // read everything
	Write         // also upload, create changesets, and create and move refs
	Import        // also import git history, which sets names and dates freely
)

// Provider decides who callers are and what they may do. It must be safe for
// concurrent use. The server asks on every request, so an implementation that
// calls another service should remember its answers for a while.
//
// An error other than ErrUnauthenticated means that the Provider could not
// decide. The server then refuses the request and tells the caller to try
// again.
type Provider interface {
	// Authenticate returns who a token belongs to, or ErrUnauthenticated.
	Authenticate(ctx context.Context, token string) (Identity, error)
	// Access returns what a caller may do in a repository, which need not
	// exist.
	Access(ctx context.Context, caller Identity, repo string) (Access, error)
}
