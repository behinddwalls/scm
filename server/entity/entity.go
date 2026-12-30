// Package entity has what the controllers take and return, and their errors.
// Blobs, trees and changesets themselves are in platform/base/object.
package entity

import (
	"strings"

	"github.com/behinddwalls/scm/platform/base/object"
)

const (
	// MainRef is the ref that holds a repository's trunk.
	MainRef = "main"
	// ImportPrefix starts the names of refs that mirror git branches. Only
	// importing makes and moves them.
	ImportPrefix = "git/"

	// GitCommitLabel holds the git commit that a changeset was imported from. Only
	// importing sets it, so it also shows that a changeset came from git.
	GitCommitLabel = "git-commit"
	// RebasedFromLabel holds the changeset that a rebased one was made from. Only
	// landing sets it, so it also shows which changesets have landed as a copy.
	RebasedFromLabel = "rebased-from"
)

// Person is who a request is made by. The controllers record it as it is given.
type Person struct {
	Name  string
	Email string
}

// Ref is a name that points at a changeset.
type Ref struct {
	Name string
	// Version goes up each time the ref moves and is never reused.
	Version   int64
	Changeset object.ID
}

// Changeset is a stored changeset.
type Changeset struct {
	ID object.ID
	object.Changeset
}

// Tree is a stored directory.
type Tree struct {
	ID object.ID
	object.Tree
}

// CreateChangesetRequest describes a changeset to create.
type CreateChangesetRequest struct {
	Repo    string
	By      Person
	Base    object.ID // zero for a repository's first changeset
	Changes []object.Change
	Message string
	Labels  map[string]string
}

// HistoryRequest asks for one page of history, newest first.
type HistoryRequest struct {
	Repo string
	// Revision is a changeset ID or the name of a ref.
	Revision string
	// From is where the page before said to continue. If it is set, Revision is
	// not used, so it does not matter where a ref has moved since.
	From object.ID
	// PageSize is at most 1,000. Zero means 100.
	PageSize int
}

// ListRefsRequest asks for one page of refs, sorted by name.
type ListRefsRequest struct {
	Repo   string
	Prefix string
	// After is where the page before said to continue.
	After string
	// PageSize is at most 1,000. Zero means 100.
	PageSize int
}

// CreateRefRequest asks for a ref that points at an existing changeset.
type CreateRefRequest struct {
	Repo      string
	By        Person
	Name      string
	Changeset object.ID
}

// LandRequest asks for a changeset to become part of a ref.
type LandRequest struct {
	Repo      string
	By        Person
	Ref       string
	Changeset object.ID
	// RequestID makes repeats of a request land only once.
	RequestID string
	// ExpectedHead, if set, is the only head to land on.
	ExpectedHead object.ID
}

// LandResult says what became of a LandRequest. At most one of Conflicts and
// HeadMoved is set, and then nothing changed.
type LandResult struct {
	Changeset object.ID // what landed
	Version   int64     // the ref's version just after
	Conflicts []string  // paths changed on both sides
	HeadMoved bool      // the ref is not at ExpectedHead
	Head      object.ID // what the conflict or the moved head is
}

// GitCommit is a commit to import.
type GitCommit struct {
	ID        string   // in lower-case hex
	Parents   []string // git commit IDs
	Changes   []object.Change
	Author    object.Signature
	Committer object.Signature
	Message   string
}

// FinishImportRequest asks for the ref git/<Branch> to point at an imported commit.
type FinishImportRequest struct {
	Repo   string
	By     Person
	Branch string
	Commit string // a git commit ID
	// UpdateMain also moves main there, unless something else has landed on it.
	UpdateMain bool
}

// Piece is a part of a file's content. There is at least one, also of an empty
// file.
type Piece struct {
	// Size is that of the whole file.
	Size int64
	// Data is only valid until the next piece.
	Data []byte
	// First and Last are both set if there is only one piece. The last comes only
	// after the whole content has proved to be undamaged.
	First, Last bool
}

// BlobPiece is a part of one of several blobs.
type BlobPiece struct {
	Index int // of the blob, among those asked for
	Piece
}

// FilePiece is a part of a file in a changeset.
type FilePiece struct {
	Changeset object.ID
	Mode      object.Mode
	Blob      object.ID
	Piece
}

// Recovery is what happened to one ref. If Err is set, From and To mean nothing.
type Recovery struct {
	Ref      string
	From, To int64 // versions
	Err      error
}

// ValidateRepoName checks a repository name. The controllers do that too. A host can
// call it first, before it looks up what a caller may do in the repository.
func ValidateRepoName(name string) error {
	ok := len(name) >= 1 && len(name) <= 100
	for i, c := range []byte(name) {
		alphanumeric := 'a' <= c && c <= 'z' || '0' <= c && c <= '9'
		ok = ok && (alphanumeric || i > 0 && strings.IndexByte("._-", c) >= 0)
	}
	if !ok {
		return Invalidf("repository name %q must be 1 to 100 lower-case letters, digits, '.', '_' or '-', and start with a letter or digit", name)
	}
	return nil
}

// maxItems is how many IDs, files or commits one request can name.
const maxItems = 1000

// ValidateCount checks how many IDs, files or commits a request names. The controllers
// do that too. A host can call it first, before it converts them all.
func ValidateCount(n int) error {
	if n > maxItems {
		return Invalidf("the request names %d items, over the limit of %d", n, maxItems)
	}
	return nil
}
