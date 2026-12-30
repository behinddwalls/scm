package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// ImportController turns git commits into changesets.
type ImportController struct{ *shared }

// commitsPerFlush is how many commits are imported before their objects are
// written out. Until then, every directory they touch is held in memory.
const commitsPerFlush = 50

func validGitCommit(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == ""
}

func gitCommitKey(id string) string { return "gitcommit/" + id[:2] + "/" + id }

// Find returns the changeset that each git commit was imported as, or the zero ID.
func (c *ImportController) Find(ctx context.Context, repo string, commits []string) ([]object.ID, error) {
	r, err := c.open(repo)
	if err != nil {
		return nil, err
	}
	if err := entity.ValidateCount(len(commits)); err != nil {
		return nil, err
	}
	return r.imported(ctx, commits)
}

func (r *repo) imported(ctx context.Context, commits []string) ([]object.ID, error) {
	for _, id := range commits {
		if !validGitCommit(id) {
			return nil, entity.Invalidf("%q is not a full git commit ID", id)
		}
	}
	ids := make([]object.ID, len(commits))
	s := r.objects.Reader()
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(objectstore.Parallel)
	for i, commit := range commits {
		g.Go(func() error {
			content, err := s.Load(ctx, gitCommitKey(commit))
			if errors.Is(err, entity.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := ids[i].UnmarshalText(content); err != nil {
				return entity.Damagedf("changeset of git commit %s: %v", commit, err)
			}
			return nil
		})
	}
	return ids, g.Wait()
}

// Commits creates a changeset for each commit and records which is which.
// Parents must come before their children, or have been imported before.
//
// A commit always becomes the same changeset, so importing it again, even at
// the same time, is harmless. If this fails, some of the commits may have been
// imported.
func (c *ImportController) Commits(ctx context.Context, repo string, commits []entity.GitCommit) ([]object.ID, error) {
	r, err := c.open(repo)
	if err != nil {
		return nil, err
	}
	if err := entity.ValidateCount(len(commits)); err != nil {
		return nil, err
	}
	// Look up the commits and all their parents at once.
	var names []string
	known := map[string]object.ID{}
	add := func(id string) {
		if _, ok := known[id]; !ok {
			known[id] = object.ID{}
			names = append(names, id)
		}
	}
	var changes []object.Change
	for _, c := range commits {
		add(c.ID)
		for _, p := range c.Parents {
			add(p)
		}
		changes = append(changes, c.Changes...)
	}
	found, err := r.imported(ctx, names)
	if err != nil {
		return nil, err
	}
	for i, name := range names {
		known[name] = found[i]
	}
	if err := r.requireBlobs(ctx, changes); err != nil {
		return nil, err
	}

	for batch := range slices.Chunk(commits, commitsPerFlush) {
		if err := r.importBatch(ctx, batch, known); err != nil {
			return nil, err
		}
	}
	ids := make([]object.ID, len(commits))
	for i, c := range commits {
		ids[i] = known[c.ID]
	}
	return ids, nil
}

// importBatch imports the commits that are not in known yet, and adds them.
func (r *repo) importBatch(ctx context.Context, commits []entity.GitCommit, known map[string]object.ID) error {
	w := r.objects.Writer(ctx)
	var created []string
	for _, c := range commits {
		if !known[c.ID].IsZero() {
			continue
		}
		id, err := importCommit(ctx, w, c, known)
		if err != nil {
			return fmt.Errorf("git commit %s: %w", c.ID, err)
		}
		known[c.ID] = id
		created = append(created, c.ID)
	}
	// A record promises that its changeset is complete, so it comes last.
	if err := w.Flush(); err != nil {
		return err
	}
	records := r.objects.Writer(ctx)
	for _, commit := range created {
		records.Save(gitCommitKey(commit), []byte(known[commit].String()))
	}
	return records.Flush()
}

func importCommit(ctx context.Context, s *objectstore.Session, g entity.GitCommit, known map[string]object.ID) (object.ID, error) {
	c := object.Changeset{
		Author:    g.Author,
		Committer: g.Committer,
		Message:   g.Message,
		Labels:    map[string]string{entity.GitCommitLabel: g.ID},
	}
	for _, p := range g.Parents {
		id := known[p]
		if id.IsZero() {
			return object.ID{}, entity.Invalidf("parent %s has not been imported", p)
		}
		c.Parents = append(c.Parents, id)
	}
	var root object.ID
	if len(c.Parents) > 0 {
		parent, err := s.Changeset(ctx, c.Parents[0])
		if err != nil {
			return object.ID{}, err
		}
		root = parent.Tree
	}
	var err error
	if c.Tree, c.Changes, err = s.Apply(ctx, root, g.Changes); err != nil {
		return object.ID{}, err
	}
	return s.SaveChangeset(ctx, c)
}

// Finish points the ref git/<branch> at an imported commit, and returns that ref.
// If asked to, it moves main there too, unless something else has landed on it.
// It also returns main as it is now, whose Changeset is zero if there is no main.
//
// Main moves first. If the server stops in between, repeating the call finds
// main already in place and moves the other ref.
func (c *ImportController) Finish(ctx context.Context, req entity.FinishImportRequest) (git, main entity.Ref, err error) {
	fail := func(err error) (entity.Ref, entity.Ref, error) { return entity.Ref{}, entity.Ref{}, err }

	r, err := c.open(req.Repo)
	if err != nil {
		return fail(err)
	}
	name := entity.ImportPrefix + req.Branch
	if err := refstore.ValidateName(name); err != nil {
		return fail(entity.Invalid(err))
	}
	ids, err := r.imported(ctx, []string{req.Commit})
	if err != nil {
		return fail(err)
	}
	head := ids[0]
	if head.IsZero() {
		return fail(entity.Invalidf("git commit %s has not been imported", req.Commit))
	}
	if req.UpdateMain {
		main, err = r.log.Move(ctx, req.By, entity.MainRef, "import", func(current entity.Ref) (object.ID, error) {
			if current.Changeset.IsZero() {
				return head, nil
			}
			c, err := r.objects.Reader().Changeset(ctx, current.Changeset)
			if err != nil {
				return object.ID{}, err
			}
			if _, imported := c.Labels[entity.GitCommitLabel]; !imported {
				return current.Changeset, nil
			}
			return head, nil
		})
	} else if main, err = r.log.Ref(ctx, entity.MainRef); errors.Is(err, entity.ErrNotFound) {
		main, err = entity.Ref{}, nil
	}
	if err != nil {
		return fail(err)
	}
	git, err = r.log.Move(ctx, req.By, name, "import", func(entity.Ref) (object.ID, error) { return head, nil })
	if err != nil {
		return fail(err)
	}
	return git, main, nil
}
