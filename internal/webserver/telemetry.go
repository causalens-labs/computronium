package webserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// exporterName resolves the effective exporter for signal (TRACES or METRICS) from the OTEL_* environment,
// defaulting to none when neither OTEL_<SIGNAL>_EXPORTER nor an OTLP endpoint is configured.
//
//nolint:forbidigo // mirrors the OTel SDK, which reads these standard vars itself
func exporterName(signal string) string {
	if name := os.Getenv("OTEL_" + signal + "_EXPORTER"); name != "" {
		return name
	}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "" {
		return "otlp"
	}
	return "none"
}

// StartTelemetry installs global OTel trace and metric providers configured by standard OTEL_* env vars,
// plus Go runtime metrics; logs stay on slog. Call shutdown, with its own deadline, after dependencies close.
func StartTelemetry(ctx context.Context, logger *slog.Logger, service, version string) (shutdown func(context.Context) error, err error) {
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { logger.Error("otel", "error", err) }))
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	res, err := resource.New(ctx, resource.WithTelemetrySDK(),
		resource.WithAttributes(semconv.ServiceName(service), semconv.ServiceVersion(version)), resource.WithFromEnv())
	if err != nil {
		return nil, fmt.Errorf("otel resource: %w", err)
	}
	var shutdowns []func(context.Context) error
	shutdownAll := func(ctx context.Context) error {
		var errs []error
		for _, fn := range shutdowns {
			errs = append(errs, fn(ctx))
		}
		return errors.Join(errs...)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, shutdownAll(ctx))
		}
	}()

	// An unset OTEL_<SIGNAL>_EXPORTER reaching autoexport means otlp.
	if exporterName("TRACES") != "none" {
		exporter, spanErr := autoexport.NewSpanExporter(ctx)
		if spanErr != nil {
			return nil, fmt.Errorf("otel traces: %w", spanErr)
		}
		provider := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(exporter))
		shutdowns = append(shutdowns, provider.Shutdown)
		otel.SetTracerProvider(provider)
	}
	if exporterName("METRICS") != "none" {
		reader, readerErr := autoexport.NewMetricReader(ctx)
		if readerErr != nil {
			return nil, fmt.Errorf("otel metrics: %w", readerErr)
		}
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(reader))
		shutdowns = append(shutdowns, provider.Shutdown)
		otel.SetMeterProvider(provider)
		if err = runtime.Start(runtime.WithMeterProvider(provider)); err != nil {
			return nil, fmt.Errorf("otel runtime metrics: %w", err)
		}
	}
	return shutdownAll, nil
}

// routePath is the path part of the routed mux pattern, e.g. /items/{id}; unrouted requests have none.
func routePath(r *http.Request) (string, bool) {
	_, path, ok := strings.Cut(r.Pattern, "/")
	return "/" + path, ok
}

// routeTagger records the routed mux pattern as http.route on the server span; otelhttp names the span from it.
func routeTagger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if route, ok := routePath(r); ok {
			trace.SpanFromContext(r.Context()).SetAttributes(semconv.HTTPRoute(route))
		}
	})
}
