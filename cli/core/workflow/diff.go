package workflow

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/aymanbagabas/go-udiff"

	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/cli/core/worktree"
	"github.com/behinddwalls/scm/platform/base/object"
)

// Within returns the changes to these files, and to files in these folders. An
// empty list, or "." in it, means all of them.
func Within(changes []worktree.Change, paths []string) []worktree.Change {
	if len(paths) == 0 {
		return changes
	}
	var some []worktree.Change
	for _, c := range changes {
		for _, p := range paths {
			if p == "." || c.Path == p || strings.HasPrefix(c.Path, p+"/") {
				some = append(some, c)
				break
			}
		}
	}
	return some
}

// maxDiffSize is the largest file whose lines are compared.
const maxDiffSize = 10 << 20

// diffGroup is how many files are compared at a time. Their old versions are in
// memory together.
const diffGroup = 50

// Diff writes local changes as a patch in git's format. It returns the files
// for which the patch only says that they differ, because they are binary or
// too large.
func Diff(ctx context.Context, c *remote.Client, w *worktree.Worktree, changes []worktree.Change, out io.Writer) (leftOut []string, err error) {
	for group := range slices.Chunk(changes, diffGroup) {
		some, err := diffFiles(ctx, c, w, group, out)
		if err != nil {
			return nil, err
		}
		leftOut = append(leftOut, some...)
	}
	return leftOut, nil
}

func diffFiles(ctx context.Context, c *remote.Client, w *worktree.Worktree, changes []worktree.Change, out io.Writer) (leftOut []string, err error) {
	var ids []object.ID
	seen := make(map[object.ID]bool)
	for _, ch := range changes {
		// A change of mode alone needs no content.
		if ch.Kind != worktree.Added && ch.ID != ch.BaseID && !seen[ch.BaseID] {
			seen[ch.BaseID] = true
			ids = append(ids, ch.BaseID)
		}
	}
	base, err := readBlobs(ctx, c, w.Checkout().Repo, ids)
	if err != nil {
		return nil, err
	}
	for _, ch := range changes {
		var now content
		if ch.Kind != worktree.Deleted {
			if now, err = readLocal(w, ch.Path); err != nil {
				return nil, err
			}
		}
		if ch.ID != ch.BaseID && (now.opaque || base[ch.BaseID].opaque) {
			leftOut = append(leftOut, ch.Path)
		}
		for _, part := range splitLinkChange(ch) {
			if err := writePatch(out, part, base[part.BaseID], now); err != nil {
				return nil, err
			}
		}
	}
	return leftOut, nil
}

// content is a file's text, or the fact that its lines can't be compared.
type content struct {
	text   string
	opaque bool // binary or too large
}

func readContent(r io.Reader) (content, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxDiffSize+1))
	if err != nil {
		return content{}, err
	}
	if len(b) > maxDiffSize || bytes.IndexByte(b, 0) >= 0 {
		_, err := io.Copy(io.Discard, r)
		return content{opaque: true}, err
	}
	return content{text: string(b)}, nil
}

func readLocal(w *worktree.Worktree, name string) (content, error) {
	r, err := w.OpenFile(name)
	if err != nil {
		return content{}, err
	}
	defer r.Close()
	return readContent(r)
}

// readBlobs fetches files to compare with.
func readBlobs(ctx context.Context, c *remote.Client, repo string, ids []object.ID) (map[object.ID]content, error) {
	contents := make(map[object.ID]content, len(ids))
	var mu sync.Mutex
	err := c.Download(ctx, repo, ids, func(id object.ID, r io.Reader) error {
		got, err := readContent(r)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		contents[id] = got
		return nil
	})
	return contents, err
}

func gitMode(m object.Mode) string {
	switch m {
	case object.ModeExecutable:
		return "100755"
	case object.ModeSymlink:
		return "120000"
	}
	return "100644"
}

// splitLinkChange turns a file that became a link, or the reverse, into a
// deletion and an addition, because a patch can't change one into the other.
func splitLinkChange(ch worktree.Change) []worktree.Change {
	if ch.Kind != worktree.Modified || (ch.Mode == object.ModeSymlink) == (ch.BaseMode == object.ModeSymlink) {
		return []worktree.Change{ch}
	}
	return []worktree.Change{
		{Path: ch.Path, Kind: worktree.Deleted, BaseMode: ch.BaseMode, BaseID: ch.BaseID},
		{Path: ch.Path, Kind: worktree.Added, Mode: ch.Mode, ID: ch.ID, Size: ch.Size},
	}
}

func writePatch(out io.Writer, ch worktree.Change, before, after content) error {
	oldName, newName := patchName("a/"+ch.Path), patchName("b/"+ch.Path)
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git %s %s\n", oldName, newName)
	switch {
	case ch.Kind == worktree.Added:
		fmt.Fprintf(&b, "new file mode %s\n", gitMode(ch.Mode))
		oldName = "/dev/null"
	case ch.Kind == worktree.Deleted:
		fmt.Fprintf(&b, "deleted file mode %s\n", gitMode(ch.BaseMode))
		newName = "/dev/null"
	case ch.Mode != ch.BaseMode:
		fmt.Fprintf(&b, "old mode %s\nnew mode %s\n", gitMode(ch.BaseMode), gitMode(ch.Mode))
	}
	switch {
	case ch.ID == ch.BaseID:
	case before.opaque || after.opaque:
		fmt.Fprintf(&b, "Binary files %s and %s differ\n", oldName, newName)
	default:
		if ch.Kind == worktree.Added {
			before = content{}
		}
		if ch.Kind == worktree.Deleted {
			after = content{}
		}
		b.WriteString(udiff.Unified(oldName, newName, before.text, after.text))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// patchName quotes a name with unusual characters, as git does.
func patchName(name string) string {
	var b strings.Builder
	quoted := false
	for _, c := range []byte(name) {
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
			quoted = true
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
			quoted = true
		default:
			b.WriteByte(c)
		}
	}
	if !quoted {
		return name
	}
	return `"` + b.String() + `"`
}
