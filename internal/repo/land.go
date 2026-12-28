package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

// maxStack is how many changesets one land can bring along.
const maxStack = 100

// LandRequest asks for a changeset to become part of a ref.
type LandRequest struct {
	Ref       string
	Changeset object.ID
	// RequestID makes repeats of a request land only once.
	RequestID string
	// ExpectedHead, if set, is the only head to land on.
	ExpectedHead object.ID
}

// LandResult says what became of a LandRequest. At most one of Conflicts and
// HeadMoved is set, and then nothing changed.
type LandResult struct {
	Changeset object.ID // what landed
	Version   int64     // the ref's version just after
	Conflicts []string  // paths changed on both sides
	HeadMoved bool      // the ref is not at ExpectedHead
	Head      object.ID // what the conflict or the moved head is
}

// Land moves a ref to include a changeset, along with any of its ancestors that
// the ref does not have yet. If the ref has moved on since they were made, they
// are rebased first.
func (r *Repo) Land(ctx context.Context, by Person, req LandRequest) (LandResult, error) {
	if err := refstore.ValidateName(req.Ref); err != nil {
		return LandResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if strings.HasPrefix(req.Ref, ImportPrefix) {
		return LandResult{}, invalidf("refs starting with %q can only be moved by importing", ImportPrefix)
	}
	if !validRequestID(req.RequestID) {
		return LandResult{}, invalidf("request ID %q must be 1 to 64 lower-case letters, digits or '-'", req.RequestID)
	}
	if _, err := r.reader().changeset(ctx, req.Changeset); err != nil {
		return LandResult{}, err
	}
	var result LandResult
	err := r.retry(ctx, req.Ref, func() (done bool, err error) {
		done, result, err = r.tryLand(ctx, by, req)
		return done, err
	})
	return result, err
}

func validRequestID(id string) bool {
	return len(id) >= 1 && len(id) <= 64 && !strings.ContainsFunc(id, func(c rune) bool {
		return !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-')
	})
}

func (r *Repo) tryLand(ctx context.Context, by Person, req LandRequest) (done bool, _ LandResult, _ error) {
	// The order of these two reads matters. If an earlier attempt with this
	// request ID moved the ref, then settled has just written its land record,
	// or whoever moved the ref after it did. Reading them the other way around
	// could miss it and land the change twice.
	current, err := r.settled(ctx, req.Ref)
	if err != nil {
		return false, LandResult{}, err
	}
	earlier, err := r.landRecord(ctx, req)
	if err != nil {
		return false, LandResult{}, err
	}
	if earlier != nil {
		return true, LandResult{Changeset: earlier.New, Version: earlier.Version}, nil
	}

	head := current.Changeset
	if head.IsZero() {
		return false, LandResult{}, fmt.Errorf("ref %s: %w", req.Ref, ErrNotFound)
	}
	if !req.ExpectedHead.IsZero() && req.ExpectedHead != head {
		return true, LandResult{HeadMoved: true, Head: head}, nil
	}
	w := r.writer(ctx)
	found, err := w.stackOnto(ctx, by, req.Ref, head, req.Changeset)
	if err != nil {
		return false, LandResult{}, err
	}
	if len(found.conflicts) > 0 {
		return true, LandResult{Conflicts: found.conflicts, Head: head}, nil
	}
	if found.already {
		return true, LandResult{Changeset: found.tip, Version: current.Version}, nil
	}
	if err := w.flush(); err != nil {
		return false, LandResult{}, err
	}
	next, err := r.next(current, req.Ref, logEntry{
		New: found.tip, Action: "land", By: by.Name, ByEmail: by.Email,
		RequestID: req.RequestID, Requested: req.Changeset, Copies: found.copies,
	})
	if err != nil {
		return false, LandResult{}, err
	}
	done, err = r.swap(ctx, current, next)
	return done, LandResult{Changeset: found.tip, Version: next.Version}, err
}

// landRecord returns the log entry of an earlier success of the same request,
// or nil.
func (r *Repo) landRecord(ctx context.Context, req LandRequest) (*logEntry, error) {
	content, err := r.reader().load(ctx, landKey(req.Ref, req.RequestID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entry logEntry
	if err := json.Unmarshal(content, &entry); err != nil {
		return nil, fmt.Errorf("land record %s: %w", req.RequestID, err)
	}
	if entry.Requested != req.Changeset {
		return nil, invalidf("request ID %s was already used to land %s", req.RequestID, entry.Requested)
	}
	return &entry, nil
}

// unlanded is a changeset that a ref does not have.
type unlanded struct {
	id object.ID
	object.Changeset
}

// stacked is what stackOnto found.
type stacked struct {
	// tip is the changeset that the ref must move to.
	tip object.ID
	// already is true if the ref includes tip, so that it need not move.
	already   bool
	copies    []copied
	conflicts []string // if there are any, the rest is not set
}

// stackOnto works out how a ref at head can include tip and tip's ancestors. If
// nothing else has landed in between, it moves to tip itself, and otherwise to a
// rebased copy. Changesets that already landed as copies do not land again,
// even if they have been undone since. To redo a change, commit it again.
//
// A change that has no effect any more, because someone else landed the same,
// still lands as a changeset without changes. History then shows that it did.
func (s *session) stackOnto(ctx context.Context, by Person, ref string, head, tip object.ID) (stacked, error) {
	stack, fork, err := s.unlandedStack(ctx, head, tip)
	if err != nil {
		return stacked{}, err
	}
	if len(stack) == 0 || fork == head {
		return stacked{tip: tip, already: len(stack) == 0}, nil
	}
	base, err := s.changeset(ctx, fork)
	if err != nil {
		return stacked{}, err
	}
	onto, err := s.changeset(ctx, head)
	if err != nil {
		return stacked{}, err
	}

	// Someone who lands a stack one by one still has the originals of those
	// that landed as copies.
	for len(stack) > 0 {
		landed, err := s.copyOf(ctx, ref, head, stack[0].id)
		if err != nil {
			return stacked{}, err
		}
		if landed.IsZero() {
			break
		}
		if len(stack) == 1 {
			return stacked{tip: landed, already: true}, nil
		}
		base, stack = stack[0].Changeset, stack[1:]
	}

	result := stacked{tip: head}
	for _, u := range stack {
		c := u.Changeset
		c.Tree, c.Changes, result.conflicts, err = s.rebase(ctx, base.Tree, onto.Tree, c.Changes)
		if err != nil {
			return stacked{}, err
		}
		if len(result.conflicts) > 0 {
			return stacked{conflicts: result.conflicts}, nil
		}
		c.Parents = append([]object.ID{result.tip}, c.Parents[1:]...)
		c.Committer = s.repo.signature(by)
		c.Labels = maps.Clone(c.Labels)
		if c.Labels == nil {
			c.Labels = map[string]string{}
		}
		delete(c.Labels, GitCommitLabel) // the copy is not what git has
		c.Labels[RebasedFromLabel] = u.id.String()
		if result.tip, err = s.saveChangeset(ctx, c); err != nil {
			return stacked{}, err
		}
		result.copies = append(result.copies, copied{Original: u.id, Copy: result.tip})
		base, onto = u.Changeset, c
	}
	return result, nil
}

// unlandedStack returns tip and those of its ancestors that head does not
// have, oldest first, and the changeset they start from, which head does have.
func (s *session) unlandedStack(ctx context.Context, head, tip object.ID) (stack []unlanded, fork object.ID, err error) {
	for fork = tip; ; {
		has, err := s.contains(ctx, head, fork)
		if err != nil {
			return nil, object.ID{}, err
		}
		if has {
			slices.Reverse(stack)
			return stack, fork, nil
		}
		c, err := s.changeset(ctx, fork)
		if err != nil {
			return nil, object.ID{}, err
		}
		if len(c.Parents) == 0 {
			return nil, object.ID{}, invalidf("changeset %s shares no history with the ref", tip)
		}
		if len(stack) == maxStack {
			return nil, object.ID{}, invalidf("changeset %s has more than %d ancestors that have not landed", tip, maxStack)
		}
		stack = append(stack, unlanded{fork, c})
		fork = c.Parents[0]
	}
}

// copyOf returns the rebased copy that a changeset landed as on a ref, or the
// zero ID. The ref is at head, and settled.
func (s *session) copyOf(ctx context.Context, ref string, head, original object.ID) (object.ID, error) {
	content, err := s.load(ctx, copyKey(ref, original))
	if errors.Is(err, ErrNotFound) {
		return object.ID{}, nil
	}
	if err != nil {
		return object.ID{}, err
	}
	id, err := object.ParseID(string(content))
	if err != nil {
		return object.ID{}, fmt.Errorf("copy of %s: %w", original, err)
	}
	// The ref may have been deleted and made again since. Nothing deletes refs
	// yet. Whatever does must also make the key differ between the two lives of
	// a ref, because a record under a key never changes.
	if has, err := s.contains(ctx, head, id); err != nil || !has {
		return object.ID{}, err
	}
	return id, nil
}
