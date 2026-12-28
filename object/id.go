// Package object defines the immutable objects that make up a repository:
// blobs, trees and changesets. Each is named by a hash of its content, so an
// object never changes once written and can be cached anywhere.
package object

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"
)

// ErrInvalid is wrapped by every error that reports malformed input.
var ErrInvalid = errors.New("invalid object")

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Kind says what an object is. It is part of the hash, so a blob whose bytes
// happen to look like a tree never shares an ID with that tree.
type Kind string

const (
	KindBlob      Kind = "blob"
	KindTree      Kind = "tree"
	KindChangeset Kind = "changeset"
)

// algSHA256 tags an ID with the hash that produced it, so that another hash
// can be introduced later without ambiguity.
const (
	algSHA256  = 1
	textPrefix = "sha256-"
	idSize     = 1 + sha256.Size
)

// ID names an object. The zero ID names nothing.
type ID struct {
	alg byte
	sum [sha256.Size]byte
}

// IsZero reports whether the ID names nothing.
func (id ID) IsZero() bool { return id == ID{} }

// String returns the ID as text, such as "sha256-9f86d0...". The text is safe
// to use in file names, object keys and URLs.
func (id ID) String() string {
	if id.IsZero() {
		return ""
	}
	return textPrefix + hex.EncodeToString(id.sum[:])
}

// ParseID reads the form that String returns. It accepts lower-case hex only,
// so each ID has exactly one spelling.
func ParseID(s string) (ID, error) {
	digits, ok := strings.CutPrefix(s, textPrefix)
	if !ok || len(digits) != 2*sha256.Size || digits != strings.ToLower(digits) {
		return ID{}, invalidf("malformed ID %q", s)
	}
	id := ID{alg: algSHA256}
	if _, err := hex.Decode(id.sum[:], []byte(digits)); err != nil {
		return ID{}, invalidf("malformed ID %q", s)
	}
	return id, nil
}

// MarshalText implements encoding.TextMarshaler.
func (id ID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler. Empty text is the zero ID.
func (id *ID) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = ID{}
		return nil
	}
	parsed, err := ParseID(string(text))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// Hasher computes the ID of an object from its uncompressed content, which is
// written to it in any number of pieces.
type Hasher struct{ h hash.Hash }

// NewHasher returns a Hasher for an object of the given kind.
func NewHasher(kind Kind) *Hasher {
	h := sha256.New()
	h.Write([]byte("scm " + string(kind) + "\x00"))
	return &Hasher{h: h}
}

// Write implements io.Writer. It never returns an error.
func (h *Hasher) Write(p []byte) (int, error) { return h.h.Write(p) }

// ID returns the ID of the content written so far.
func (h *Hasher) ID() ID {
	id := ID{alg: algSHA256}
	h.h.Sum(id.sum[:0])
	return id
}

// Sum returns the ID of an object held in memory.
func Sum(kind Kind, content []byte) ID {
	h := NewHasher(kind)
	h.Write(content)
	return h.ID()
}
