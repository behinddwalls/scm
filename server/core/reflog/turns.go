package reflog

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/behinddwalls/scm/server/entity"
)

// MaxAttempts is how often a move is tried before it is an ErrContention.
const MaxAttempts = 20

// Turns lets requests that move the same ref through the same server take turns.
// It must be shared by the Logs of all requests.
type Turns struct {
	limit time.Duration
	locks keyedLock
}

// NewTurns returns Turns that each end after a time limit.
func NewTurns(limit time.Duration) *Turns { return &Turns{limit: limit} }

// Retry moves a ref by running attempt until it is done. Requests that go
// through the same server take turns, which saves them from getting in each
// other's way. A turn has a time limit, so that a storage call that hangs does
// not hold up everyone else. The request can then be sent again.
func (l *Log) Retry(ctx context.Context, ref string, attempt func(ctx context.Context) (done bool, err error)) error {
	unlock, err := l.turns.locks.lock(ctx, l.repo.Name+"/"+ref)
	if err != nil {
		return err
	}
	defer unlock()
	turn, cancel := context.WithTimeout(ctx, l.turns.limit)
	defer cancel()
	err = runAttempts(turn, ref, attempt)
	if err != nil && turn.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("moving ref %s took over %v: %w", ref, l.turns.limit, err)
	}
	return err
}

// runAttempts runs attempt until it is done. It starts over when the ref moved
// first, or when a write failed in a way that leaves its outcome unknown. The
// next attempt then reads what happened.
func runAttempts(ctx context.Context, ref string, attempt func(ctx context.Context) (done bool, err error)) error {
	var last error
	for i := range MaxAttempts {
		done, err := attempt(ctx)
		if done {
			return nil
		}
		var unknown *unknownOutcome
		if err != nil && !errors.As(err, &unknown) {
			return err
		}
		last = err
		// Waiting a random and growing time keeps servers from colliding again.
		wait := time.Duration(rand.Int64N(int64(min(2*time.Millisecond<<i, 250*time.Millisecond))))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if last != nil {
		return fmt.Errorf("ref %s: %w", ref, last)
	}
	return fmt.Errorf("ref %s: %w", ref, entity.ErrContention)
}

// unknownOutcome wraps an error from a write that may have taken effect.
type unknownOutcome struct{ err error }

func (e *unknownOutcome) Error() string { return e.err.Error() }
func (e *unknownOutcome) Unwrap() error { return e.err }

// keyedLock makes callers with the same key take turns. It keeps the lands of
// one server on one ref from racing each other. Correctness does not depend on
// it, because other servers don't share it.
type keyedLock struct {
	mu    sync.Mutex
	locks map[string]*lockEntry
}

type lockEntry struct {
	held  chan struct{}
	users int
}

// lock waits its turn and returns the function that ends it.
func (l *keyedLock) lock(ctx context.Context, key string) (unlock func(), err error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*lockEntry{}
	}
	e, ok := l.locks[key]
	if !ok {
		e = &lockEntry{held: make(chan struct{}, 1)}
		l.locks[key] = e
	}
	e.users++
	l.mu.Unlock()

	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if e.users--; e.users == 0 {
			delete(l.locks, key)
		}
	}
	select {
	case e.held <- struct{}{}:
		return func() { <-e.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
