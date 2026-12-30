package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/behinddwalls/scm/extension/refstore"
)

// recoverPage is how many refs RecoverAll lists at a time.
const recoverPage = 1000

// Recover moves a ref to the end of its log, which is where it was before the
// database lost its newest moves. See ErrBehind. It returns the versions that
// the ref was at and is at now, which are the same if nothing was lost. From is 0
// if the database did not have the ref. If there is no log of it either, that is
// ErrNotFound.
//
// Stop every server before the database is restored, and start them after this.
// One that runs through the restore can lose changes that it reports as landed.
//
// If the log does not follow from what the database has, Recover fails and
// changes nothing. Someone must then find out what happened, such as two
// databases in use with one blob store.
func (r *Repo) Recover(ctx context.Context, name string) (from, to int64, err error) {
	if err := refstore.ValidateName(name); err != nil {
		return 0, 0, invalid(err)
	}
	row, err := r.row(ctx, name)
	if err != nil {
		return 0, 0, err
	}
	// The row's own entry is missing from the log if storing it failed. It is
	// then the newest, and settled stores it later.
	content, err := r.reader().load(ctx, logKey(name, row.Version))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return 0, 0, err
	}
	if err == nil && !bytes.Equal(content, row.Entry) {
		return 0, 0, fmt.Errorf("the log does not follow the row: they differ about version %d of ref %s", row.Version, name)
	}

	last := row
	for {
		version := last.Version + 1
		content, err := r.reader().load(ctx, logKey(name, version))
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return 0, 0, err
		}
		entry, err := parseEntry(content)
		if err != nil {
			return 0, 0, fmt.Errorf("log entry %d of ref %s: %w", version, name, err)
		}
		if entry.Ref != name || entry.Version != version || entry.Old != last.Changeset {
			return 0, 0, fmt.Errorf("the log does not follow the row: entry %d of ref %s starts from %s, and the ref was at %s", version, name, entry.Old, last.Changeset)
		}
		last = refstore.Ref{Name: name, Version: version, Changeset: entry.New, Entry: content}
	}
	if last.Version == 0 {
		return 0, 0, fmt.Errorf("%w: repository %s has no ref %s, and no log of one", ErrNotFound, r.name, name)
	}
	if last.Version == row.Version {
		return row.Version, row.Version, nil
	}
	if row.Version == 0 {
		err = r.refs.Create(ctx, last)
	} else {
		err = r.refs.Update(ctx, last, row.Version)
	}
	return row.Version, last.Version, err
}

// Recovery is what happened to one ref. If Err is set, From and To mean nothing.
type Recovery struct {
	Ref      string
	From, To int64
	Err      error
}

// RecoverAll does what Recover does, for every ref that the database has. If some
// fail, it still recovers the others, and returns an error as well. The same
// warning about servers holds. If the database has no ref of the repository, that
// is ErrNotFound.
//
// It can't find refs made after the backup, because a blob store can't list what
// it has. And if one row of the database is damaged, it can't list any ref, and
// fails before it changes anything. Recover works by name in both cases.
func (r *Repo) RecoverAll(ctx context.Context) ([]Recovery, error) {
	// All names come first, so that no ref has moved if listing fails.
	var all []Recovery
	for after := ""; ; {
		refs, next, err := r.ListRefs(ctx, "", after, recoverPage)
		if errors.Is(err, ErrDamaged) {
			return nil, fmt.Errorf("list the refs of repository %s, which failed before any was recovered, so recover each by its name: %w", r.name, err)
		}
		if err != nil {
			return nil, fmt.Errorf("list the refs of repository %s: %w", r.name, err)
		}
		for _, ref := range refs {
			all = append(all, Recovery{Ref: ref.Name})
		}
		if after = next; after == "" {
			break
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%w: the database has no refs of repository %s", ErrNotFound, r.name)
	}
	failed := 0
	for i := range all {
		ref := &all[i]
		ref.From, ref.To, ref.Err = r.Recover(ctx, ref.Ref)
		if ref.Err != nil {
			failed++
		}
	}
	if failed > 0 {
		return all, fmt.Errorf("%d of the %d refs of repository %s were not recovered", failed, len(all), r.name)
	}
	return all, nil
}
