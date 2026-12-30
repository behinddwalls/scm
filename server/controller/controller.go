// Package controller is the way into scm from another program. It has one
// controller for each service of the API that works on a repository, and one for
// recovery. Together they do everything that a server of scm does, except to serve
// it.
//
// Nothing here checks access: whoever can call a controller can do everything in
// every repository. The calling program has to find out who is asking and whether
// they may, before it calls. Nothing here logs either. The errors are those of
// package entity, and entity.IsRequestError tells which ones are fit for a client.
//
// Everything is written so that a crash at any point leaves a repository that
// works. Objects are written before anything points at them, and the only
// change made in place is a conditional write to one ref.
package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/core/reflog"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

const (
	defaultMaxBlobSize = 2 << 30

	// maxItems is how many IDs or commits one request can name.
	maxItems = 1000

	defaultPageSize = 100
	maxPageSize     = 1000

	// maxMoveTime is how long one request may keep others from moving a ref.
	// It has to fit a land of maxStack changesets, or such a land could never
	// succeed. That takes about 15 seconds if each storage call takes 30 ms.
	maxMoveTime = 30 * time.Second
)

// Options are what the controllers need from the program that they are part of.
type Options struct {
	Blobs blobstore.Factory
	Refs  refstore.Factory
	// MaxBlobSize is the largest file accepted, in bytes. It defaults to 2 GiB.
	MaxBlobSize int64
	// Tracers and Meters receive spans and metrics. Without them, there are
	// none.
	Tracers trace.TracerProvider
	Meters  metric.MeterProvider
}

// Controllers are all of the controllers. They share stores, a cache and locks, so a
// program needs only one of these. It is safe for concurrent use.
type Controllers struct {
	Blobs      *BlobController
	Changesets *ChangesetController
	Files      *FileController
	Refs       *RefController
	Imports    *ImportController
	Recovery   *RecoveryController

	shared *shared
}

// New returns the controllers.
func New(o Options) (*Controllers, error) {
	if o.Blobs == nil || o.Refs == nil {
		return nil, errors.New("controller: Blobs and Refs are required")
	}
	if o.MaxBlobSize == 0 {
		o.MaxBlobSize = defaultMaxBlobSize
	}
	if o.Tracers == nil {
		o.Tracers = tracenoop.NewTracerProvider()
	}
	if o.Meters == nil {
		o.Meters = metricnoop.NewMeterProvider()
	}
	stores, err := repository.NewOpener(o.Blobs, o.Refs, o.Tracers, o.Meters)
	if err != nil {
		return nil, fmt.Errorf("controller: %w", err)
	}
	attempts, err := newLandAttempts(o.Meters)
	if err != nil {
		return nil, fmt.Errorf("controller: %w", err)
	}
	s := &shared{stores: stores, cache: objectstore.NewCache(), turns: reflog.NewTurns(maxMoveTime), maxBlobSize: o.MaxBlobSize}
	return &Controllers{
		Blobs:      &BlobController{s},
		Changesets: &ChangesetController{s},
		Files:      &FileController{s},
		Refs:       &RefController{shared: s, attempts: attempts},
		Imports:    &ImportController{s},
		Recovery:   &RecoveryController{s},
		shared:     s,
	}, nil
}

// MaxBlobSize returns the size of the largest file accepted, in bytes.
func (c *Controllers) MaxBlobSize() int64 { return c.shared.maxBlobSize }

// Ready checks that the stores of a repository answer, for a health check. The
// repository need not exist, so any name will do if all use the same stores. The
// caller sets the time limit. These calls are not measured.
func (c *Controllers) Ready(ctx context.Context, repo string) error {
	return c.shared.stores.Ready(ctx, repo)
}

// shared is what all controllers use.
type shared struct {
	stores      *repository.Opener
	cache       *objectstore.Cache
	turns       *reflog.Turns
	maxBlobSize int64
}

// repo is one repository during one request.
type repo struct {
	*repository.Repository
	objects *objectstore.Objects
	log     *reflog.Log
}

func (s *shared) open(name string) (*repo, error) {
	r, err := s.stores.Open(name)
	if err != nil {
		return nil, err
	}
	objects := objectstore.New(r, s.cache)
	return &repo{Repository: r, objects: objects, log: reflog.New(r, objects, s.cache, s.turns)}, nil
}

func signature(p entity.Person) object.Signature {
	return object.Signature{Name: p.Name, Email: p.Email, Unix: time.Now().Unix()}
}

func checkCount(n int) error {
	if n > maxItems {
		return entity.Invalidf("the request names %d items, over the limit of %d", n, maxItems)
	}
	return nil
}

func pageSize(n int) (int, error) {
	switch {
	case n == 0:
		return defaultPageSize, nil
	case n < 0 || n > maxPageSize:
		return 0, entity.Invalidf("page size %d is not between 1 and 1,000", n)
	}
	return n, nil
}
