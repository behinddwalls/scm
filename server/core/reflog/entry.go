package reflog

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
)

// Entry is one move of a ref. The ref's row carries a copy of its newest
// entry, so that moving the ref and logging the move are a single write. The
// entry is then copied to the blob store, and the ref can't move again until it
// is there. See settle.
type Entry struct {
	// Format is the version of this format. See ParseEntry.
	Format  int       `json:"format"`
	Ref     string    `json:"ref"`
	Version int64     `json:"version"`
	Old     object.ID `json:"old"`
	New     object.ID `json:"new"`
	Action  string    `json:"action"` // "create", "land" or "import"
	By      string    `json:"by"`
	ByEmail string    `json:"by_email"`
	Unix    int64     `json:"unix"`
	// RequestID and Requested are set when landing. Requested is the changeset
	// that the client asked for, before any rebase.
	RequestID string    `json:"request_id,omitempty"`
	Requested object.ID `json:"requested"`
	// Copies lists the changesets that landing rebased.
	Copies []Copy `json:"copies,omitempty"`
}

// Copy says that a changeset landed as a rebased copy.
type Copy struct {
	Original object.ID `json:"original"`
	Copy     object.ID `json:"copy"`
}

// entryFormat is the format of the log entries that this server writes.
//
// To change the format, first release a server that reads both, and write the
// new one only in the release after it. Then going back one release is safe.
const entryFormat = 1

// ParseEntry reads a log entry. All reading goes through here, so that a server
// never acts on an entry whose meaning it doesn't know. A newer server wrote
// that, and ignoring what is new in it could undo what the newer server
// promised.
func ParseEntry(content []byte) (Entry, error) {
	// The rest of an unknown format need not even fit into an Entry.
	var header struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(content, &header); err != nil {
		return Entry{}, entity.Damagedf("%v", err)
	}
	switch header.Format {
	case 0: // from before entries had a format, and otherwise the same as 1
	case entryFormat:
	default:
		return Entry{}, fmt.Errorf("log entry has format %d, not %d: %w", header.Format, entryFormat, entity.ErrUnknownFormat)
	}
	var entry Entry
	if err := json.Unmarshal(content, &entry); err != nil {
		return Entry{}, entity.Damagedf("%v", err)
	}
	return entry, nil
}

// A ref's name becomes part of a key as its hash, because a name can be longer
// than a key's segment allows and contain any character. The log entries hold
// the name itself.
func refKey(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(name))) }

func logKey(ref string, version int64) string {
	return fmt.Sprintf("reflog/%s/%020d", refKey(ref), version)
}

func landKey(ref, requestID string) string {
	return "land/" + refKey(ref) + "/" + requestID
}

func copyKey(ref string, original object.ID) string {
	return "copy/" + refKey(ref) + "/" + original.String()
}
