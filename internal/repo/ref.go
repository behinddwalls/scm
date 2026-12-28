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

// Ref reads a ref.
func (r *Repo) Ref(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := r.refs.Get(ctx, name)
	switch {
	case errors.Is(err, refstore.ErrInvalidName):
		return refstore.Ref{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	case errors.Is(err, refstore.ErrNotFound), err == nil && ref.Deleted:
		return refstore.Ref{}, fmt.Errorf("ref %s: %w", name, ErrNotFound)
	}
	return ref, err
}

// ListRefs lists refs by name, starting after a given one. It also returns
// where to continue, which is empty at the end.
func (r *Repo) ListRefs(ctx context.Context, prefix, after string, limit int) (refs []refstore.Ref, next string, err error) {
	if err := refstore.ValidateList(prefix, after, limit); err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	for {
		page, err := r.refs.List(ctx, prefix, after, limit)
		if err != nil {
			return nil, "", err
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

// CreateRef creates a ref that points at an existing changeset.
func (r *Repo) CreateRef(ctx context.Context, by Person, name string, id object.ID) (refstore.Ref, error) {
	if err := refstore.ValidateName(name); err != nil {
		return refstore.Ref{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if strings.HasPrefix(name, ImportPrefix) {
		return refstore.Ref{}, invalidf("refs starting with %q can only be made by importing", ImportPrefix)
	}
	if _, err := r.reader().changeset(ctx, id); err != nil {
		return refstore.Ref{}, err
	}
	return r.moveRef(ctx, by, name, "create", func(current refstore.Ref) (object.ID, error) {
		if !current.Changeset.IsZero() {
			return object.ID{}, fmt.Errorf("ref %s: %w", name, ErrAlreadyExists)
		}
		return id, nil
	})
}

// moveRef points a ref at the changeset that choose returns, creating the ref
// if needed. choose is given the current ref, whose Changeset is zero if there
// is none. It may be called again if the ref moves in the meantime. If it
// returns the current changeset, nothing changes.
func (r *Repo) moveRef(ctx context.Context, by Person, name, action string, choose func(current refstore.Ref) (object.ID, error)) (refstore.Ref, error) {
	var result refstore.Ref
	err := r.retry(ctx, name, func() (done bool, err error) {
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
		done, err = r.swap(ctx, current, next)
		result = next
		return done, err
	})
	return result, err
}

// settled reads a ref for changing it, and makes sure that its newest log entry
// is in the blob store. The ref must not move before that, because the row then
// loses its copy. If there is no such ref, or a deleted one, the result has no
// Changeset but does have the version to move on from.
func (r *Repo) settled(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := r.refs.Get(ctx, name)
	if errors.Is(err, refstore.ErrNotFound) {
		return refstore.Ref{Name: name}, nil
	}
	if err != nil {
		return refstore.Ref{}, err
	}
	if err := r.settle(ctx, ref); err != nil {
		return refstore.Ref{}, err
	}
	if ref.Deleted {
		ref.Changeset = object.ID{}
	}
	return ref, nil
}

// settle copies a ref's newest log entry to the blob store. Doing it twice is
// harmless. It writes the land record too, which is how a repeated request
// finds the result of the first.
func (r *Repo) settle(ctx context.Context, ref refstore.Ref) error {
	key := r.name + "/" + logKey(ref.Name, ref.Version)
	if _, ok := r.cache.get(key); ok {
		return nil
	}
	var entry logEntry
	if err := json.Unmarshal(ref.Entry, &entry); err != nil {
		return fmt.Errorf("newest log entry of ref %s: %w", ref.Name, err)
	}
	stored := pack(ref.Entry)
	keys := []string{logKey(ref.Name, ref.Version)}
	if entry.RequestID != "" {
		keys = append(keys, landKey(ref.Name, entry.RequestID))
	}
	g, ctx := errgroup.WithContext(ctx)
	for _, k := range keys {
		g.Go(func() error { return r.blobs.Put(ctx, k, bytes.NewReader(stored)) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	r.cache.add(key, ref.Entry)
	return nil
}

// next returns the row that follows current.
func (r *Repo) next(current refstore.Ref, name string, entry logEntry) (refstore.Ref, error) {
	entry.Ref, entry.Version, entry.Old, entry.Unix = name, current.Version+1, current.Changeset, r.Now().Unix()
	content, err := json.Marshal(entry)
	if err != nil {
		return refstore.Ref{}, err
	}
	if len(content) > refstore.MaxEntryLen {
		return refstore.Ref{}, invalidf("log entry of %d bytes is over the limit of %d", len(content), refstore.MaxEntryLen)
	}
	return refstore.Ref{Name: name, Version: entry.Version, Changeset: entry.New, Entry: content}, nil
}

// swap replaces a ref's row if it has not changed. done is false if it had.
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
	// The ref has moved, so the request has succeeded whatever happens now. If
	// this fails, whoever moves the ref next does it instead.
	if err := r.settle(ctx, next); err != nil {
		r.Logger.WarnContext(ctx, "could not copy a ref's log entry yet", "repo", r.name, "ref", next.Name, "version", next.Version, "error", err)
	}
	return true, nil
}

// unknownOutcome wraps an error from a write that may have taken effect.
type unknownOutcome struct{ err error }

func (e *unknownOutcome) Error() string { return e.err.Error() }
func (e *unknownOutcome) Unwrap() error { return e.err }

const maxAttempts = 20

// retry runs one attempt at moving a ref until it is done. An attempt starts
// over when the ref moved first, or when a write failed in a way that leaves
// its outcome unknown. The next attempt then reads what happened.
func (r *Repo) retry(ctx context.Context, ref string, attempt func() (done bool, err error)) error {
	unlock, err := r.landing.lock(ctx, r.name+"/"+ref)
	if err != nil {
		return err
	}
	defer unlock()
	var last error
	for i := range maxAttempts {
		done, err := attempt()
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
	return errors.Join(fmt.Errorf("ref %s: %w", ref, ErrContention), last)
}
