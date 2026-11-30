// Package gateway implements the stateless msgmcp HTTP gateway: health
// endpoints plus the authenticated MCP endpoint.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
)

// Pinger is the minimal database dependency of the gateway health checks.
type Pinger interface {
	Ping(context.Context) error
}

// Config configures the gateway HTTP server.
type Config struct {
	// Listen is the host:port the HTTP server binds to.
	Listen string
	// PublicURL is the externally visible base URL of the gateway.
	PublicURL string
	// ShutdownTimeout bounds graceful shutdown.
	ShutdownTimeout time.Duration
}

// Dependencies are the gateway's external collaborators.
type Dependencies struct {
	// Pinger checks database readiness. It may be nil in tests that only
	// exercise the MCP handler.
	Pinger Pinger
	// Connectors holds the configured connector clients. A nil registry means
	// no connectors are configured.
	Connectors *connector.Registry
	// Tokens authenticates bearer tokens. When nil, the MCP endpoint fails
	// closed with 503.
	Tokens auth.Verifier
}

// Server is the msgmcp HTTP gateway.
type Server struct {
	config     Config
	logger     *slog.Logger
	deps       Dependencies
	httpServer *http.Server

	mu       sync.Mutex
	listener net.Listener
}

// New builds a gateway server.
func New(cfg Config, logger *slog.Logger, deps Dependencies) *Server {
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = 10 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	if deps.Connectors == nil {
		registry, err := connector.NewRegistry()
		if err == nil {
			deps.Connectors = registry
		}
	}

	server := &Server{
		config: cfg,
		logger: logger,
		deps:   deps,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", server.handleHealthz)
	mux.HandleFunc("GET /readyz", server.handleReadyz)

	if deps.Tokens == nil {
		mux.HandleFunc("/mcp", handleMCPNotConfigured)
	} else {
		mcpServer := newMCPServer(logger, newTools(deps.Connectors, logger))
		mcpHandler := mcp.NewStreamableHTTPHandler(
			func(*http.Request) *mcp.Server { return mcpServer },
			&mcp.StreamableHTTPOptions{
				Stateless:                    true,
				Logger:                       logger,
				MaxRequestBodyBytes:          1 << 20,
				PropagateRequestCancellation: true,
			},
		)
		mux.Handle("/mcp", auth.HTTPMiddleware(deps.Tokens, auth.ScopeRead)(mcpHandler))
	}

	server.httpServer = &http.Server{
		Addr:              cfg.Listen,
		Handler:           requestLogger(logger, mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	return server
}

// Handler returns the HTTP handler. It is mainly useful in tests.
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Addr returns the bound listener address once Run is serving, or the
// configured address before that.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.config.Listen
}

// Run serves HTTP until ctx is canceled, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.config.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.config.Listen, err)
	}

	s.mu.Lock()
	s.listener = listener
	s.mu.Unlock()

	s.logger.Info("gateway listening",
		"addr", listener.Addr().String(),
		"public_url", s.config.PublicURL,
	)

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- s.httpServer.Serve(listener)
	}()

	select {
	case <-ctx.Done():
		s.logger.Info("gateway shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.config.ShutdownTimeout)
		defer cancel()
		if err := s.httpServer.Shutdown(shutdownCtx); err != nil {
			_ = s.httpServer.Close()
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return nil
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve: %w", err)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if s.deps.Pinger == nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.deps.Pinger.Ping(ctx); err != nil {
		s.logger.Warn("readiness check failed", "error", err)
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ready\n")
}

func handleMCPNotConfigured(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "authentication not configured", http.StatusServiceUnavailable)
}
