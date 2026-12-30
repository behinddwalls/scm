// Package repository opens the two stores of a repository, and measures the calls
// to them.
package repository

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// Opener opens repositories. It is safe for concurrent use.
type Opener struct {
	blobs   blobstore.Factory
	refs    refstore.Factory
	measure *telemetry
}

// NewOpener returns an Opener.
func NewOpener(blobs blobstore.Factory, refs refstore.Factory, tracers trace.TracerProvider, meters metric.MeterProvider) (*Opener, error) {
	measure, err := newTelemetry(tracers, meters)
	if err != nil {
		return nil, err
	}
	return &Opener{blobs: blobs, refs: refs, measure: measure}, nil
}

// Repository is the stores of one repository.
type Repository struct {
	Name  string
	Blobs blobstore.Store
	Refs  refstore.Store
}

// Open opens a repository. It need not hold anything yet.
func (o *Opener) Open(name string) (*Repository, error) {
	blobs, refs, err := o.stores(name)
	if err != nil {
		return nil, err
	}
	return &Repository{Name: name, Blobs: measuredBlobs{blobs, o.measure}, Refs: measuredRefs{refs, o.measure}}, nil
}

// Ready checks that the stores of a repository answer. These calls are not
// measured.
func (o *Opener) Ready(ctx context.Context, name string) error {
	blobs, refs, err := o.stores(name)
	if err != nil {
		return err
	}
	if _, err := blobs.Stat(ctx, "ready"); err != nil && !errors.Is(err, blobstore.ErrNotFound) {
		return fmt.Errorf("blob store: %w", err)
	}
	if _, err := refs.Get(ctx, "ready"); err != nil && !errors.Is(err, refstore.ErrNotFound) {
		return fmt.Errorf("ref store: %w", err)
	}
	return nil
}

func (o *Opener) stores(name string) (blobstore.Store, refstore.Store, error) {
	if err := entity.ValidateRepoName(name); err != nil {
		return nil, nil, err
	}
	blobs, err := o.blobs.For(blobstore.Config{Repo: name})
	if err != nil {
		return nil, nil, fmt.Errorf("open blob store of %s: %w", name, err)
	}
	refs, err := o.refs.For(refstore.Config{Repo: name})
	if err != nil {
		return nil, nil, fmt.Errorf("open ref store of %s: %w", name, err)
	}
	return blobs, refs, nil
}
