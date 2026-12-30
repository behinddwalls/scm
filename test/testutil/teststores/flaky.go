package teststores

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// ErrInjected is the error of a storage call that fails because the test wants it to.
var ErrInjected = errors.New("injected failure")

// flaky makes storage calls fail at random: sometimes before they do anything,
// and sometimes after they have taken effect, like a lost reply.
type flaky struct{ rate float64 }

func (f flaky) call(op func() error) error {
	if rand.Float64() < f.rate {
		return fmt.Errorf("before: %w", ErrInjected)
	}
	if err := op(); err != nil {
		return err
	}
	if rand.Float64() < f.rate {
		return fmt.Errorf("after: %w", ErrInjected)
	}
	return nil
}

type flakyBlobs struct {
	blobstore.Store
	flaky
}

func (f flakyBlobs) Put(ctx context.Context, key string, r io.Reader) error {
	return f.call(func() error { return f.Store.Put(ctx, key, r) })
}

func (f flakyBlobs) Get(ctx context.Context, key string) (rc io.ReadCloser, err error) {
	if rand.Float64() < f.rate {
		return nil, ErrInjected
	}
	return f.Store.Get(ctx, key)
}

type flakyRefs struct {
	refstore.Store
	flaky
}

func (f flakyRefs) Get(ctx context.Context, name string) (ref refstore.Ref, err error) {
	err = f.call(func() error { ref, err = f.Store.Get(ctx, name); return err })
	return ref, err
}

func (f flakyRefs) Create(ctx context.Context, ref refstore.Ref) error {
	return f.call(func() error { return f.Store.Create(ctx, ref) })
}

func (f flakyRefs) Update(ctx context.Context, ref refstore.Ref, old int64) error {
	return f.call(func() error { return f.Store.Update(ctx, ref, old) })
}

// Flaky returns a factory for the same stores, whose calls fail at the given rate.
func (f Blobs) Flaky(rate float64) Blobs {
	return f.Wrap(func(s blobstore.Store) blobstore.Store { return flakyBlobs{s, flaky{rate}} })
}

// Flaky returns a factory for the same stores, whose calls fail at the given rate.
func (f Refs) Flaky(rate float64) Refs {
	return f.Wrap(func(s refstore.Store) refstore.Store { return flakyRefs{s, flaky{rate}} })
}
