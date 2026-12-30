package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// flushTime is how long the last spans and metrics get to leave. Together with
// the server's own shutdown it must stay below the 10 seconds that container
// runtimes allow.
const flushTime = 1500 * time.Millisecond

// telemetry holds where spans and metrics go, which may be nowhere.
type telemetry struct {
	tracers trace.TracerProvider
	meters  metric.MeterProvider
	flush   []func(context.Context) error
}

// startTelemetry connects to the collector that the OTEL_ variables name. The
// OpenTelemetry packages read the address and most other settings themselves.
func startTelemetry(ctx context.Context, c config, logger *slog.Logger) (*telemetry, error) {
	t := &telemetry{tracers: tracenoop.NewTracerProvider(), meters: metricnoop.NewMeterProvider()}
	if !c.traces && !c.metrics {
		return t, nil
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { logger.Warn("telemetry", "error", err) }))

	// What the environment says comes last, so that it wins.
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(semconv.ServiceName("scm-server"), semconv.ServiceVersion(buildVersion()), semconv.ServiceInstanceID(rand.Text())),
		resource.WithFromEnv())
	if err != nil {
		return nil, fmt.Errorf("telemetry: %w", err)
	}
	if c.traces {
		exporter, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("telemetry: %w", err)
		}
		p := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(exporter))
		t.tracers, t.flush = p, append(t.flush, p.Shutdown)
	}
	if c.metrics {
		exporter, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("telemetry: %w", err)
		}
		p := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter)))
		t.meters, t.flush = p, append(t.flush, p.Shutdown)
		// Memory and goroutines of the process.
		if err := runtime.Start(runtime.WithMeterProvider(p)); err != nil {
			return nil, fmt.Errorf("telemetry: %w", err)
		}
	}
	return t, nil
}

// stop sends what is left. Spans and metrics go at the same time, so that
// neither uses up the other's time.
func (t *telemetry) stop(logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), flushTime)
	defer cancel()
	var g sync.WaitGroup
	for _, flush := range t.flush {
		g.Go(func() {
			if err := flush(ctx); err != nil {
				logger.Warn("could not send the last telemetry", "error", err)
			}
		})
	}
	g.Wait()
}
