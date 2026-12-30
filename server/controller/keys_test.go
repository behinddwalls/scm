package controller_test

import (
	"crypto/sha256"
	"fmt"

	"github.com/behinddwalls/scm/platform/base/object"
)

// These are the keys of what is in the blob store. They are spelled out here once
// more, because with another key, a server would no longer find what older ones have
// stored.

func objectKey(kind object.Kind, id object.ID) string {
	digits := id.String()[len("sha256-"):]
	return fmt.Sprintf("%s/%s/sha256-%s", kind, digits[:2], digits)
}

func ancestryKey(id object.ID) string { return "derived/ancestry/1/" + id.String() }

func logKey(ref string, version int64) string {
	return fmt.Sprintf("reflog/%x/%020d", sha256.Sum256([]byte(ref)), version)
}

func landKey(ref, requestID string) string {
	return fmt.Sprintf("land/%x/%s", sha256.Sum256([]byte(ref)), requestID)
}

func copyKey(ref string, original object.ID) string {
	return fmt.Sprintf("copy/%x/%s", sha256.Sum256([]byte(ref)), original)
}
