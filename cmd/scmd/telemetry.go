package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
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

type telemetry struct {
	tracers trace.TracerProvider
	meters  metric.MeterProvider
	stop    func()
}

// startTelemetry sends spans and metrics to the collector that the OTEL_
// variables name, or nowhere if they name none. The OpenTelemetry packages read
// the rest of their settings from those variables themselves.
func startTelemetry(ctx context.Context, c config, logger *slog.Logger) (telemetry, error) {
	if !c.telemetry {
		return telemetry{tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider(), func() {}}, nil
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { logger.Warn("telemetry", "error", err) }))

	// What the environment says comes last, so that it wins.
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(semconv.ServiceName("scmd"), semconv.ServiceVersion(buildVersion()), semconv.ServiceInstanceID(rand.Text())),
		resource.WithFromEnv())
	if err != nil {
		return telemetry{}, fmt.Errorf("telemetry: %w", err)
	}
	spans, err := otlptracehttp.New(ctx)
	if err != nil {
		return telemetry{}, fmt.Errorf("telemetry: %w", err)
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return telemetry{}, fmt.Errorf("telemetry: %w", err)
	}
	tracers := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(spans))
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)))
	stop := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTime)
		defer cancel()
		if err := errors.Join(meters.Shutdown(ctx), tracers.Shutdown(ctx)); err != nil {
			logger.Warn("could not send the last telemetry", "error", err)
		}
	}
	// Memory and goroutines of the process.
	if err := runtime.Start(runtime.WithMeterProvider(meters)); err != nil {
		stop()
		return telemetry{}, fmt.Errorf("telemetry: %w", err)
	}
	return telemetry{tracers, meters, stop}, nil
}
