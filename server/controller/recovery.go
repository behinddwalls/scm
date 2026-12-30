package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/behinddwalls/scm/server/core/reflog"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// RecoveryController brings back the moves of refs that a restored database lacks.
type RecoveryController struct{ *shared }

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
func (c *RecoveryController) Recover(ctx context.Context, repo, ref string) (from, to int64, err error) {
	r, err := c.open(repo)
	if err != nil {
		return 0, 0, err
	}
	return r.recover(ctx, ref)
}

func (r *repo) recover(ctx context.Context, name string) (from, to int64, err error) {
	if err := refstore.ValidateName(name); err != nil {
		return 0, 0, entity.Invalid(err)
	}
	row, err := r.log.Row(ctx, name)
	if err != nil {
		return 0, 0, err
	}
	// The row's own entry is missing from the log if storing it failed. It is
	// then the newest, and the next move stores it later.
	content, found, err := r.log.Stored(ctx, name, row.Version)
	if err != nil {
		return 0, 0, err
	}
	if found && !bytes.Equal(content, row.Entry) {
		return 0, 0, fmt.Errorf("the log does not follow the row: they differ about version %d of ref %s", row.Version, name)
	}

	last := row
	for {
		version := last.Version + 1
		content, found, err := r.log.Stored(ctx, name, version)
		if err != nil {
			return 0, 0, err
		}
		if !found {
			break
		}
		entry, err := reflog.ParseEntry(content)
		if err != nil {
			return 0, 0, fmt.Errorf("log entry %d of ref %s: %w", version, name, err)
		}
		if entry.Ref != name || entry.Version != version || entry.Old != last.Changeset {
			return 0, 0, fmt.Errorf("the log does not follow the row: entry %d of ref %s starts from %s, and the ref was at %s", version, name, entry.Old, last.Changeset)
		}
		last = refstore.Ref{Name: name, Version: version, Changeset: entry.New, Entry: content}
	}
	if last.Version == 0 {
		return 0, 0, fmt.Errorf("%w: repository %s has no ref %s, and no log of one", entity.ErrNotFound, r.Name, name)
	}
	if last.Version == row.Version {
		return row.Version, row.Version, nil
	}
	if row.Version == 0 {
		err = r.Refs.Create(ctx, last)
	} else {
		err = r.Refs.Update(ctx, last, row.Version)
	}
	return row.Version, last.Version, err
}

// RecoverAll does what Recover does, for every ref that the database has. If some
// fail, it still recovers the others, and returns an error as well. The same
// warning about servers holds. If the database has no ref of the repository, that
// is ErrNotFound.
//
// It can't find refs made after the backup, because a blob store can't list what
// it has. And if one row of the database is damaged, it can't list any ref, and
// fails before it changes anything. Recover works by name in both cases.
func (c *RecoveryController) RecoverAll(ctx context.Context, repo string) ([]entity.Recovery, error) {
	r, err := c.open(repo)
	if err != nil {
		return nil, err
	}
	// All names come first, so that no ref has moved if listing fails.
	var all []entity.Recovery
	for after := ""; ; {
		refs, next, err := r.log.List(ctx, "", after, recoverPage)
		if errors.Is(err, entity.ErrDamaged) {
			return nil, fmt.Errorf("list the refs of repository %s, which failed before any was recovered, so recover each by its name: %w", repo, err)
		}
		if err != nil {
			return nil, fmt.Errorf("list the refs of repository %s: %w", repo, err)
		}
		for _, ref := range refs {
			all = append(all, entity.Recovery{Ref: ref.Name})
		}
		if after = next; after == "" {
			break
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%w: the database has no refs of repository %s", entity.ErrNotFound, repo)
	}
	failed := 0
	for i := range all {
		ref := &all[i]
		ref.From, ref.To, ref.Err = r.recover(ctx, ref.Ref)
		if ref.Err != nil {
			failed++
		}
	}
	if failed > 0 {
		return all, fmt.Errorf("%d of the %d refs of repository %s were not recovered", failed, len(all), repo)
	}
	return all, nil
}
