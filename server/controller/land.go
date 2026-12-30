package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/core/reflog"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// maxStack is how many changesets one land can bring along.
const maxStack = 100

// Land moves a ref to include a changeset, along with any of its ancestors that
// the ref does not have yet. If the ref has moved on since they were made, they
// are rebased first.
func (c *RefController) Land(ctx context.Context, req entity.LandRequest) (entity.LandResult, error) {
	r, err := c.open(req.Repo)
	if err != nil {
		return entity.LandResult{}, err
	}
	if err := refstore.ValidateName(req.Ref); err != nil {
		return entity.LandResult{}, entity.Invalid(err)
	}
	if strings.HasPrefix(req.Ref, entity.ImportPrefix) {
		return entity.LandResult{}, entity.Invalidf("refs starting with %q can only be moved by importing", entity.ImportPrefix)
	}
	if !validRequestID(req.RequestID) {
		return entity.LandResult{}, entity.Invalidf("request ID %q must be 1 to 64 lower-case letters, digits or '-'", req.RequestID)
	}
	if err := r.objects.Reader().Requested(ctx, object.KindChangeset, req.Changeset); err != nil {
		return entity.LandResult{}, err
	}
	var result entity.LandResult
	attempts := 0
	err = r.log.Retry(ctx, req.Ref, func(ctx context.Context) (done bool, err error) {
		attempts++
		done, result, err = r.tryLand(ctx, req)
		return done, err
	})
	c.attempts.Record(ctx, int64(attempts), metric.WithAttributes(attribute.String("scm.land.result", landOutcome(result, err))))
	return result, err
}

// newLandAttempts returns the metric that counts the attempts of each land. It never
// names repositories, because there can be too many of them.
func newLandAttempts(meters metric.MeterProvider) (metric.Int64Histogram, error) {
	return meters.Meter("github.com/behinddwalls/scm/server/controller").Int64Histogram("scm.land.attempts",
		metric.WithDescription("How many attempts each land took, by result. More than one means that others moved the ref first, or that a write failed."),
		metric.WithUnit("{attempt}"),
		metric.WithExplicitBucketBoundaries(1, 2, 3, 5, 10, reflog.MaxAttempts))
}

// landOutcome names the outcome of a land for metrics.
func landOutcome(result entity.LandResult, err error) string {
	switch {
	case errors.Is(err, entity.ErrInvalid), errors.Is(err, entity.ErrNotFound):
		return "refused"
	case errors.Is(err, entity.ErrContention):
		return "contention"
	case err != nil:
		return "failed"
	case result.HeadMoved:
		return "head_moved"
	case len(result.Conflicts) > 0:
		return "conflict"
	}
	return "landed"
}

func validRequestID(id string) bool {
	return len(id) >= 1 && len(id) <= 64 && !strings.ContainsFunc(id, func(c rune) bool {
		return !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-')
	})
}

func (r *repo) tryLand(ctx context.Context, req entity.LandRequest) (done bool, _ entity.LandResult, _ error) {
	// The order of these two reads matters. If an earlier attempt with this
	// request ID moved the ref, then Settled has just written its land record,
	// or whoever moved the ref after it did. Reading them the other way around
	// could miss it and land the change twice.
	current, err := r.log.Settled(ctx, req.Ref)
	if err != nil {
		return false, entity.LandResult{}, err
	}
	earlier, err := r.log.LandRecord(ctx, req.Ref, req.RequestID)
	if err != nil {
		return false, entity.LandResult{}, err
	}
	if earlier != nil && earlier.Requested != req.Changeset {
		return false, entity.LandResult{}, entity.Invalidf("request ID %s was already used to land %s", req.RequestID, earlier.Requested)
	}
	if earlier != nil {
		return true, entity.LandResult{Changeset: earlier.New, Version: earlier.Version}, nil
	}

	head := current.Changeset
	if head.IsZero() {
		return false, entity.LandResult{}, fmt.Errorf("ref %s: %w", req.Ref, entity.ErrNotFound)
	}
	if !req.ExpectedHead.IsZero() && req.ExpectedHead != head {
		return true, entity.LandResult{HeadMoved: true, Head: head}, nil
	}
	w := r.objects.Writer(ctx)
	found, err := (&landing{w, r.log, req.By, req.Ref, head}).stackOnto(ctx, req.Changeset)
	if err != nil {
		return false, entity.LandResult{}, err
	}
	if len(found.conflicts) > 0 {
		return true, entity.LandResult{Conflicts: found.conflicts, Head: head}, nil
	}
	if found.already {
		return true, entity.LandResult{Changeset: found.tip, Version: current.Version}, nil
	}
	if err := w.Flush(); err != nil {
		return false, entity.LandResult{}, err
	}
	next, done, err := r.log.Advance(ctx, current, reflog.Entry{
		New: found.tip, Action: "land", By: req.By.Name, ByEmail: req.By.Email,
		RequestID: req.RequestID, Requested: req.Changeset, Copies: found.copies,
	})
	return done, entity.LandResult{Changeset: found.tip, Version: next.Version}, err
}

// landing works out how a land changes a ref. The ref is at head, and settled.
type landing struct {
	*objectstore.Session
	log  *reflog.Log
	by   entity.Person
	ref  string
	head object.ID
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
	copies    []reflog.Copy
	conflicts []string // if there are any, the rest is not set
}

// stackOnto works out how the ref can include tip and tip's ancestors. If
// nothing else has landed in between, it moves to tip itself, and otherwise to a
// rebased copy. Changesets that already landed as copies do not land again,
// even if they have been undone since. To redo a change, commit it again.
//
// A change that has no effect any more, because someone else landed the same,
// still lands as a changeset without changes. History then shows that it did.
func (l *landing) stackOnto(ctx context.Context, tip object.ID) (stacked, error) {
	stack, fork, err := l.unlandedStack(ctx, tip)
	if err != nil {
		return stacked{}, err
	}
	if len(stack) == 0 {
		return stacked{tip: fork.as, already: true}, nil
	}
	if fork.id == l.head {
		return stacked{tip: tip}, nil
	}
	base, err := l.Changeset(ctx, fork.id)
	if err != nil {
		return stacked{}, err
	}
	onto, err := l.Changeset(ctx, l.head)
	if err != nil {
		return stacked{}, err
	}

	result := stacked{tip: l.head}
	for _, u := range stack {
		c := u.Changeset
		c.Tree, c.Changes, result.conflicts, err = l.Rebase(ctx, base.Tree, onto.Tree, c.Changes)
		if err != nil {
			return stacked{}, err
		}
		if len(result.conflicts) > 0 {
			return stacked{conflicts: result.conflicts}, nil
		}
		c.Parents = append([]object.ID{result.tip}, c.Parents[1:]...)
		c.Committer = signature(l.by)
		c.Labels = maps.Clone(c.Labels)
		if c.Labels == nil {
			c.Labels = map[string]string{}
		}
		delete(c.Labels, entity.GitCommitLabel) // the copy is not what git has
		c.Labels[entity.RebasedFromLabel] = u.id.String()
		if result.tip, err = l.SaveChangeset(ctx, c); err != nil {
			return stacked{}, err
		}
		result.copies = append(result.copies, reflog.Copy{Original: u.id, Copy: result.tip})
		base, onto = u.Changeset, c
	}
	return result, nil
}

// landed is a changeset that a ref has, either as itself or as a rebased copy.
type landed struct {
	id, as object.ID
}

// unlandedStack returns tip and those of its ancestors that have not landed on
// the ref, oldest first, and the changeset they start from, which has landed.
//
// Someone who keeps working without syncing still has the originals of all
// that landed as copies. The search ends at the newest of those, so it does
// not get longer with every land.
func (l *landing) unlandedStack(ctx context.Context, tip object.ID) ([]unlanded, landed, error) {
	var stack []unlanded
	for id := tip; ; {
		as, err := l.landedAs(ctx, id)
		if err != nil {
			return nil, landed{}, err
		}
		if !as.IsZero() {
			slices.Reverse(stack)
			return stack, landed{id, as}, nil
		}
		c, err := l.Changeset(ctx, id)
		if err != nil {
			return nil, landed{}, err
		}
		if len(c.Parents) == 0 {
			return nil, landed{}, entity.Invalidf("changeset %s shares no history with the ref", tip)
		}
		if len(stack) == maxStack {
			return nil, landed{}, entity.Invalidf("changeset %s has more than %d ancestors that have not landed", tip, maxStack)
		}
		stack = append(stack, unlanded{id, c})
		id = c.Parents[0]
	}
}

// landedAs returns the changeset itself if the ref has it, the rebased copy if it
// landed as one, or the zero ID.
func (l *landing) landedAs(ctx context.Context, id object.ID) (object.ID, error) {
	if has, err := l.Contains(ctx, l.head, id); err != nil || has {
		return id, err
	}
	as, err := l.log.CopyOf(ctx, l.ref, id)
	if err != nil || as.IsZero() {
		return object.ID{}, err
	}
	// The ref may have been deleted and made again since. Nothing deletes refs
	// yet. Whatever does must also make the key differ between the two lives of
	// a ref, because a record under a key never changes.
	if has, err := l.Contains(ctx, l.head, as); err != nil || !has {
		return object.ID{}, err
	}
	return as, nil
}
