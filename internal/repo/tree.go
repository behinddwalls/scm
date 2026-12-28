package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/behinddwalls/scm/object"
)

// pathError means that a change does not fit the tree it is applied to.
type pathError struct {
	path   string
	reason string
}

func (e *pathError) Error() string { return fmt.Sprintf("%s: %s", e.path, e.reason) }
func (e *pathError) Unwrap() error { return ErrInvalid }

// lookup finds the entry at a path. The empty path is the root directory.
func (s *session) lookup(ctx context.Context, root object.ID, path string) (entry object.Entry, found bool, err error) {
	entry = object.Entry{Mode: object.ModeDir, ID: root}
	if path == "" {
		return entry, true, nil
	}
	for name := range strings.SplitSeq(path, "/") {
		if entry.Mode != object.ModeDir {
			return object.Entry{}, false, nil
		}
		tree, err := s.tree(ctx, entry.ID)
		if err != nil {
			return object.Entry{}, false, err
		}
		i, ok := findEntry(tree, name)
		if !ok {
			return object.Entry{}, false, nil
		}
		entry = tree.Entries[i]
	}
	return entry, true, nil
}

func findEntry(t object.Tree, name string) (int, bool) {
	return slices.BinarySearchFunc(t.Entries, name, func(e object.Entry, name string) int {
		return strings.Compare(e.Name, name)
	})
}

// node is a set of changes arranged as a tree. A node can hold both a change
// and children when a file is replaced by a directory or the reverse.
type node struct {
	change   *object.Change
	children map[string]*node
}

func arrange(changes []object.Change) (*node, error) {
	root := &node{}
	for _, c := range changes {
		if err := object.ValidatePath(c.Path); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		switch {
		case c.Deleted && (c.Mode != 0 || !c.ID.IsZero()):
			return nil, &pathError{c.Path, "is deleted, so it can't have a mode or content"}
		case !c.Deleted && (c.Mode < object.ModeFile || c.Mode > object.ModeSymlink):
			return nil, &pathError{c.Path, "has no valid mode"}
		case !c.Deleted && c.ID.IsZero():
			return nil, &pathError{c.Path, "has no content"}
		}
		n := root
		for name := range strings.SplitSeq(c.Path, "/") {
			child := n.children[name]
			if child == nil {
				child = &node{}
				if n.children == nil {
					n.children = map[string]*node{}
				}
				n.children[name] = child
			}
			n = child
		}
		if n.change != nil {
			return nil, &pathError{c.Path, "is changed twice"}
		}
		n.change = &c
	}
	return root, nil
}

// apply makes changes to the tree at root, which is zero for an empty
// repository. It returns the new root, and the changes that had an effect:
// sorted, without those that change nothing, and with a deletion for each file
// that went because its directory became a file.
func (s *session) apply(ctx context.Context, root object.ID, changes []object.Change) (object.ID, []object.Change, error) {
	arranged, err := arrange(changes)
	if err != nil {
		return object.ID{}, nil, err
	}
	var effective []object.Change
	id, empty, err := s.applyNode(ctx, root, "", arranged, &effective)
	if err != nil {
		return object.ID{}, nil, err
	}
	if empty {
		// Only the root may be an empty directory.
		if id, err = s.saveTree(object.Tree{}); err != nil {
			return object.ID{}, nil, err
		}
	}
	slices.SortFunc(effective, func(a, b object.Change) int { return strings.Compare(a.Path, b.Path) })
	return id, effective, nil
}

func (s *session) applyNode(ctx context.Context, dir object.ID, prefix string, n *node, effective *[]object.Change) (id object.ID, empty bool, err error) {
	var old object.Tree
	if !dir.IsZero() {
		if old, err = s.tree(ctx, dir); err != nil {
			return object.ID{}, false, err
		}
	}
	if len(n.children) == 0 {
		return dir, len(old.Entries) == 0, nil
	}
	entries := make(map[string]object.Entry, len(old.Entries)+len(n.children))
	for _, e := range old.Entries {
		entries[e.Name] = e
	}
	for name, child := range n.children {
		path := prefix + name
		entry, exists := entries[name]
		entry, exists, err = s.applyEntry(ctx, entry, exists, path, child, effective)
		if err != nil {
			return object.ID{}, false, err
		}
		if exists {
			entry.Name = name
			entries[name] = entry
		} else {
			delete(entries, name)
		}
	}
	if len(entries) == 0 {
		return object.ID{}, true, nil
	}
	tree := object.Tree{Entries: make([]object.Entry, 0, len(entries))}
	for _, e := range entries {
		tree.Entries = append(tree.Entries, e)
	}
	slices.SortFunc(tree.Entries, func(a, b object.Entry) int { return strings.Compare(a.Name, b.Name) })
	id, err = s.saveTree(tree)
	return id, false, err
}

// applyEntry works out what one name becomes.
func (s *session) applyEntry(ctx context.Context, entry object.Entry, exists bool, path string, n *node, effective *[]object.Change) (object.Entry, bool, error) {
	isDir := exists && entry.Mode == object.ModeDir
	switch c := n.change; {
	case c != nil && !c.Deleted:
		// The path becomes a file. Below it there can only be deletions.
		if below := firstWrite(n); below != "" {
			return entry, false, &pathError{below, "is inside a path that is a file"}
		}
		if isDir {
			if err := s.deleteAll(ctx, entry.ID, path, effective); err != nil {
				return entry, false, err
			}
		}
		if !exists || entry.Mode != c.Mode || entry.ID != c.ID {
			*effective = append(*effective, *c)
		}
		return object.Entry{Mode: c.Mode, ID: c.ID}, true, nil

	case c != nil && isDir:
		return entry, false, &pathError{path, "is a directory, so its files must be deleted instead"}

	case c != nil: // deleted, which has no effect if it doesn't exist
		if exists {
			*effective = append(*effective, *c)
		}
		entry, exists = object.Entry{}, false

	case exists && !isDir:
		if firstWrite(n) != "" {
			return entry, false, &pathError{path, "is a file, so nothing can be inside it"}
		}
		return entry, true, nil // deletes paths that don't exist
	}
	if len(n.children) == 0 {
		return entry, exists, nil
	}
	id, empty, err := s.applyNode(ctx, entry.ID, path+"/", n, effective)
	return object.Entry{Mode: object.ModeDir, ID: id}, !empty, err
}

// firstWrite returns the path of a change below n that is not a deletion.
func firstWrite(n *node) string {
	for _, child := range n.children {
		if child.change != nil && !child.change.Deleted {
			return child.change.Path
		}
		if path := firstWrite(child); path != "" {
			return path
		}
	}
	return ""
}

func (s *session) deleteAll(ctx context.Context, dir object.ID, path string, effective *[]object.Change) error {
	tree, err := s.tree(ctx, dir)
	if err != nil {
		return err
	}
	for _, e := range tree.Entries {
		below := path + "/" + e.Name
		if e.Mode == object.ModeDir {
			if err := s.deleteAll(ctx, e.ID, below, effective); err != nil {
				return err
			}
			continue
		}
		*effective = append(*effective, object.Change{Path: below, Deleted: true})
	}
	return nil
}

// rebase applies changes made on top of base to another tree, onto. It
// reports the paths in conflict, which are those that differ between the two
// trees and do not already hold what the change wants.
func (s *session) rebase(ctx context.Context, base, onto object.ID, changes []object.Change) (id object.ID, effective []object.Change, conflicts []string, err error) {
	var wanted []object.Change
	for _, c := range changes {
		before, existed, err := s.lookup(ctx, base, c.Path)
		if err != nil {
			return object.ID{}, nil, nil, err
		}
		now, exists, err := s.lookup(ctx, onto, c.Path)
		if err != nil {
			return object.ID{}, nil, nil, err
		}
		switch {
		case c.Deleted && !exists, exists && now.Mode == c.Mode && now.ID == c.ID:
			// Someone else already made the same change.
		case existed == exists && before.Mode == now.Mode && before.ID == now.ID:
			wanted = append(wanted, c)
		default:
			conflicts = append(conflicts, c.Path)
		}
	}
	if len(conflicts) > 0 {
		return object.ID{}, nil, conflicts, nil
	}
	id, effective, err = s.apply(ctx, onto, wanted)
	var mismatch *pathError
	if errors.As(err, &mismatch) {
		// A file landed where this change needs a directory, or the reverse.
		return object.ID{}, nil, []string{mismatch.path}, nil
	}
	return id, effective, nil, err
}
