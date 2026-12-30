// Package reflog reads and moves the refs of a repository, one move at a time, and
// logs each of them.
package reflog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// Log is the refs of one repository and the log of their moves.
type Log struct {
	repo    *repository.Repository
	objects *objectstore.Objects
	cache   *objectstore.Cache
	turns   *Turns
}

// New returns the Log of a repository. All repositories can share a cache.
func New(repo *repository.Repository, objects *objectstore.Objects, cache *objectstore.Cache, turns *Turns) *Log {
	return &Log{repo: repo, objects: objects, cache: cache, turns: turns}
}

func withoutEntry(r refstore.Ref) entity.Ref {
	return entity.Ref{Name: r.Name, Version: r.Version, Changeset: r.Changeset}
}

// Ref reads a ref.
func (l *Log) Ref(ctx context.Context, name string) (entity.Ref, error) {
	// The store would refuse the name too, but its error may say more than a
	// client should know.
	if err := refstore.ValidateName(name); err != nil {
		return entity.Ref{}, entity.Invalid(err)
	}
	ref, err := l.repo.Refs.Get(ctx, name)
	if errors.Is(err, refstore.ErrNotFound) {
		return entity.Ref{}, fmt.Errorf("ref %s: %w", name, entity.ErrNotFound)
	}
	return withoutEntry(ref), rowError(err)
}

// Resolve returns the changeset that a revision stands for. A revision is a
// changeset ID or the name of a ref.
func (l *Log) Resolve(ctx context.Context, revision string) (entity.Changeset, error) {
	s := l.objects.Reader()
	id, err := object.ParseID(revision)
	if err == nil {
		err = s.Requested(ctx, object.KindChangeset, id)
	} else {
		var ref entity.Ref
		ref, err = l.Ref(ctx, revision)
		id = ref.Changeset
	}
	if err != nil {
		return entity.Changeset{}, err
	}
	c, err := s.Changeset(ctx, id)
	return entity.Changeset{ID: id, Changeset: c}, err
}

// rowError marks an error as damage if the store could not make sense of what
// it has. The names in requests are checked before that.
func rowError(err error) error {
	if errors.Is(err, object.ErrInvalid) {
		return entity.Damagedf("ref: %v", err)
	}
	return err
}

// List lists refs by name, starting after a given one. It also returns
// where to continue, which is empty at the end.
func (l *Log) List(ctx context.Context, prefix, after string, limit int) (refs []entity.Ref, next string, err error) {
	if err := refstore.ValidateList(prefix, after, limit); err != nil {
		return nil, "", entity.Invalid(err)
	}
	rows, err := l.repo.Refs.List(ctx, prefix, after, limit)
	if err != nil {
		return nil, "", rowError(err)
	}
	for _, row := range rows {
		refs = append(refs, withoutEntry(row))
	}
	if len(refs) == limit {
		next = refs[limit-1].Name
	}
	return refs, next, nil
}

// Move points a ref at the changeset that choose returns, creating the ref
// if needed. choose is given the current ref, whose Changeset is zero if there
// is none. It may be called again if the ref moves in the meantime, or if a
// write took effect but its reply was lost. If it returns the current changeset,
// nothing changes.
func (l *Log) Move(ctx context.Context, by entity.Person, name, action string, choose func(current entity.Ref) (object.ID, error)) (result entity.Ref, err error) {
	err = l.Retry(ctx, name, func(ctx context.Context) (done bool, err error) {
		current, err := l.Settled(ctx, name)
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
		result, done, err = l.Advance(ctx, current, Entry{New: id, Action: action, By: by.Name, ByEmail: by.Email})
		return done, err
	})
	return result, err
}

// Settled reads a ref for changing it, and makes sure that the ref and its log
// agree. If there is no such ref, the result has only the name.
//
// The newest log entry must be in the blob store before the ref moves, because
// the row then loses its copy. And the log must not go on after that entry. If
// it does, the database has lost moves, most likely because it was restored
// from a backup, and moving the ref would lose them for good.
func (l *Log) Settled(ctx context.Context, name string) (entity.Ref, error) {
	ref, err := l.Row(ctx, name)
	if err != nil {
		return entity.Ref{}, err
	}
	for {
		if ref.Version > 0 {
			if err := l.settle(ctx, ref); err != nil {
				return entity.Ref{}, err
			}
		}
		_, err := l.repo.Blobs.Stat(ctx, logKey(name, ref.Version+1))
		if errors.Is(err, blobstore.ErrNotFound) {
			return withoutEntry(ref), nil
		}
		if err != nil {
			return entity.Ref{}, err
		}
		// Usually, someone else has just moved the ref.
		now, err := l.Row(ctx, name)
		if err != nil {
			return entity.Ref{}, err
		}
		if now.Version <= ref.Version {
			return entity.Ref{}, fmt.Errorf("ref %s is at version %d, but its log goes on: %w", name, now.Version, entity.ErrBehind)
		}
		ref = now
	}
}

// Row reads a ref with its newest log entry. If there is none, the result has only
// the name.
func (l *Log) Row(ctx context.Context, name string) (refstore.Ref, error) {
	ref, err := l.repo.Refs.Get(ctx, name)
	if errors.Is(err, refstore.ErrNotFound) {
		return refstore.Ref{Name: name}, nil
	}
	return ref, rowError(err)
}

// settle copies a ref's newest log entry to the blob store. Doing it twice is
// harmless. It also writes the records that later lands look for: one under the
// request ID, so that a repeated request finds the result of the first, and one
// for each changeset that landed as a copy.
func (l *Log) settle(ctx context.Context, ref refstore.Ref) error {
	// Not the key that a Session uses, which says only that the log entry is stored.
	key := l.repo.Name + "/settled/" + logKey(ref.Name, ref.Version)
	if _, ok := l.cache.Get(key); ok {
		return nil
	}
	entry, err := ParseEntry(ref.Entry)
	if err != nil {
		return fmt.Errorf("newest log entry of ref %s: %w", ref.Name, err)
	}
	if err := l.objects.PutRecord(ctx, logKey(ref.Name, ref.Version), ref.Entry); err != nil {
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
	g.SetLimit(objectstore.Parallel)
	for k, content := range records {
		g.Go(func() error { return l.objects.PutRecord(ctx, k, content) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	l.cache.Add(key, nil)
	return nil
}

// Advance moves a ref from current, which Settled returned, to entry.New. The caller
// sets those fields of the entry that say what was done and by whom. done is false
// if the ref had moved in the meantime, and then nothing changed.
//
// An error can mean that the ref has moved but its log entry is not stored yet.
// Until it is, only the database knows of the move, so the request has not
// succeeded. Someone who reads the ref may see the move already. Whoever
// repeats the request, or moves the ref next, stores the entry first. See
// Settled.
func (l *Log) Advance(ctx context.Context, current entity.Ref, entry Entry) (next entity.Ref, done bool, err error) {
	row, err := nextRow(current, entry)
	if err != nil {
		return entity.Ref{}, false, err
	}
	next = withoutEntry(row)
	if current.Version == 0 {
		err = l.repo.Refs.Create(ctx, row)
	} else {
		err = l.repo.Refs.Update(ctx, row, current.Version)
	}
	if errors.Is(err, refstore.ErrAlreadyExists) || errors.Is(err, refstore.ErrVersionMismatch) {
		return next, false, nil
	}
	if err != nil {
		return next, false, &unknownOutcome{err}
	}
	if err := l.settle(ctx, row); err != nil {
		return next, false, fmt.Errorf("ref %s moved to version %d, but its log entry is not stored yet: %w", next.Name, next.Version, err)
	}
	return next, true, nil
}

// nextRow returns the row that follows current.
func nextRow(current entity.Ref, entry Entry) (refstore.Ref, error) {
	entry.Format, entry.Unix = entryFormat, time.Now().Unix()
	entry.Ref, entry.Version, entry.Old = current.Name, current.Version+1, current.Changeset
	content, err := json.Marshal(entry)
	if err != nil {
		return refstore.Ref{}, err
	}
	if len(content) > refstore.MaxEntryLen {
		return refstore.Ref{}, entity.Invalidf("log entry of %d bytes is over the limit of %d", len(content), refstore.MaxEntryLen)
	}
	return refstore.Ref{Name: current.Name, Version: entry.Version, Changeset: entry.New, Entry: content}, nil
}

// Stored returns the log entry of one version of a ref as it is stored, for
// ParseEntry to read. found is false if the log does not have it.
func (l *Log) Stored(ctx context.Context, ref string, version int64) (content []byte, found bool, err error) {
	return l.load(ctx, logKey(ref, version))
}

// LandRecord returns the log entry of an earlier success of the same request to
// land, or nil.
func (l *Log) LandRecord(ctx context.Context, ref, requestID string) (*Entry, error) {
	content, found, err := l.load(ctx, landKey(ref, requestID))
	if err != nil || !found {
		return nil, err
	}
	entry, err := ParseEntry(content)
	if err != nil {
		return nil, fmt.Errorf("land record %s: %w", requestID, err)
	}
	return &entry, nil
}

// CopyOf returns the rebased copy that a changeset once landed as on a ref, or the
// zero ID.
func (l *Log) CopyOf(ctx context.Context, ref string, original object.ID) (object.ID, error) {
	content, found, err := l.load(ctx, copyKey(ref, original))
	if err != nil || !found {
		return object.ID{}, err
	}
	id, err := object.ParseID(string(content))
	if err != nil {
		return object.ID{}, entity.Damagedf("copy of %s: %v", original, err)
	}
	return id, nil
}

func (l *Log) load(ctx context.Context, key string) (content []byte, found bool, err error) {
	content, err = l.objects.Reader().Load(ctx, key)
	if errors.Is(err, entity.ErrNotFound) {
		return nil, false, nil
	}
	return content, err == nil, err
}
