package objectstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
)

// ancestry records where a changeset sits on its line of first parents. It is
// derived from the changesets, and makes two questions cheap: whether one
// changeset is an ancestor of another, and what came before one.
type ancestry struct {
	// Depth is the number of ancestors.
	Depth int64 `json:"depth"`
	// Recent holds the nearest ancestors, starting with the parent.
	Recent []object.ID `json:"recent,omitempty"`
	// Jump is an ancestor further back, and JumpDepth its depth. They are placed
	// so that any ancestor can be reached in a number of steps that grows with
	// the logarithm of the distance. The first changeset jumps to itself.
	Jump      object.ID `json:"jump"`
	JumpDepth int64     `json:"jump_depth"`
}

const recentAncestors = 32

func ancestryKey(id object.ID) string {
	return "derived/ancestry/1/" + id.String()
}

func (s *Session) ancestry(ctx context.Context, id object.ID) (ancestry, error) {
	content, err := s.Load(ctx, ancestryKey(id))
	if errors.Is(err, entity.ErrNotFound) {
		return ancestry{}, entity.Damagedf("ancestry of %s is missing", id)
	}
	if err != nil {
		return ancestry{}, err
	}
	var a ancestry
	if err := json.Unmarshal(content, &a); err != nil {
		return ancestry{}, entity.Damagedf("ancestry of %s: %v", id, err)
	}
	return a, nil
}

// Ancestors returns the nearest first parents of a changeset, starting with its
// own. There are none only for the first changeset.
func (s *Session) Ancestors(ctx context.Context, id object.ID) ([]object.ID, error) {
	a, err := s.ancestry(ctx, id)
	return a.Recent, err
}

func (s *Session) saveAncestry(ctx context.Context, id object.ID, parents []object.ID) error {
	a := ancestry{Jump: id}
	if len(parents) > 0 {
		parent := parents[0]
		p, err := s.ancestry(ctx, parent)
		if err != nil {
			return err
		}
		jump, err := s.ancestry(ctx, p.Jump)
		if err != nil {
			return err
		}
		a.Depth = p.Depth + 1
		a.Recent = append([]object.ID{parent}, p.Recent[:min(len(p.Recent), recentAncestors-1)]...)
		if p.Depth > 0 && p.Depth-p.JumpDepth == p.JumpDepth-jump.JumpDepth {
			a.Jump, a.JumpDepth = jump.Jump, jump.JumpDepth
		} else {
			a.Jump, a.JumpDepth = parent, p.Depth
		}
	}
	content, err := json.Marshal(a)
	if err != nil {
		return err
	}
	s.Save(ancestryKey(id), content)
	return nil
}

// ancestorAt returns the ancestor of id at a depth, which may be id itself. It
// returns the zero ID if id is not that deep.
func (s *Session) ancestorAt(ctx context.Context, id object.ID, depth int64) (object.ID, error) {
	for {
		a, err := s.ancestry(ctx, id)
		if err != nil {
			return object.ID{}, err
		}
		switch back := a.Depth - depth; {
		case back < 0:
			return object.ID{}, nil
		case back == 0:
			return id, nil
		case back <= int64(len(a.Recent)):
			return a.Recent[back-1], nil
		case a.JumpDepth >= depth:
			id = a.Jump
		default:
			id = a.Recent[0]
		}
	}
}

// Contains reports whether ancestor is head or one of its ancestors.
func (s *Session) Contains(ctx context.Context, head, ancestor object.ID) (bool, error) {
	a, err := s.ancestry(ctx, ancestor)
	if err != nil {
		return false, err
	}
	at, err := s.ancestorAt(ctx, head, a.Depth)
	return at == ancestor, err
}
