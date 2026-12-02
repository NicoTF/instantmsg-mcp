package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// MetricsServer serves the Prometheus endpoint on a dedicated listener so the
// MCP endpoint and its authentication middleware are not involved.
type MetricsServer struct {
	logger *slog.Logger
	server *http.Server
}

// NewMetricsServer binds addr synchronously so a configured-but-unavailable
// port fails startup instead of silently disabling metrics.
func NewMetricsServer(addr string, handler http.Handler, logger *slog.Logger) (*MetricsServer, error) {
	if addr == "" {
		return nil, nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen metrics on %s: %w", addr, err)
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	metrics := &MetricsServer{logger: logger, server: server}
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("metrics server stopped with error", "error", serveErr)
		}
	}()
	logger.Info("metrics listening", "addr", listener.Addr().String())
	return metrics, nil
}

// Close gracefully stops the metrics listener.
func (s *MetricsServer) Close() {
	if s == nil || s.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.server.Shutdown(ctx)
}
