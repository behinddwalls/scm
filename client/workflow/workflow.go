// Package workflow has the steps behind the commands that work on a checkout.
// It joins the worktree, which knows only the disk, with the remote, which
// knows only the server.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/client/remote"
	"github.com/behinddwalls/scm/client/worktree"
	"github.com/behinddwalls/scm/object"
)

// CheckoutOptions says what to check out, and where to.
type CheckoutOptions struct {
	worktree.Source
	Dir string // must be empty or not exist
	// Create starts a new repository in place of reading one.
	Create bool
}

// CheckoutResult describes a finished checkout.
type CheckoutResult struct {
	Changeset object.ID // zero in a new repository
	Files     int
}

// Checkout writes the files of a ref's newest changeset to a folder. If it
// fails, it removes what it wrote.
func Checkout(ctx context.Context, c *remote.Client, o CheckoutOptions) (_ CheckoutResult, err error) {
	base, files, err := resolve(ctx, c, o)
	if err != nil {
		return CheckoutResult{}, err
	}
	w, err := worktree.Create(o.Dir, o.Source, base)
	if err != nil {
		return CheckoutResult{}, err
	}
	if err := fill(ctx, c, o.Repo, w, files); err != nil {
		return CheckoutResult{}, errors.Join(err, w.Abandon())
	}
	defer w.Close()
	return CheckoutResult{Changeset: base, Files: len(files)}, nil
}

// resolve finds the changeset that a checkout starts from, and lists its files.
func resolve(ctx context.Context, c *remote.Client, o CheckoutOptions) (object.ID, map[string]worktree.File, error) {
	var none object.ID
	if o.Create {
		exists, err := repoExists(ctx, c, o.Repo)
		if err == nil && exists {
			err = fmt.Errorf("the repository %q already exists", o.Repo)
		}
		return none, nil, err
	}
	ref, err := c.Refs.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: o.Repo, Name: o.Ref}))
	if connect.CodeOf(err) == connect.CodeNotFound {
		return none, nil, fmt.Errorf("there is no repository %q with a branch %q", o.Repo, o.Ref)
	}
	if err != nil {
		return none, nil, err
	}
	base, err := object.ParseID(ref.Msg.Ref.GetChangesetId())
	if err != nil {
		return none, nil, err
	}
	files, err := filesAt(ctx, c, o.Source, base)
	if err != nil {
		return none, nil, err
	}
	for _, folder := range o.Scope {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(files)), func(p string) bool { return strings.HasPrefix(p, folder+"/") }) {
			return none, nil, fmt.Errorf("there is no folder %q in %s", folder, o.Repo)
		}
	}
	return base, files, nil
}

// repoExists reports whether a repository has any refs, which is what makes it
// exist.
func repoExists(ctx context.Context, c *remote.Client, repo string) (bool, error) {
	resp, err := c.Refs.ListRefs(ctx, connect.NewRequest(&scmv1.ListRefsRequest{Repo: repo, PageSize: 1}))
	if connect.CodeOf(err) == connect.CodeNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(resp.Msg.Refs) > 0, nil
}

func fill(ctx context.Context, c *remote.Client, repo string, w *worktree.Worktree, files map[string]worktree.File) error {
	paths := slices.Sorted(maps.Keys(files))
	if err := w.CheckPaths(paths); err != nil {
		return err
	}
	err := download(ctx, c, w, repo, paths, files, func(p string, content io.Reader) error {
		return w.Write(p, files[p].Mode, files[p].ID, content)
	})
	if err != nil {
		return err
	}
	return w.Finish()
}

// download gets the content of files and passes it to write, which must put it
// on disk. Files with the same content are fetched once, and then copied.
func download(ctx context.Context, c *remote.Client, w *worktree.Worktree, repo string, paths []string, files map[string]worktree.File, write func(path string, content io.Reader) error) error {
	pathsByID := make(map[object.ID][]string)
	var ids []object.ID
	for _, p := range paths {
		id := files[p].ID
		if pathsByID[id] == nil {
			ids = append(ids, id)
		}
		pathsByID[id] = append(pathsByID[id], p)
	}
	return c.Download(ctx, repo, ids, func(id object.ID, content io.Reader) error {
		same := pathsByID[id]
		if err := write(same[0], content); err != nil {
			return err
		}
		for _, p := range same[1:] {
			r, err := w.OpenFile(same[0])
			if err != nil {
				return err
			}
			err = write(p, r)
			r.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrNothingToCommit means that no file differs from the base changeset.
var ErrNothingToCommit = errors.New("nothing has changed, so there is nothing to commit")

// CommitResult describes a new changeset.
type CommitResult struct {
	Changeset object.ID
	Found     worktree.Result // what was committed, and what could not be
}

// Commit records every local change as a changeset on the server. The checkout
// then has it as its base. No ref includes the changeset until Land.
func Commit(ctx context.Context, c *remote.Client, w *worktree.Worktree, message string, extraIgnore []byte) (CommitResult, error) {
	if err := checkNotSyncing(w); err != nil {
		return CommitResult{}, err
	}
	if err := checkResolved(w); err != nil {
		return CommitResult{}, err
	}
	found, err := w.Scan(ctx, extraIgnore)
	if err != nil {
		return CommitResult{}, err
	}
	if len(found.Changes) == 0 {
		return CommitResult{Found: found}, ErrNothingToCommit
	}

	at := w.Checkout()
	if err := checkHidden(ctx, c, at, found.Changes); err != nil {
		return CommitResult{}, err
	}
	req := &scmv1.CreateChangesetRequest{Repo: at.Repo, BaseId: at.Base.String(), Message: message}
	var blobs []remote.Blob
	for _, ch := range found.Changes {
		if ch.Kind == worktree.Deleted {
			req.Changes = append(req.Changes, &scmv1.Change{Path: ch.Path, Deleted: true})
			continue
		}
		req.Changes = append(req.Changes, &scmv1.Change{Path: ch.Path, Mode: scmv1.Mode(ch.Mode), BlobId: ch.ID.String()})
		blobs = append(blobs, remote.Blob{
			ID: ch.ID, Size: ch.Size, Name: ch.Path,
			Open: func() (io.ReadCloser, error) { return w.OpenFile(ch.Path) },
		})
	}
	if err := c.Upload(ctx, at.Repo, blobs); err != nil {
		return CommitResult{}, err
	}
	resp, err := c.Changesets.CreateChangeset(ctx, connect.NewRequest(req))
	if err != nil {
		return CommitResult{}, err
	}
	id, err := object.ParseID(resp.Msg.Changeset.GetId())
	if err != nil {
		return CommitResult{}, err
	}

	if err := w.Committed(id, found.Changes, uuid.NewString()); err != nil {
		return CommitResult{}, err
	}
	return CommitResult{Changeset: id, Found: found}, nil
}

// checkHidden makes sure that no new file takes the place of a folder that was
// left out of a partial checkout. The server would take it as a wish to delete
// everything in that folder.
func checkHidden(ctx context.Context, c *remote.Client, at worktree.Checkout, changes []worktree.Change) error {
	if at.Base.IsZero() {
		return nil
	}
	folders := make(map[string]map[string]scmv1.Mode) // names and modes by folder
	for _, ch := range changes {
		dir, name := path.Split(ch.Path)
		dir = strings.TrimSuffix(dir, "/")
		if ch.Kind != worktree.Added || at.Scope.HasAllOf(ch.Path) {
			continue
		}
		if folders[dir] == nil {
			folders[dir] = make(map[string]scmv1.Mode)
			resp, err := c.Files.ListDirectory(ctx, connect.NewRequest(&scmv1.ListDirectoryRequest{
				Repo: at.Repo, Revision: at.Base.String(), Path: dir,
			}))
			if err != nil && connect.CodeOf(err) != connect.CodeNotFound {
				return err
			}
			if err == nil {
				for _, e := range resp.Msg.Tree.GetEntries() {
					folders[dir][e.Name] = e.Mode
				}
			}
		}
		if folders[dir][name] == scmv1.Mode_MODE_DIRECTORY {
			return fmt.Errorf("the repository has a folder %s, which you did not check out: give your new file another name", ch.Path)
		}
	}
	return nil
}

// ErrNothingToLand means that every changeset made here has landed.
var ErrNothingToLand = errors.New("there is nothing to land: commit your changes first")

// ConflictError means that nothing landed, because others changed the same
// files after the checkout's base.
type ConflictError struct {
	Ref   string
	Paths []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("nothing landed, because these files also changed on %s since your checkout:\n  %s\nRun \"scm sync\" to bring them together, then commit and land again.", e.Ref, strings.Join(e.Paths, "\n  "))
}

// LandResult describes changesets that are now part of the checkout's ref.
type LandResult struct {
	Changesets []object.ID // as they were committed here, oldest first
	// Head is the last of them as it landed. It has another ID if the server
	// had to put the changesets on top of someone else's.
	Head object.ID
}

// Land moves the checkout's ref to include everything committed here. Either
// all of it lands or nothing does.
func Land(ctx context.Context, c *remote.Client, w *worktree.Worktree) (LandResult, error) {
	if err := checkNotSyncing(w); err != nil {
		return LandResult{}, err
	}
	at := w.Checkout()
	if at.Unlanded == nil {
		return LandResult{}, ErrNothingToLand
	}
	head, err := land(ctx, c, at)
	if err != nil {
		return LandResult{}, err
	}
	return LandResult{Changesets: at.Unlanded.Changesets, Head: head}, w.Landed()
}

// land sends the newest changeset, and the server brings along those before it.
// It returns the changeset that the ref then points to.
func land(ctx context.Context, c *remote.Client, at worktree.Checkout) (object.ID, error) {
	if !at.Unlanded.NewRepo() {
		return moveRef(ctx, c, at)
	}
	err := createRef(ctx, c, at)
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		return at.Base, err
	}
	// Either an earlier try created the ref and its reply was lost, or someone
	// else created the repository. In the first case the ref has our first
	// changeset, and can take the rest like any other. In the second, the
	// server refuses, because the two share no history.
	head, err := moveRef(ctx, c, at)
	if refused, ok := errors.AsType[*connect.Error](err); ok && refused.Code() == connect.CodeInvalidArgument {
		return head, fmt.Errorf("the repository %q exists by now, and can't take your changesets: %s", at.Repo, refused.Message())
	}
	return head, err
}

func createRef(ctx context.Context, c *remote.Client, at worktree.Checkout) error {
	return retry(ctx, func() error {
		_, err := c.Refs.CreateRef(ctx, connect.NewRequest(&scmv1.CreateRefRequest{Repo: at.Repo, Name: at.Ref, ChangesetId: at.Base.String()}))
		return err
	})
}

func moveRef(ctx context.Context, c *remote.Client, at worktree.Checkout) (object.ID, error) {
	var resp *connect.Response[scmv1.LandResponse]
	err := retry(ctx, func() (err error) {
		resp, err = c.Refs.Land(ctx, connect.NewRequest(&scmv1.LandRequest{
			Repo: at.Repo, Ref: at.Ref, ChangesetId: at.Base.String(), RequestId: at.Unlanded.RequestID,
		}))
		return err
	})
	if err != nil {
		return object.ID{}, err
	}
	switch r := resp.Msg.Result.(type) {
	case *scmv1.LandResponse_Landed:
		return object.ParseID(r.Landed.GetChangesetId())
	case *scmv1.LandResponse_Conflict:
		return object.ID{}, &ConflictError{Ref: at.Ref, Paths: r.Conflict.GetPaths()}
	}
	return object.ID{}, errors.New("the server gave an answer that this version of scm does not know")
}

// retryDelays are the pauses between tries.
var retryDelays = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, time.Second, 2 * time.Second}

// retry repeats a call that the server says may work later. The call must be
// safe to repeat.
func retry(ctx context.Context, call func() error) error {
	for _, delay := range retryDelays {
		err := call()
		if code := connect.CodeOf(err); err == nil || code != connect.CodeAborted && code != connect.CodeUnavailable {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return call()
}
