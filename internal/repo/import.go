package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

// MainRef is the ref that holds a repository's trunk.
const MainRef = "main"

// commitsPerFlush is how many commits are imported before their objects are
// written out. Until then, every directory they touch is held in memory.
const commitsPerFlush = 50

// GitCommit is a commit to import.
type GitCommit struct {
	ID        string   // in lower-case hex
	Parents   []string // git commit IDs
	Changes   []object.Change
	Author    object.Signature
	Committer object.Signature
	Message   string
}

func validGitCommit(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == ""
}

func gitCommitKey(id string) string { return "gitcommit/" + id[:2] + "/" + id }

// ImportedCommits returns the changeset that each git commit was imported as,
// or the zero ID.
func (r *Repo) ImportedCommits(ctx context.Context, commits []string) ([]object.ID, error) {
	for _, id := range commits {
		if !validGitCommit(id) {
			return nil, invalidf("%q is not a full git commit ID", id)
		}
	}
	ids := make([]object.ID, len(commits))
	s := r.reader()
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for i, commit := range commits {
		g.Go(func() error {
			content, err := s.load(ctx, gitCommitKey(commit))
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := ids[i].UnmarshalText(content); err != nil {
				return damagedf("changeset of git commit %s: %v", commit, err)
			}
			return nil
		})
	}
	return ids, g.Wait()
}

// ImportCommits creates a changeset for each commit and records which is which.
// Parents must come before their children, or have been imported before.
//
// A commit always becomes the same changeset, so importing it again, even at
// the same time, is harmless. If this fails, some of the commits may have been
// imported.
func (r *Repo) ImportCommits(ctx context.Context, commits []GitCommit) ([]object.ID, error) {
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
	found, err := r.ImportedCommits(ctx, names)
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
func (r *Repo) importBatch(ctx context.Context, commits []GitCommit, known map[string]object.ID) error {
	objects := r.writer(ctx)
	var created []string
	for _, c := range commits {
		if !known[c.ID].IsZero() {
			continue
		}
		id, err := objects.importCommit(ctx, c, known)
		if err != nil {
			return fmt.Errorf("git commit %s: %w", c.ID, err)
		}
		known[c.ID] = id
		created = append(created, c.ID)
	}
	// A record promises that its changeset is complete, so it comes last.
	if err := objects.flush(); err != nil {
		return err
	}
	records := r.writer(ctx)
	for _, commit := range created {
		records.save(gitCommitKey(commit), []byte(known[commit].String()))
	}
	return records.flush()
}

func (s *session) importCommit(ctx context.Context, g GitCommit, known map[string]object.ID) (object.ID, error) {
	c := object.Changeset{
		Author:    g.Author,
		Committer: g.Committer,
		Message:   g.Message,
		Labels:    map[string]string{GitCommitLabel: g.ID},
	}
	for _, p := range g.Parents {
		id := known[p]
		if id.IsZero() {
			return object.ID{}, invalidf("parent %s has not been imported", p)
		}
		c.Parents = append(c.Parents, id)
	}
	var root object.ID
	if len(c.Parents) > 0 {
		parent, err := s.changeset(ctx, c.Parents[0])
		if err != nil {
			return object.ID{}, err
		}
		root = parent.Tree
	}
	var err error
	if c.Tree, c.Changes, err = s.apply(ctx, root, g.Changes); err != nil {
		return object.ID{}, err
	}
	return s.saveChangeset(ctx, c)
}

// FinishImport points the ref git/<branch> at an imported commit. With
// updateMain it moves main there too, unless something else has landed on it.
// It returns main's current state, whose Changeset is zero if there is no main.
//
// Main moves first. If the server stops in between, repeating the call finds
// main already in place and moves the other ref.
func (r *Repo) FinishImport(ctx context.Context, by Person, branch, commit string, updateMain bool) (git, main refstore.Ref, err error) {
	fail := func(err error) (refstore.Ref, refstore.Ref, error) { return refstore.Ref{}, refstore.Ref{}, err }

	name := ImportPrefix + branch
	if err := refstore.ValidateName(name); err != nil {
		return fail(invalid(err))
	}
	ids, err := r.ImportedCommits(ctx, []string{commit})
	if err != nil {
		return fail(err)
	}
	head := ids[0]
	if head.IsZero() {
		return fail(invalidf("git commit %s has not been imported", commit))
	}
	if updateMain {
		main, err = r.moveRef(ctx, by, MainRef, "import", func(current refstore.Ref) (object.ID, error) {
			if current.Changeset.IsZero() {
				return head, nil
			}
			c, err := r.reader().changeset(ctx, current.Changeset)
			if err != nil {
				return object.ID{}, err
			}
			if _, imported := c.Labels[GitCommitLabel]; !imported {
				return current.Changeset, nil
			}
			return head, nil
		})
	} else if main, err = r.Ref(ctx, MainRef); errors.Is(err, ErrNotFound) {
		main, err = refstore.Ref{}, nil
	}
	if err != nil {
		return fail(err)
	}
	git, err = r.moveRef(ctx, by, name, "import", func(refstore.Ref) (object.ID, error) { return head, nil })
	if err != nil {
		return fail(err)
	}
	return git, main, nil
}
