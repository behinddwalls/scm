package controller

import (
	"context"
	"errors"
	"fmt"
	"iter"

	"golang.org/x/sync/errgroup"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/entity"
)

// FileController returns the directories and files of changesets.
type FileController struct{ *shared }

// Trees returns directories by their IDs, in the order asked for. It reads a few at
// once, so a caller that has enough can stop. After an error, nothing follows.
func (c *FileController) Trees(ctx context.Context, repo string, ids []object.ID) iter.Seq2[entity.Tree, error] {
	return func(yield func(entity.Tree, error) bool) {
		r, err := c.open(repo)
		if err == nil {
			err = entity.ValidateCount(len(ids))
		}
		rest := ids
		for err == nil && len(rest) > 0 {
			var trees []entity.Tree
			batch := rest[:min(len(rest), objectstore.Parallel)]
			rest = rest[len(batch):]
			trees, err = r.trees(ctx, batch)
			for i := 0; err == nil && i < len(trees); i++ {
				if !yield(trees[i], nil) {
					return
				}
			}
		}
		if err != nil {
			yield(entity.Tree{}, err)
		}
	}
}

func (r *repo) trees(ctx context.Context, ids []object.ID) ([]entity.Tree, error) {
	trees := make([]entity.Tree, len(ids))
	g, ctx := errgroup.WithContext(ctx)
	for i, id := range ids {
		g.Go(func() error {
			s := r.objects.Reader()
			if err := s.Requested(ctx, object.KindTree, id); err != nil {
				return err
			}
			t, err := s.Tree(ctx, id)
			trees[i] = entity.Tree{ID: id, Tree: t}
			return err
		})
	}
	return trees, g.Wait()
}

// Directory returns the directory at a path in a revision, and the changeset that
// the revision stands for. The empty path is the root.
func (c *FileController) Directory(ctx context.Context, repo, revision, path string) (object.ID, entity.Tree, error) {
	fail := func(err error) (object.ID, entity.Tree, error) { return object.ID{}, entity.Tree{}, err }
	r, err := c.open(repo)
	if err != nil {
		return fail(err)
	}
	changeset, entry, err := r.find(ctx, revision, path)
	if err != nil {
		return fail(err)
	}
	if entry.Mode != object.ModeDir {
		return fail(entity.Invalidf("%s is a file", path))
	}
	tree, err := r.objects.Reader().Tree(ctx, entry.ID)
	if err != nil {
		return fail(err)
	}
	return changeset, entity.Tree{ID: entry.ID, Tree: tree}, nil
}

// Read returns the file at a path in a revision, piece by piece. After an error,
// nothing follows.
func (c *FileController) Read(ctx context.Context, repo, revision, path string) iter.Seq2[entity.FilePiece, error] {
	return func(yield func(entity.FilePiece, error) bool) {
		if err := c.read(ctx, repo, revision, path, yield); err != nil {
			yield(entity.FilePiece{}, err)
		}
	}
}

// read returns an error unless yield asked to stop.
func (c *FileController) read(ctx context.Context, repo, revision, path string, yield func(entity.FilePiece, error) bool) error {
	r, err := c.open(repo)
	if err != nil {
		return err
	}
	changeset, entry, err := r.find(ctx, revision, path)
	if err != nil {
		return err
	}
	if entry.Mode == object.ModeDir {
		return entity.Invalidf("%q is a directory", path)
	}
	size, content, err := r.objects.OpenBlob(ctx, entry.ID)
	if errors.Is(err, entity.ErrNotFound) {
		return entity.Damagedf("content %s of file %s is missing", entry.ID, path)
	}
	if err != nil {
		return err
	}
	_, err = pieces(size, content, func(p entity.Piece) bool {
		return yield(entity.FilePiece{Changeset: changeset, Mode: entry.Mode, Blob: entry.ID, Piece: p}, nil)
	})
	return err
}

// find returns what is at a path in a revision, and the changeset that the revision
// stands for.
func (r *repo) find(ctx context.Context, revision, path string) (object.ID, object.Entry, error) {
	c, err := r.log.Resolve(ctx, revision)
	if err != nil {
		return object.ID{}, object.Entry{}, err
	}
	if path != "" {
		if err := object.ValidatePath(path); err != nil {
			return object.ID{}, object.Entry{}, entity.Invalid(err)
		}
	}
	entry, found, err := r.objects.Reader().Lookup(ctx, c.Tree, path)
	if err == nil && !found {
		err = fmt.Errorf("path %s: %w", path, entity.ErrNotFound)
	}
	return c.ID, entry, err
}
