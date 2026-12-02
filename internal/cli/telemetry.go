package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/observability"
	"github.com/NicoTF/instantmsg-mcp/internal/version"
)

// processTelemetry groups the observability resources of a long-running
// gateway or connector process.
type processTelemetry struct {
	metrics *observability.Metrics
	tracing *observability.Tracing
	server  *observability.MetricsServer
}

// startTelemetry initializes metrics, the metrics listener and OpenTelemetry.
// A missing metrics listener or OTLP endpoint disables that part without
// failing the process.
func startTelemetry(ctx context.Context, cfg *config.Config, logger *slog.Logger, serviceName, instanceID string) (*processTelemetry, error) {
	metrics := observability.NewMetrics(version.Version, version.Commit)
	tracing, err := observability.SetupTracing(ctx, observability.TraceConfig{
		ServiceName:  serviceName,
		Environment:  cfg.Observability.Environment,
		Version:      version.Version,
		InstanceID:   instanceID,
		OTLPEndpoint: cfg.Observability.OTLPEndpoint,
		SampleRatio:  cfg.Observability.TraceSampleRatio,
	}, logger)
	if err != nil {
		return nil, err
	}
	server, err := observability.NewMetricsServer(cfg.Observability.MetricsListen, metrics.Handler(), logger)
	if err != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tracing.Shutdown(shutdownCtx)
		return nil, err
	}
	return &processTelemetry{metrics: metrics, tracing: tracing, server: server}, nil
}

// Close flushes spans and stops the metrics listener.
func (p *processTelemetry) Close() {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.tracing.Shutdown(ctx)
	p.server.Close()
}
