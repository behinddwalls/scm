// Package auth decides who a caller is and what they may do, from a fixed list of
// access tokens. Changing the list takes a restart. It suits one team, or a trial.
//
// To let people sign in the way your company does, change this package. The handler
// needs only the two methods of Tokens. It asks on every call, so if you ask another
// service, remember its answers for a while.
package auth

import "errors"

// ErrUnauthenticated means that a token is missing, unknown or expired.
var ErrUnauthenticated = errors.New("the access token is missing or not valid")

// Identity is who a caller is. The name and email are recorded in the
// changesets they create.
type Identity struct {
	// ID never changes and is never given to someone else. Only this package knows
	// what it means.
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
