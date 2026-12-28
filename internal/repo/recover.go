package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/behinddwalls/scm/extension/refstore"
)

// Recover moves a ref to the end of its log, which is where it was before the
// database lost its newest moves. See ErrBehind. It returns the versions that
// the ref was at and is at now, which are the same if nothing was lost. Version
// 0 stands for a ref that does not exist.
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
