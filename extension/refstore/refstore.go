// Package refstore defines the contract for storing refs: the names, such as
// "main", that point at changesets. This is the only data that changes in
// place, and the only data kept in a database.
//
// To add a database, implement Store in a package of your own and run
// refstoretest.Run against it. Implementations expose a New function and are
// chosen in the server's main package. There is no registry.
package refstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/behinddwalls/scm/object"
)

var (
	// ErrNotFound means that there is no ref with that name.
	ErrNotFound = errors.New("ref not found")
	// ErrAlreadyExists means that a ref with that name exists, perhaps deleted.
	ErrAlreadyExists = errors.New("ref already exists")
	// ErrVersionMismatch means that the ref is not at the expected version.
	ErrVersionMismatch = errors.New("ref version mismatch")
	// ErrInvalidName means that the name breaks the rules of ValidateName.
	ErrInvalidName = errors.New("invalid ref name")
)

// Config says which repository a Store is for. Everything else that an
// implementation needs is given to its New function.
type Config struct {
	Repo string
}

// Factory returns the Store for a repository. Factories are written where the
// server is wired together, because only that code knows which implementation
// serves which repository.
type Factory interface {
	For(cfg Config) (Store, error)
}

// Ref is a name that points at a changeset.
type Ref struct {
	Name string
	// Version goes up each time the ref changes and is never reused.
	Version   int64
	Changeset object.ID
	// Deleted refs keep their row, so that their versions are not reused.
	Deleted bool
	// Entry is the newest entry of the ref's log. Keeping it in the same row
	// is what lets a ref move without a transaction. Stores treat it as opaque
	// bytes.
	Entry []byte
}

// Store keeps the refs of one repository. It must be safe for concurrent use,
// by several servers at once unless the implementation says otherwise.
//
// The contract asks for nothing beyond reading and conditionally writing one
// row by its key, and reading rows in key order. It must stay that way, so that
// a plain key-value database can satisfy it.
//
// Once a write returns, it must survive a crash and every later read must see
// it, on any server. When a write returns an error that is not one of this
// package's, the caller cannot know whether it took effect and reads the ref
// again to find out.
type Store interface {
	// Get returns a ref, including a deleted one, or ErrNotFound.
	Get(ctx context.Context, name string) (Ref, error)
	// Create stores a new ref exactly as given, or returns ErrAlreadyExists.
	Create(ctx context.Context, ref Ref) error
	// Update replaces every field of the ref, including its version, if the
	// stored version is oldVersion. Otherwise, or if there is no such ref, it
	// changes nothing and returns ErrVersionMismatch. The caller chooses the
	// new version. The store does no arithmetic of its own.
	Update(ctx context.Context, ref Ref, oldVersion int64) error
	// List returns up to limit refs whose names start with prefix and sort
	// after the name after, including deleted ones. Names sort by their bytes,
	// whatever the database's own collation is. It returns ErrInvalidName if
	// prefix or after fails ValidateBound.
	List(ctx context.Context, prefix, after string, limit int) ([]Ref, error)
}

const maxNameLen = 255

// ValidateName checks a ref name. Names are slash-separated segments of UTF-8
// text without spaces or control characters. A name can't look like a
// changeset ID, so that one argument can accept either.
//
// Every Store method that takes a whole name must reject one that fails this
// check.
func ValidateName(name string) error {
	if len(name) > maxNameLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidName, maxNameLen)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%w: %q is not UTF-8", ErrInvalidName, name)
	}
	if strings.HasPrefix(name, "sha256-") {
		return fmt.Errorf("%w: %q looks like a changeset ID", ErrInvalidName, name)
	}
	if strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("%w: %q contains a space or control character", ErrInvalidName, name)
	}
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("%w: %q has the segment %q", ErrInvalidName, name, segment)
		}
	}
	return nil
}

// ValidateBound checks the prefix or after argument of List. Any text will do,
// whether or not it could be a name, as long as every database can hold it.
func ValidateBound(s string) error {
	if !utf8.ValidString(s) || strings.Contains(s, "\x00") {
		return fmt.Errorf("%w: %q is not UTF-8 or contains a zero byte", ErrInvalidName, s)
	}
	return nil
}
