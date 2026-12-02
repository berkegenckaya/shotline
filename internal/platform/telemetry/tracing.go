package telemetry

import (
	"context"
	"errors"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

// SetupTracing installs the global tracer provider and W3C trace-context
// propagation, and returns a function that flushes pending spans.
//
// Spans are exported over OTLP only when OTEL_EXPORTER_OTLP_ENDPOINT is
// set (the exporter reads it and the other standard OTEL_* variables
// itself). Without it the provider records nothing, but context still
// propagates: a trace started upstream continues downstream.
func SetupTracing(ctx context.Context, service string) (shutdown func(context.Context) error, err error) {
	// Propagation is set up either way: it is what carries a trace id from
	// an HTTP request into an outbox row and on into a consumer.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracegrpc.New(ctx)
	if err != nil {
		return nil, err
	}
	res, err := resource.Merge(resource.Default(),
		resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceName(service)))
	if err != nil && !errors.Is(err, resource.ErrSchemaURLConflict) {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp), // export in the background, in batches
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}
