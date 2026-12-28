package repo

import (
	"context"
	"errors"
	"fmt"
	"io"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/object"
)

// NewChange describes a changeset to create.
type NewChange struct {
	Base    object.ID // zero for a repository's first changeset
	Changes []object.Change
	Message string
	Labels  map[string]string
}

// CreateChangeset records a change on top of its base. No ref points at it
// until it lands.
func (r *Repo) CreateChangeset(ctx context.Context, by Person, n NewChange) (object.ID, object.Changeset, error) {
	fail := func(err error) (object.ID, object.Changeset, error) { return object.ID{}, object.Changeset{}, err }

	for _, reserved := range []string{GitCommitLabel, RebasedFromLabel} {
		if _, ok := n.Labels[reserved]; ok {
			return fail(invalidf("the label %q can only be set by the server", reserved))
		}
	}
	if err := r.requireBlobs(ctx, n.Changes); err != nil {
		return fail(err)
	}
	w := r.writer(ctx)
	c := object.Changeset{Committer: r.signature(by), Message: n.Message, Labels: n.Labels}
	c.Author = c.Committer
	var root object.ID
	if !n.Base.IsZero() {
		if err := w.requested(ctx, object.KindChangeset, n.Base); err != nil {
			return fail(err)
		}
		base, err := w.changeset(ctx, n.Base)
		if err != nil {
			return fail(err)
		}
		c.Parents, root = []object.ID{n.Base}, base.Tree
	}
	var err error
	if c.Tree, c.Changes, err = w.apply(ctx, root, n.Changes); err != nil {
		return fail(err)
	}
	if len(c.Changes) == 0 && !n.Base.IsZero() {
		return fail(invalidf("the changeset changes nothing"))
	}
	id, err := w.saveChangeset(ctx, c)
	if err != nil {
		return fail(err)
	}
	if err := w.flush(); err != nil {
		return fail(err)
	}
	return id, c, nil
}

// requireBlobs checks that the content of every changed file is stored.
func (r *Repo) requireBlobs(ctx context.Context, changes []object.Change) error {
	var ids []object.ID
	seen := map[object.ID]string{}
	for _, c := range changes {
		if _, ok := seen[c.ID]; !ok && !c.Deleted && !c.ID.IsZero() {
			seen[c.ID] = c.Path
			ids = append(ids, c.ID)
		}
	}
	missing, err := r.MissingBlobs(ctx, ids)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return invalidf("the content of %s and %d other files has not been uploaded", seen[missing[0]], len(missing)-1)
	}
	return nil
}

// History lists changesets from id back along first parents, newest first. It
// also returns where to continue, which is zero at the end.
func (r *Repo) History(ctx context.Context, id object.ID, limit int) (ids []object.ID, changesets []object.Changeset, next object.ID, err error) {
	if limit < 1 {
		return nil, nil, object.ID{}, invalidf("limit must be at least 1, not %d", limit)
	}
	s := r.reader()
	if err := s.requested(ctx, object.KindChangeset, id); err != nil {
		return nil, nil, object.ID{}, err
	}
	ids = append(ids, id)
	for len(ids) <= limit { // one more than asked for, to know where to continue
		a, err := s.ancestry(ctx, ids[len(ids)-1])
		if err != nil {
			return nil, nil, object.ID{}, err
		}
		if len(a.Recent) == 0 {
			break
		}
		ids = append(ids, a.Recent...)
	}
	if len(ids) > limit {
		ids, next = ids[:limit], ids[limit]
	}
	changesets = make([]object.Changeset, len(ids))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for i, id := range ids {
		g.Go(func() (err error) {
			changesets[i], err = s.changeset(ctx, id)
			return err
		})
	}
	return ids, changesets, next, g.Wait()
}

// Tree reads one directory by its ID.
func (r *Repo) Tree(ctx context.Context, id object.ID) (object.Tree, error) {
	s := r.reader()
	if err := s.requested(ctx, object.KindTree, id); err != nil {
		return object.Tree{}, err
	}
	return s.tree(ctx, id)
}

// Directory reads the directory at a path in a changeset, and returns its ID
// too. The empty path is the root.
func (r *Repo) Directory(ctx context.Context, c object.Changeset, path string) (object.ID, object.Tree, error) {
	entry, err := r.find(ctx, c, path)
	if err != nil {
		return object.ID{}, object.Tree{}, err
	}
	if entry.Mode != object.ModeDir {
		return object.ID{}, object.Tree{}, invalidf("%s is a file", path)
	}
	tree, err := r.reader().tree(ctx, entry.ID)
	return entry.ID, tree, err
}

// OpenFile opens the file at a path in a changeset. See OpenBlob.
func (r *Repo) OpenFile(ctx context.Context, c object.Changeset, path string) (entry object.Entry, size int64, content io.ReadCloser, err error) {
	fail := func(err error) (object.Entry, int64, io.ReadCloser, error) { return object.Entry{}, 0, nil, err }
	if entry, err = r.find(ctx, c, path); err != nil {
		return fail(err)
	}
	if entry.Mode == object.ModeDir {
		return fail(invalidf("%q is a directory", path))
	}
	size, content, err = r.OpenBlob(ctx, entry.ID)
	if errors.Is(err, ErrNotFound) {
		return fail(damagedf("content %s of file %s is missing", entry.ID, path))
	}
	if err != nil {
		return fail(err)
	}
	return entry, size, content, nil
}

// find returns what is at a path in a changeset.
func (r *Repo) find(ctx context.Context, c object.Changeset, path string) (object.Entry, error) {
	if path != "" {
		if err := object.ValidatePath(path); err != nil {
			return object.Entry{}, invalid(err)
		}
	}
	entry, found, err := r.reader().lookup(ctx, c.Tree, path)
	if err == nil && !found {
		err = fmt.Errorf("path %s: %w", path, ErrNotFound)
	}
	return entry, err
}
