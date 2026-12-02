package observability

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TraceConfig configures the OpenTelemetry tracer provider.
type TraceConfig struct {
	ServiceName  string
	Environment  string
	Version      string
	InstanceID   string
	OTLPEndpoint string
	SampleRatio  float64
}

// Tracing owns the tracer provider and flushes spans on shutdown.
type Tracing struct {
	provider *sdktrace.TracerProvider
	logger   *slog.Logger
}

// SetupTracing installs the global tracer provider and W3C propagator. An empty
// OTLP endpoint still yields valid span contexts and W3C propagation, but the
// spans are not exported.
func SetupTracing(ctx context.Context, cfg TraceConfig, logger *slog.Logger) (*Tracing, error) {
	if logger == nil {
		logger = slog.Default()
	}
	serviceName := strings.TrimSpace(cfg.ServiceName)
	if serviceName == "" {
		serviceName = "msgmcp"
	}
	instanceID := strings.TrimSpace(cfg.InstanceID)
	if instanceID == "" {
		if hostname, err := os.Hostname(); err == nil {
			instanceID = hostname
		}
	}
	environment := strings.TrimSpace(cfg.Environment)
	if environment == "" {
		environment = "development"
	}

	attributes := []attribute.KeyValue{
		attribute.String("service.name", serviceName),
		attribute.String("service.version", cfg.Version),
		attribute.String("service.instance.id", instanceID),
		attribute.String("deployment.environment.name", environment),
	}
	res, err := resource.New(ctx, resource.WithAttributes(attributes...))
	if err != nil {
		return nil, fmt.Errorf("otel resource: %w", err)
	}

	ratio := cfg.SampleRatio
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))

	options := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	}
	endpoint := strings.TrimSpace(cfg.OTLPEndpoint)
	if endpoint != "" {
		exporter, exportErr := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
		if exportErr != nil {
			return nil, fmt.Errorf("otel otlp exporter: %w", exportErr)
		}
		options = append(options, sdktrace.WithBatcher(exporter))
	} else {
		logger.Debug("otel trace export disabled: observability.otlp_endpoint is empty")
	}

	provider := sdktrace.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Warn("opentelemetry error", "error", err)
	}))
	return &Tracing{provider: provider, logger: logger}, nil
}

// Shutdown flushes pending spans and disables the global provider. It is safe
// to call on a nil value.
func (t *Tracing) Shutdown(ctx context.Context) {
	if t == nil || t.provider == nil {
		return
	}
	if err := t.provider.Shutdown(ctx); err != nil {
		t.logger.Warn("flush opentelemetry spans", "error", err)
	}
	otel.SetTracerProvider(noop.NewTracerProvider())
}

// Tracer returns a named tracer from the global provider.
func Tracer(name string) trace.Tracer {
	return otel.Tracer(name)
}
