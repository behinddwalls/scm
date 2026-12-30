package controller

import (
	"context"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/entity"
)

// ChangesetController creates changesets and returns them.
type ChangesetController struct{ *shared }

// Create records a change on top of its base. No ref points at it until it lands.
func (c *ChangesetController) Create(ctx context.Context, req entity.CreateChangesetRequest) (entity.Changeset, error) {
	fail := func(err error) (entity.Changeset, error) { return entity.Changeset{}, err }

	r, err := c.open(req.Repo)
	if err != nil {
		return fail(err)
	}
	for _, reserved := range []string{entity.GitCommitLabel, entity.RebasedFromLabel} {
		if _, ok := req.Labels[reserved]; ok {
			return fail(entity.Invalidf("the label %q can only be set by the server", reserved))
		}
	}
	if err := r.requireBlobs(ctx, req.Changes); err != nil {
		return fail(err)
	}
	w := r.objects.Writer(ctx)
	created := object.Changeset{Committer: signature(req.By), Message: req.Message, Labels: req.Labels}
	created.Author = created.Committer
	var root object.ID
	if !req.Base.IsZero() {
		if err := w.Requested(ctx, object.KindChangeset, req.Base); err != nil {
			return fail(err)
		}
		base, err := w.Changeset(ctx, req.Base)
		if err != nil {
			return fail(err)
		}
		created.Parents, root = []object.ID{req.Base}, base.Tree
	}
	if created.Tree, created.Changes, err = w.Apply(ctx, root, req.Changes); err != nil {
		return fail(err)
	}
	if len(created.Changes) == 0 && !req.Base.IsZero() {
		return fail(entity.Invalidf("the changeset changes nothing"))
	}
	id, err := w.SaveChangeset(ctx, created)
	if err != nil {
		return fail(err)
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	return entity.Changeset{ID: id, Changeset: created}, nil
}

// requireBlobs checks that the content of every changed file is stored.
func (r *repo) requireBlobs(ctx context.Context, changes []object.Change) error {
	var ids []object.ID
	seen := map[object.ID]string{}
	for _, c := range changes {
		if _, ok := seen[c.ID]; !ok && !c.Deleted && !c.ID.IsZero() {
			seen[c.ID] = c.Path
			ids = append(ids, c.ID)
		}
	}
	missing, err := r.objects.MissingBlobs(ctx, ids)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return entity.Invalidf("the content of %s and %d other files has not been uploaded", seen[missing[0]], len(missing)-1)
	}
	return nil
}

// Get returns the changeset that a revision stands for. A revision is a changeset
// ID or the name of a ref.
func (c *ChangesetController) Get(ctx context.Context, repo, revision string) (entity.Changeset, error) {
	r, err := c.open(repo)
	if err != nil {
		return entity.Changeset{}, err
	}
	return r.log.Resolve(ctx, revision)
}

// History returns one page of the changesets from a revision back along first
// parents. It also returns where the next page continues, which is zero at the end.
func (c *ChangesetController) History(ctx context.Context, req entity.HistoryRequest) (page []entity.Changeset, next object.ID, err error) {
	r, start, limit, err := c.historyStart(ctx, req)
	if err != nil {
		return nil, object.ID{}, err
	}
	return history(ctx, r.objects.Reader(), start, limit)
}

// maxSearched bounds how many changesets one call of FileHistory reads, so that
// the time a call takes does not depend on how long the history is.
const maxSearched = 16 * objectstore.Parallel

// FileHistory returns those changesets of History that changed the file at a path.
// It also returns where the next page continues, which is zero at the end. Because
// one call searches at most maxSearched changesets, a page can have fewer
// changesets than asked for, or none, before the end.
func (c *ChangesetController) FileHistory(ctx context.Context, req entity.HistoryRequest, path string) (page []entity.Changeset, next object.ID, err error) {
	if err := object.ValidatePath(path); err != nil {
		return nil, object.ID{}, entity.Invalid(err)
	}
	r, next, limit, err := c.historyStart(ctx, req)
	if err != nil {
		return nil, object.ID{}, err
	}
	s := r.objects.Reader()
	for searched := 0; searched < maxSearched && !next.IsZero(); searched += objectstore.Parallel {
		batch, after, err := history(ctx, s, next, objectstore.Parallel)
		if err != nil {
			return nil, object.ID{}, err
		}
		for i, found := range batch {
			if !slices.ContainsFunc(found.Changes, func(ch object.Change) bool { return ch.Path == path }) {
				continue
			}
			page = append(page, found)
			if len(page) == limit {
				if i+1 < len(batch) {
					after = batch[i+1].ID
				}
				return page, after, nil
			}
		}
		next = after
	}
	return page, next, nil
}

// historyStart returns the changeset that a page of history starts at, which
// exists, and how many the page has.
func (c *ChangesetController) historyStart(ctx context.Context, req entity.HistoryRequest) (_ *repo, start object.ID, limit int, err error) {
	fail := func(err error) (*repo, object.ID, int, error) { return nil, object.ID{}, 0, err }
	r, err := c.open(req.Repo)
	if err != nil {
		return fail(err)
	}
	if limit, err = pageSize(req.PageSize); err != nil {
		return fail(err)
	}
	if req.From.IsZero() {
		found, err := r.log.Resolve(ctx, req.Revision)
		if err != nil {
			return fail(err)
		}
		return r, found.ID, limit, nil
	}
	if err := r.objects.Reader().Requested(ctx, object.KindChangeset, req.From); err != nil {
		return fail(err)
	}
	return r, req.From, limit, nil
}

// history returns up to limit changesets from one that exists back along first
// parents, and where to continue, which is zero at the end.
func history(ctx context.Context, s *objectstore.Session, start object.ID, limit int) (page []entity.Changeset, next object.ID, err error) {
	ids := []object.ID{start}
	for len(ids) <= limit { // one more than asked for, to know where to continue
		before, err := s.Ancestors(ctx, ids[len(ids)-1])
		if err != nil {
			return nil, object.ID{}, err
		}
		if len(before) == 0 {
			break
		}
		ids = append(ids, before...)
	}
	if len(ids) > limit {
		ids, next = ids[:limit], ids[limit]
	}
	page = make([]entity.Changeset, len(ids))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(objectstore.Parallel)
	for i, id := range ids {
		g.Go(func() error {
			c, err := s.Changeset(ctx, id)
			page[i] = entity.Changeset{ID: id, Changeset: c}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, object.ID{}, err
	}
	return page, next, nil
}
