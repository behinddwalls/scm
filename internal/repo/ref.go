package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

// ImportPrefix starts the names of refs that mirror git branches.
const ImportPrefix = "git/"

// logEntry is one move of a ref. The ref's row carries a copy of its newest
// entry, so that moving the ref and logging the move are a single write. The
// entry is then copied to the blob store, and the ref can't move again until it
// is there. See settle.
type logEntry struct {
	// Format is the version of this format. See parseEntry.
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
	Copies []copied `json:"copies,omitempty"`
}

// copied says that a changeset landed as a rebased copy.
type copied struct {
	Original object.ID `json:"original"`
	Copy     object.ID `json:"copy"`
}

// entryFormat is the format of the log entries that this server writes.
//
// To change the format, first release a server that reads both, and write the
// new one only in the release after it. Then going back one release is safe.
const entryFormat = 1

// parseEntry reads a log entry. All reading goes through here, so that a server
// never acts on an entry whose meaning it doesn't know. A newer server wrote
// that, and ignoring what is new in it could undo what the newer server
// promised.
func parseEntry(content []byte) (logEntry, error) {
	// The rest of an unknown format need not even fit into a logEntry.
	var header struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(content, &header); err != nil {
		return logEntry{}, damagedf("%v", err)
	}
	switch header.Format {
	case 0: // from before entries had a format, and otherwise the same as 1
	case entryFormat:
	default:
		return logEntry{}, fmt.Errorf("log entry has format %d, not %d: %w", header.Format, entryFormat, ErrUnknownFormat)
	}
	var entry logEntry
	if err := json.Unmarshal(content, &entry); err != nil {
		return logEntry{}, damagedf("%v", err)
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

// Ref reads a ref.
func (r *Repo) Ref(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := r.refs.Get(ctx, name)
	switch {
	case errors.Is(err, refstore.ErrInvalidName):
		return refstore.Ref{}, invalid(err)
	case errors.Is(err, refstore.ErrNotFound), err == nil && ref.Deleted:
		return refstore.Ref{}, fmt.Errorf("ref %s: %w", name, ErrNotFound)
	}
	return ref, rowError(err)
}

// rowError marks an error as damage if the store could not make sense of what
// it has. The names in requests are checked before that.
func rowError(err error) error {
	if errors.Is(err, object.ErrInvalid) {
		return damagedf("ref: %v", err)
	}
	return err
}

// ListRefs lists refs by name, starting after a given one. It also returns
// where to continue, which is empty at the end.
func (r *Repo) ListRefs(ctx context.Context, prefix, after string, limit int) (refs []refstore.Ref, next string, err error) {
	if err := refstore.ValidateList(prefix, after, limit); err != nil {
		return nil, "", invalid(err)
	}
	for {
		page, err := r.refs.List(ctx, prefix, after, limit)
		if err != nil {
			return nil, "", rowError(err)
		}
		for _, ref := range page {
			after = ref.Name
			if ref.Deleted {
				continue
			}
			if refs = append(refs, ref); len(refs) == limit {
				return refs, after, nil
			}
		}
		if len(page) < limit {
			return refs, "", nil
		}
	}
}

// CreateRef creates a ref that points at an existing changeset. If the ref is
// there and points at it already, that is a success too, because an earlier
// request may have done it without its caller knowing.
func (r *Repo) CreateRef(ctx context.Context, by Person, name string, id object.ID) (refstore.Ref, error) {
	if err := refstore.ValidateName(name); err != nil {
		return refstore.Ref{}, invalid(err)
	}
	if strings.HasPrefix(name, ImportPrefix) {
		return refstore.Ref{}, invalidf("refs starting with %q can only be made by importing", ImportPrefix)
	}
	if err := r.reader().requested(ctx, object.KindChangeset, id); err != nil {
		return refstore.Ref{}, err
	}
	return r.moveRef(ctx, by, name, "create", func(current refstore.Ref) (object.ID, error) {
		if !current.Changeset.IsZero() && current.Changeset != id {
			return object.ID{}, fmt.Errorf("ref %s: %w", name, ErrAlreadyExists)
		}
		return id, nil
	})
}

// moveRef points a ref at the changeset that choose returns, creating the ref
// if needed. choose is given the current ref, whose Changeset is zero if there
// is none. It may be called again if the ref moves in the meantime, or if a
// write took effect but its reply was lost. If it returns the current changeset,
// nothing changes.
func (r *Repo) moveRef(ctx context.Context, by Person, name, action string, choose func(current refstore.Ref) (object.ID, error)) (result refstore.Ref, err error) {
	err = r.retry(ctx, name, func(ctx context.Context) (done bool, err error) {
		current, err := r.settled(ctx, name)
		if err != nil {
			return false, err
		}
		id, err := choose(current)
		if err != nil {
			return false, err
		}
		if id == current.Changeset {
			result = current
			return true, nil
		}
		next, err := r.next(current, name, logEntry{New: id, Action: action, By: by.Name, ByEmail: by.Email})
		if err != nil {
			return false, err
		}
		result = next
		return r.swap(ctx, current, next)
	})
	return result, err
}

// settled reads a ref for changing it, and makes sure that the ref and its log
// agree. If there is no such ref, or a deleted one, the result has no Changeset
// but does have the version to move on from.
//
// The newest log entry must be in the blob store before the ref moves, because
// the row then loses its copy. And the log must not go on after that entry. If
// it does, the database has lost moves, most likely because it was restored
// from a backup, and moving the ref would lose them for good.
func (r *Repo) settled(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := r.row(ctx, name)
	if err != nil {
		return refstore.Ref{}, err
	}
	for {
		if ref.Version > 0 {
			if err := r.settle(ctx, ref); err != nil {
				return refstore.Ref{}, err
			}
		}
		_, err := r.blobs.Stat(ctx, logKey(name, ref.Version+1))
		if errors.Is(err, blobstore.ErrNotFound) {
			break
		}
		if err != nil {
			return refstore.Ref{}, err
		}
		// Usually, someone else has just moved the ref.
		now, err := r.row(ctx, name)
		if err != nil {
			return refstore.Ref{}, err
		}
		if now.Version <= ref.Version {
			return refstore.Ref{}, fmt.Errorf("ref %s is at version %d, but its log goes on: %w", name, now.Version, ErrBehind)
		}
		ref = now
	}
	if ref.Deleted {
		ref.Changeset = object.ID{}
	}
	return ref, nil
}

// row reads a ref's row. If there is none, the result has only the name.
func (r *Repo) row(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := r.refs.Get(ctx, name)
	if errors.Is(err, refstore.ErrNotFound) {
		return refstore.Ref{Name: name}, nil
	}
	return ref, rowError(err)
}

// settle copies a ref's newest log entry to the blob store. Doing it twice is
// harmless. It also writes the records that later lands look for: one under the
// request ID, so that a repeated request finds the result of the first, and one
// for each changeset that landed as a copy.
func (r *Repo) settle(ctx context.Context, ref refstore.Ref) error {
	// Not the key that load uses, which says only that the log entry is stored.
	key := r.name + "/settled/" + logKey(ref.Name, ref.Version)
	if _, ok := r.service.cache.get(key); ok {
		return nil
	}
	entry, err := parseEntry(ref.Entry)
	if err != nil {
		return fmt.Errorf("newest log entry of ref %s: %w", ref.Name, err)
	}
	if err := r.blobs.Put(ctx, logKey(ref.Name, ref.Version), bytes.NewReader(pack(ref.Entry))); err != nil {
		return err
	}
	// These come after the log entry, so that a repeated request never hears of
	// a move that the log lacks.
	records := map[string][]byte{}
	if entry.RequestID != "" {
		records[landKey(ref.Name, entry.RequestID)] = ref.Entry
	}
	for _, c := range entry.Copies {
		records[copyKey(ref.Name, c.Original)] = []byte(c.Copy.String())
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for k, content := range records {
		g.Go(func() error { return r.blobs.Put(ctx, k, bytes.NewReader(pack(content))) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	r.service.cache.add(key, nil)
	return nil
}

// next returns the row that follows current.
func (r *Repo) next(current refstore.Ref, name string, entry logEntry) (refstore.Ref, error) {
	entry.Format, entry.Unix = entryFormat, r.service.options.Now().Unix()
	entry.Ref, entry.Version, entry.Old = name, current.Version+1, current.Changeset
	content, err := json.Marshal(entry)
	if err != nil {
		return refstore.Ref{}, err
	}
	if len(content) > refstore.MaxEntryLen {
		return refstore.Ref{}, invalidf("log entry of %d bytes is over the limit of %d", len(content), refstore.MaxEntryLen)
	}
	return refstore.Ref{Name: name, Version: entry.Version, Changeset: entry.New, Entry: content}, nil
}

// swap replaces a ref's row if it has not changed, and stores the new log entry.
// done is false if the row had changed.
//
// An error can mean that the ref has moved but its log entry is not stored yet.
// Until it is, only the database knows of the move, so the request has not
// succeeded. Someone who reads the ref may see the move already. Whoever
// repeats the request, or moves the ref next, stores the entry first. See
// settled.
func (r *Repo) swap(ctx context.Context, current, next refstore.Ref) (done bool, err error) {
	if current.Version == 0 {
		err = r.refs.Create(ctx, next)
	} else {
		err = r.refs.Update(ctx, next, current.Version)
	}
	if errors.Is(err, refstore.ErrAlreadyExists) || errors.Is(err, refstore.ErrVersionMismatch) {
		return false, nil
	}
	if err != nil {
		return false, &unknownOutcome{err}
	}
	if err := r.settle(ctx, next); err != nil {
		return false, fmt.Errorf("ref %s moved to version %d, but its log entry is not stored yet: %w", next.Name, next.Version, err)
	}
	return true, nil
}

// unknownOutcome wraps an error from a write that may have taken effect.
type unknownOutcome struct{ err error }

func (e *unknownOutcome) Error() string { return e.err.Error() }
func (e *unknownOutcome) Unwrap() error { return e.err }

const (
	maxAttempts = 20
	// maxMoveTime is how long one request may keep others from moving a ref.
	// It has to fit a land of maxStack changesets, or such a land could never
	// succeed. That takes about 15 seconds if each storage call takes 30 ms.
	maxMoveTime = 30 * time.Second
)

// retry moves a ref by running attempt until it is done. Requests that go
// through the same server take turns, which saves them from getting in each
// other's way. A turn has a time limit, so that a storage call that hangs does
// not hold up everyone else. The request can then be sent again.
func (r *Repo) retry(ctx context.Context, ref string, attempt func(ctx context.Context) (done bool, err error)) error {
	unlock, err := r.service.landing.lock(ctx, r.name+"/"+ref)
	if err != nil {
		return err
	}
	defer unlock()
	turn, cancel := context.WithTimeout(ctx, r.service.maxMoveTime)
	defer cancel()
	err = runAttempts(turn, ref, attempt)
	if err != nil && turn.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("moving ref %s took over %v: %w", ref, r.service.maxMoveTime, err)
	}
	return err
}

// runAttempts runs attempt until it is done. It starts over when the ref moved
// first, or when a write failed in a way that leaves its outcome unknown. The
// next attempt then reads what happened.
func runAttempts(ctx context.Context, ref string, attempt func(ctx context.Context) (done bool, err error)) error {
	var last error
	for i := range maxAttempts {
		done, err := attempt(ctx)
		if done {
			return nil
		}
		var unknown *unknownOutcome
		if err != nil && !errors.As(err, &unknown) {
			return err
		}
		last = err
		// Waiting a random and growing time keeps servers from colliding again.
		wait := time.Duration(rand.Int64N(int64(min(2*time.Millisecond<<i, 250*time.Millisecond))))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if last != nil {
		return fmt.Errorf("ref %s: %w", ref, last)
	}
	return fmt.Errorf("ref %s: %w", ref, ErrContention)
}
