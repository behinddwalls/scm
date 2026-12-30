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

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/cli/core/worktree"
	"github.com/behinddwalls/scm/platform/base/object"
)

// SyncResult says what a sync did.
type SyncResult struct {
	Head object.ID // the changeset that the checkout is at now
	// Updated counts the files that took the new version as it is.
	Updated int
	// Merged lists files whose local edits were combined with the new version.
	Merged []string
	// Conflicts lists files that hold both versions, between markers.
	Conflicts []string
	// Kept lists files that changed on both sides, can't be combined, and were
	// left as they were locally.
	Kept []string
	// Unfolded counts the changesets that became local changes again.
	Unfolded int
}

// then combines the results of two syncs in a row.
func (r SyncResult) then(next SyncResult) SyncResult {
	next.Updated += r.Updated
	next.Merged = union(r.Merged, next.Merged)
	next.Kept = union(r.Kept, next.Kept)
	next.Unfolded += r.Unfolded
	return next
}

func union(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// Sync moves a checkout to the newest changeset of its ref and keeps local
// changes. If that has moved on, changesets that were committed here but have
// not landed become local changes again, on top of it.
func Sync(ctx context.Context, c *remote.Client, w *worktree.Worktree, extraIgnore []byte) (SyncResult, error) {
	if to := w.Checkout().SyncingTo; !to.IsZero() {
		// Finish what was interrupted. Going straight to a newer changeset
		// would mistake files that were already updated for local edits.
		first, err := syncTo(ctx, c, w, to, extraIgnore)
		if err != nil || len(first.Conflicts) > 0 {
			return first, err
		}
		second, err := Sync(ctx, c, w, extraIgnore)
		return first.then(second), err
	}
	if err := checkResolved(w); err != nil {
		return SyncResult{}, err
	}
	at := w.Checkout()
	ref, err := c.Refs.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: at.Repo, Name: at.Ref}))
	if connect.CodeOf(err) == connect.CodeNotFound && at.Unlanded != nil && at.Unlanded.NewRepo() {
		return SyncResult{Head: at.Base}, nil // nothing has landed yet
	}
	if err != nil {
		return SyncResult{}, err
	}
	head, err := object.ParseID(ref.Msg.Ref.GetChangesetId())
	if err != nil {
		return SyncResult{}, err
	}
	if head == at.Base || at.Unlanded != nil && head == at.Unlanded.From {
		return SyncResult{Head: at.Base}, nil
	}
	return syncTo(ctx, c, w, head, extraIgnore)
}

// syncPlan is what has to happen on disk, worked out before anything changes.
type syncPlan struct {
	local  map[string]worktree.File // what is on disk now
	head   map[string]worktree.File
	update []string // files that take the version in head
	remove []string
	merge  []string
	// combined says what the files in merge become. It also has those that an
	// interrupted sync has already written.
	combined map[string]worktree.Combined
	result   SyncResult
}

func syncTo(ctx context.Context, c *remote.Client, w *worktree.Worktree, head object.ID, extraIgnore []byte) (SyncResult, error) {
	at := w.Checkout()
	local := w.Files()
	base := maps.Clone(local)
	if at.Unlanded != nil {
		var err error
		if base, err = filesAt(ctx, c, at.Source, at.Unlanded.From); err != nil {
			return SyncResult{}, err
		}
	}
	found, err := w.Scan(ctx, extraIgnore)
	if err != nil {
		return SyncResult{}, err
	}
	for _, ch := range found.Changes {
		if ch.Kind == worktree.Deleted {
			delete(local, ch.Path)
		} else {
			local[ch.Path] = worktree.File{Mode: ch.Mode, ID: ch.ID}
		}
	}
	headFiles, err := filesAt(ctx, c, at.Source, head)
	if err != nil {
		return SyncResult{}, err
	}

	var before map[string]worktree.Combined
	if !at.SyncingTo.IsZero() {
		before = at.Combined
	}
	p := plan(base, local, headFiles, before)
	p.result.Head = head
	if at.Unlanded != nil {
		p.result.Unfolded = len(at.Unlanded.Changesets)
	}
	if err := p.check(w); err != nil {
		return SyncResult{}, err
	}
	merged, err := p.mergeAll(ctx, c, w, at, base)
	if err != nil {
		return SyncResult{}, err
	}
	if err := w.StartSync(head, p.combined); err != nil {
		return SyncResult{}, err
	}
	if err := p.apply(ctx, c, w, at.Repo, merged); err != nil {
		return SyncResult{}, fmt.Errorf("the sync stopped halfway. Fix this, and run it again before you edit anything: %w", err)
	}
	return p.result, w.Synced()
}

// filesAt lists the files of a changeset that are in the checkout's scope. The
// zero ID has none.
func filesAt(ctx context.Context, c *remote.Client, src worktree.Source, id object.ID) (map[string]worktree.File, error) {
	if id.IsZero() {
		return nil, nil
	}
	resp, err := c.Changesets.GetChangeset(ctx, connect.NewRequest(&scmv1.GetChangesetRequest{Repo: src.Repo, Revision: id.String()}))
	if err != nil {
		return nil, err
	}
	tree, err := object.ParseID(resp.Msg.Changeset.GetTreeId())
	if err != nil {
		return nil, err
	}
	listed, err := c.ListFiles(ctx, src.Repo, tree, src.Scope.HasFolder)
	if err != nil {
		return nil, err
	}
	files := make(map[string]worktree.File, len(listed))
	for p, f := range listed {
		files[p] = worktree.File(f)
	}
	return files, nil
}

// plan compares three versions of every file. A missing file is the zero File.
// If an earlier sync to the same head was interrupted, before is what it was
// going to write into the files that it combined.
func plan(base, local, head map[string]worktree.File, before map[string]worktree.Combined) *syncPlan {
	p := &syncPlan{local: local, head: head, combined: make(map[string]worktree.Combined)}
	all := maps.Clone(base)
	if all == nil {
		all = make(map[string]worktree.File)
	}
	maps.Copy(all, local)
	maps.Copy(all, head)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		b, l, h := base[name], local[name], head[name]
		done, ok := before[name]
		switch {
		case ok && l == done.File:
			// Combining it again could apply the same change twice.
			p.combined[name] = done
		case l == h || b == h:
			// Either there is nothing to do, or the change is only local.
		case b == l && h == worktree.File{}:
			p.remove = append(p.remove, name)
		case b == l:
			p.update = append(p.update, name)
		case isText(l.Mode) && isText(h.Mode) && (isText(b.Mode) || b == worktree.File{}):
			p.merge = append(p.merge, name)
		default:
			p.result.Kept = append(p.result.Kept, name)
		}
	}
	p.result.Updated = len(p.update) + len(p.remove)
	return p
}

func isText(m object.Mode) bool { return m == object.ModeFile || m == object.ModeExecutable }

// check makes sure that the files will fit together on this disk.
func (p *syncPlan) check(w *worktree.Worktree) error {
	after := maps.Clone(p.local)
	for _, name := range p.remove {
		delete(after, name)
	}
	for _, name := range p.update {
		after[name] = p.head[name]
	}
	for name := range after {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, ok := after[dir]; ok {
				return fmt.Errorf("%s is a file on one side and a folder on the other: rename yours, and sync again", dir)
			}
		}
	}
	return w.CheckPaths(slices.Sorted(maps.Keys(after)))
}

// mergeAll combines the files that changed on both sides, in memory. It returns
// their new content by path, without those that can't be combined.
func (p *syncPlan) mergeAll(ctx context.Context, c *remote.Client, w *worktree.Worktree, at worktree.Checkout, base map[string]worktree.File) (map[string]string, error) {
	var ids []object.ID
	for _, name := range p.merge {
		if b, ok := base[name]; ok {
			ids = append(ids, b.ID)
		}
		ids = append(ids, p.head[name].ID)
	}
	slices.SortFunc(ids, func(a, b object.ID) int { return strings.Compare(a.String(), b.String()) })
	contents, err := readBlobs(ctx, c, at.Repo, slices.Compact(ids))
	if err != nil {
		return nil, err
	}
	texts := make(map[string]string)
	for _, name := range p.merge {
		b, l, h := base[name], p.local[name], p.head[name]
		mine, err := readLocal(w, name)
		if err != nil {
			return nil, err
		}
		before, theirs := contents[b.ID], contents[h.ID]
		if before.opaque || mine.opaque || theirs.opaque {
			p.result.Kept = append(p.result.Kept, name)
			continue
		}
		text, conflict := merge(before.text, mine.text, theirs.text, "yours", at.Ref)
		mode := l.Mode
		if l.Mode == b.Mode {
			mode = h.Mode
		}
		texts[name] = text
		p.combined[name] = worktree.Combined{
			File:     worktree.File{Mode: mode, ID: object.Sum(object.KindBlob, []byte(text))},
			Conflict: conflict,
		}
	}
	slices.Sort(p.result.Kept)
	for _, name := range slices.Sorted(maps.Keys(p.combined)) {
		if p.combined[name].Conflict {
			p.result.Conflicts = append(p.result.Conflicts, name)
		} else {
			p.result.Merged = append(p.result.Merged, name)
		}
	}
	return texts, nil
}

// apply changes the files on disk, and then the record of the base. If it is
// interrupted, running the sync again picks up where it stopped.
func (p *syncPlan) apply(ctx context.Context, c *remote.Client, w *worktree.Worktree, repo string, merged map[string]string) error {
	for _, name := range p.remove { // first, because a folder may take its place
		if err := w.Delete(name, p.local[name]); err != nil {
			return err
		}
	}
	err := download(ctx, c, w, repo, p.update, p.head, func(name string, content io.Reader) error {
		return w.Replace(name, p.local[name], p.head[name], content)
	})
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		if err := w.Replace(name, p.local[name], p.combined[name].File, strings.NewReader(merged[name])); err != nil {
			return err
		}
	}
	for name := range w.Files() {
		if _, ok := p.head[name]; !ok {
			w.SetBase(name, worktree.File{})
		}
	}
	for name, f := range p.head {
		w.SetBase(name, f)
	}
	return nil
}

// ErrUnresolved means that files still have both versions of a conflict.
var ErrUnresolved = errors.New("choose between the versions in these files first, and remove the marker lines")

// checkResolved returns ErrUnresolved if files still have both versions.
func checkResolved(w *worktree.Worktree) error {
	if left := Unresolved(w); left != nil {
		return fmt.Errorf("%w:\n  %s", ErrUnresolved, strings.Join(left, "\n  "))
	}
	return nil
}

// Unresolved looks for markers in the files that a sync left them in.
func Unresolved(w *worktree.Worktree) []string {
	var left []string
	combined := w.Checkout().Combined
	for _, name := range slices.Sorted(maps.Keys(combined)) {
		if !combined[name].Conflict {
			continue
		}
		c, err := readLocal(w, name)
		if err != nil {
			continue // deleting or replacing it is a way to resolve it
		}
		if hasMarkers(c.text) {
			left = append(left, name)
		}
	}
	return left
}

// checkNotSyncing makes sure that the files are all of one changeset.
func checkNotSyncing(w *worktree.Worktree) error {
	if !w.Checkout().SyncingTo.IsZero() {
		return errors.New("a sync was interrupted: run \"scm sync\" to finish it first")
	}
	return nil
}
