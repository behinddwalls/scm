package handler

import (
	"context"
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
)

const instrumentation = "github.com/behinddwalls/scm/example/scm-server/handler"

// telemetry makes a span and a measurement of every API call. Metrics never name
// repositories, because there can be too many of them. Spans do.
type telemetry struct {
	methods map[string]string // by path
	tracer  trace.Tracer
	calls   rpcconv.ServerCallDuration
}

func newTelemetry(tracers trace.TracerProvider, meters metric.MeterProvider) (*telemetry, error) {
	calls, err := rpcconv.NewServerCallDuration(meters.Meter(instrumentation))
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
	return &telemetry{methods: methods, tracer: tracers.Tracer(instrumentation), calls: calls}, nil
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
