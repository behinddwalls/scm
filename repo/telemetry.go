package repo

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
)

const instrumentation = "github.com/behinddwalls/scm/repo"

// telemetry makes a span and a measurement of every call to a store, and counts
// the attempts of each land. Metrics never name repositories, because there can
// be too many of them.
type telemetry struct {
	tracer trace.Tracer
	stores metric.Float64Histogram
	lands  metric.Int64Histogram
}

func newTelemetry(tracers trace.TracerProvider, meters metric.MeterProvider) (*telemetry, error) {
	meter := meters.Meter(instrumentation)
	stores, err := meter.Float64Histogram("scm.store.call.duration",
		metric.WithDescription("Duration of calls to the blob store and the ref store. A blob store's put includes waiting for the client to send the content, and its get ends when the content starts."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60))
	if err != nil {
		return nil, err
	}
	lands, err := meter.Int64Histogram("scm.land.attempts",
		metric.WithDescription("How many attempts each land took, by result. More than one means that others moved the ref first, or that a write failed."),
		metric.WithUnit("{attempt}"),
		metric.WithExplicitBucketBoundaries(1, 2, 3, 5, 10, maxAttempts))
	if err != nil {
		return nil, err
	}
	return &telemetry{tracer: tracers.Tracer(instrumentation), stores: stores, lands: lands}, nil
}

// storeAnswers are the errors that a store's contract uses to answer a
// question. They do not mean that the store failed.
var storeAnswers = []error{
	blobstore.ErrNotFound, refstore.ErrNotFound, refstore.ErrAlreadyExists, refstore.ErrVersionMismatch,
}

// startStoreCall starts a span for a call to a store. The call's error goes to
// the function that it returns.
func (t *telemetry) startStoreCall(ctx context.Context, store, operation, key string) (context.Context, func(error)) {
	start := time.Now()
	attrs := []attribute.KeyValue{attribute.String("scm.store", store), attribute.String("scm.store.operation", operation)}
	ctx, span := t.tracer.Start(ctx, store+"."+operation, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(append(attrs, attribute.String("scm.store.key", key))...))
	return ctx, func(err error) {
		failed := err != nil && !slices.ContainsFunc(storeAnswers, func(answer error) bool { return errors.Is(err, answer) })
		if failed {
			kind := "_OTHER"
			switch {
			case errors.Is(err, context.Canceled):
				kind = "canceled"
			case errors.Is(err, context.DeadlineExceeded):
				kind = "timeout"
			}
			attrs = append(attrs, semconv.ErrorTypeKey.String(kind))
			span.SetStatus(codes.Error, err.Error())
		}
		t.stores.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
		span.End()
	}
}

// measuredBlobs measures the calls to a store.
type measuredBlobs struct {
	store     blobstore.Store
	telemetry *telemetry
}

func (m measuredBlobs) Put(ctx context.Context, key string, r io.Reader) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "put", key)
	err := m.store.Put(ctx, key, r)
	end(err)
	return err
}

// Get ends its span before the content is read, but the content is read with
// the span's context.
func (m measuredBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "get", key)
	content, err := m.store.Get(ctx, key)
	end(err)
	return content, err
}

func (m measuredBlobs) Stat(ctx context.Context, key string) (blobstore.Info, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "stat", key)
	info, err := m.store.Stat(ctx, key)
	end(err)
	return info, err
}

// measuredRefs measures the calls to a store.
type measuredRefs struct {
	store     refstore.Store
	telemetry *telemetry
}

func (m measuredRefs) Get(ctx context.Context, name string) (refstore.Ref, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "get", name)
	ref, err := m.store.Get(ctx, name)
	end(err)
	return ref, err
}

func (m measuredRefs) Create(ctx context.Context, ref refstore.Ref) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "create", ref.Name)
	err := m.store.Create(ctx, ref)
	end(err)
	return err
}

func (m measuredRefs) Update(ctx context.Context, ref refstore.Ref, oldVersion int64) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "update", ref.Name)
	err := m.store.Update(ctx, ref, oldVersion)
	end(err)
	return err
}

func (m measuredRefs) List(ctx context.Context, prefix, after string, limit int) ([]refstore.Ref, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "list", prefix)
	refs, err := m.store.List(ctx, prefix, after, limit)
	end(err)
	return refs, err
}
