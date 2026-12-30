package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/rpcconv"
	"go.opentelemetry.io/otel/trace"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
)

const instrumentation = "github.com/behinddwalls/scm/server"

// telemetry makes a span and a measurement of every API call, and of every call
// to a store. Metrics never name repositories, because there can be too many of
// them. Spans do.
type telemetry struct {
	methods map[string]string // by path
	tracer  trace.Tracer
	calls   rpcconv.ServerCallDuration
	stores  metric.Float64Histogram
}

func newTelemetry(tracers trace.TracerProvider, meters metric.MeterProvider) (*telemetry, error) {
	meter := meters.Meter(instrumentation)
	calls, err := rpcconv.NewServerCallDuration(meter)
	if err != nil {
		return nil, err
	}
	stores, err := meter.Float64Histogram("scm.store.call.duration",
		metric.WithDescription("Duration of calls to the blob store and the ref store. A blob store's put includes waiting for the client to send the content, and its get ends when the content starts."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60))
	if err != nil {
		return nil, err
	}
	methods := map[string]string{}
	services := scmv1.File_scm_v1_scm_proto.Services()
	for i := range services.Len() {
		service := services.Get(i)
		for j := range service.Methods().Len() {
			method := string(service.FullName()) + "/" + string(service.Methods().Get(j).Name())
			methods["/"+method] = method
		}
	}
	return &telemetry{methods: methods, tracer: tracers.Tracer(instrumentation), calls: calls, stores: stores}, nil
}

// method returns the name of the method that a path stands for. Anyone can send
// any path, so names that the API does not have must not end up in metrics.
func (t *telemetry) method(path string) string {
	if method, ok := t.methods[path]; ok {
		return method
	}
	return "_OTHER"
}

// startCall starts the span of an API call. It continues the client's trace if
// there is one.
func (t *telemetry) startCall(ctx context.Context, header http.Header, path string) (context.Context, trace.Span) {
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(header))
	method := t.method(path)
	return t.tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(semconv.RPCSystemNameConnectrpc, semconv.RPCMethod(method)))
}

// serverFaults are the codes that mean the server failed, and not the request.
var serverFaults = []connect.Code{
	connect.CodeUnknown, connect.CodeDeadlineExceeded, connect.CodeUnimplemented,
	connect.CodeInternal, connect.CodeUnavailable, connect.CodeDataLoss,
}

// endCall ends the span of an API call and measures the call. The error is what
// the client is told, or nil.
func (t *telemetry) endCall(ctx context.Context, path, repo string, took time.Duration, told *connect.Error) {
	span := trace.SpanFromContext(ctx)
	defer span.End()
	if repo != "" {
		span.SetAttributes(attribute.String("scm.repo", repo))
	}
	attrs := []attribute.KeyValue{semconv.RPCMethod(t.method(path))}
	if told != nil {
		code := told.Code().String()
		status := t.calls.AttrStatusCode(code)
		attrs = append(attrs, status)
		span.SetAttributes(status)
		if slices.Contains(serverFaults, told.Code()) {
			attrs = append(attrs, semconv.ErrorTypeKey.String(code))
			span.SetStatus(codes.Error, told.Message())
		}
	}
	t.calls.Record(ctx, took.Seconds(), rpcconv.SystemNameConnectrpc, attrs...)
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

// measuredBlobs measures the calls to every store of a factory.
type measuredBlobs struct {
	factory   blobstore.Factory
	telemetry *telemetry
}

func (m measuredBlobs) For(c blobstore.Config) (blobstore.Store, error) {
	s, err := m.factory.For(c)
	if err != nil {
		return nil, err
	}
	return measuredBlobStore{s, m.telemetry}, nil
}

type measuredBlobStore struct {
	store     blobstore.Store
	telemetry *telemetry
}

func (m measuredBlobStore) Put(ctx context.Context, key string, r io.Reader) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "put", key)
	err := m.store.Put(ctx, key, r)
	end(err)
	return err
}

// Get ends its span before the content is read, but the content is read with
// the span's context.
func (m measuredBlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "get", key)
	content, err := m.store.Get(ctx, key)
	end(err)
	return content, err
}

func (m measuredBlobStore) Stat(ctx context.Context, key string) (blobstore.Info, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "blobstore", "stat", key)
	info, err := m.store.Stat(ctx, key)
	end(err)
	return info, err
}

// measuredRefs measures the calls to every store of a factory.
type measuredRefs struct {
	factory   refstore.Factory
	telemetry *telemetry
}

func (m measuredRefs) For(c refstore.Config) (refstore.Store, error) {
	s, err := m.factory.For(c)
	if err != nil {
		return nil, err
	}
	return measuredRefStore{s, m.telemetry}, nil
}

type measuredRefStore struct {
	store     refstore.Store
	telemetry *telemetry
}

func (m measuredRefStore) Get(ctx context.Context, name string) (refstore.Ref, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "get", name)
	ref, err := m.store.Get(ctx, name)
	end(err)
	return ref, err
}

func (m measuredRefStore) Create(ctx context.Context, ref refstore.Ref) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "create", ref.Name)
	err := m.store.Create(ctx, ref)
	end(err)
	return err
}

func (m measuredRefStore) Update(ctx context.Context, ref refstore.Ref, oldVersion int64) error {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "update", ref.Name)
	err := m.store.Update(ctx, ref, oldVersion)
	end(err)
	return err
}

func (m measuredRefStore) List(ctx context.Context, prefix, after string, limit int) ([]refstore.Ref, error) {
	ctx, end := m.telemetry.startStoreCall(ctx, "refstore", "list", prefix)
	refs, err := m.store.List(ctx, prefix, after, limit)
	end(err)
	return refs, err
}
