// Package blobstore defines the contract for storing a repository's immutable
// data: file contents, trees, changesets and the log.
//
// To add a store, implement Store in a package of your own and run
// blobstoretest.Run against it. Implementations expose a New function and are
// chosen in the server's main package. There is no registry.
package blobstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

var (
	// ErrNotFound means that nothing is stored under the key.
	ErrNotFound = errors.New("blob not found")
	// ErrInvalidKey means that the key breaks the rules of ValidateKey.
	ErrInvalidKey = errors.New("invalid blob key")
	// ErrSizeMismatch means that a Put did not supply the size it promised.
	ErrSizeMismatch = errors.New("blob size does not match its content")
)

// Config says which repository a Store is for. Everything else that an
// implementation needs is given to its New function.
type Config struct {
	Repo string
}

// Factory returns the Store for a repository. Factories are written where the
// server is wired together, because only that code knows which implementation
// serves which repository. Two repositories must never share keys.
type Factory interface {
	For(cfg Config) (Store, error)
}

// Info describes a stored blob.
type Info struct {
	Size int64
}

// Store keeps blobs under keys. It must be safe for concurrent use.
//
// Whatever callers write under one key always means the same thing, though the
// bytes may differ, for example in how they are compressed. So a Store needs no
// conditional writes and may keep either copy when a key is written twice.
// Callers never use a key that is a parent of another, such as "a" and "a/b".
//
// Once Put returns, the blob must survive a crash and every later Get and Stat
// must see it, on any server.
type Store interface {
	// Put stores exactly size bytes from r under key. If it fails, no partial
	// blob may become visible. It may return without reading r when the key is
	// already stored.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Get opens a blob, which the caller must close. It returns ErrNotFound if
	// there is none.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat describes a blob without reading it. It returns ErrNotFound if there
	// is none.
	Stat(ctx context.Context, key string) (Info, error)
}

const maxKeyLen = 900 // S3 allows 1,024 bytes, which leaves room for a prefix

// ValidateKey checks a key. Keys are slash-separated segments of lower-case
// letters, digits and "._%-", and no segment starts with a dot. Upper case is
// left out because some file systems ignore case, and leading dots so that a
// store can keep files of its own.
//
// Every Store method must reject a key that fails this check.
func ValidateKey(key string) error {
	if len(key) > maxKeyLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidKey, maxKeyLen)
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "" || segment[0] == '.' {
			return fmt.Errorf("%w: %q has a segment that is empty or starts with a dot", ErrInvalidKey, key)
		}
		for _, c := range []byte(segment) {
			if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("._%-", c) >= 0) {
				return fmt.Errorf("%w: %q contains %q", ErrInvalidKey, key, c)
			}
		}
	}
	return nil
}
