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
	"net/url"
	"strings"
	"sync"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/NicoTF/instantmsg-mcp/internal/audit"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/media"
	"github.com/NicoTF/instantmsg-mcp/internal/observability"
	"github.com/NicoTF/instantmsg-mcp/internal/policy"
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
	// OAuth, when non-nil, enables OAuth 2.0 Protected Resource Metadata and
	// advertises it in authentication challenges.
	OAuth *OAuthMetadata
	// MaxRequestBodyBytes bounds the MCP HTTP request body. Media uploads are
	// base64 encoded, so this must be larger than the media upload limit.
	MaxRequestBodyBytes int64
}

// OAuthMetadata describes the protected resource published under
// /.well-known/oauth-protected-resource (RFC 9728).
type OAuthMetadata struct {
	// Resource is the RFC 8707 resource indicator clients must request.
	Resource string
	// AuthorizationServers lists the accepted authorization server issuers.
	AuthorizationServers []string
	// Scopes are the scopes this gateway understands.
	Scopes []string
	// ClockSkew is applied to token expiration checks.
	ClockSkew time.Duration
}

// PolicySource provides the current policy snapshot.
type PolicySource interface {
	Current() *policy.Snapshot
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
	// Policy is the reloadable send policy. When nil, the default policy
	// applies: reads allowed, sends denied.
	Policy PolicySource
	// Limits enforces volume guardrails. When nil, no limits are applied.
	Limits policy.Limiter
	// Audit records every write attempt. When nil, auditing is disabled (tests
	// only); production always configures it.
	Audit audit.Recorder
	// Confirmations signs MRTR confirmation state. When nil, policies that
	// require confirmation fail closed.
	Confirmations *Confirmation
	// Messages is the gateway read model used by search and event tools.
	Messages MessageStore
	// Media is the on-disk media cache. When nil, downloads are not cached.
	Media *media.Cache
	// MediaConfig carries the media limits for the MCP tools.
	MediaConfig MediaConfig
	// Notifier receives ingester events for wait_for_events and
	// resources/updated. When nil, one is created.
	Notifier *Notifier
	// Metrics records Prometheus tool, send and HTTP metrics. When nil, metrics
	// are disabled (tests).
	Metrics *observability.Metrics
	// Now is the clock used by policy evaluation and audit. Defaults to
	// time.Now.
	Now func() time.Time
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

	if deps.Notifier == nil {
		deps.Notifier = NewNotifier(logger)
	}
	if cfg.MaxRequestBodyBytes <= 0 {
		cfg.MaxRequestBodyBytes = 1 << 20
	}
	server := &Server{
		config: cfg,
		logger: logger,
		deps:   deps,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", server.handleHealthz)
	mux.HandleFunc("GET /readyz", server.handleReadyz)

	if cfg.OAuth != nil {
		metadata := &oauthex.ProtectedResourceMetadata{
			Resource:               cfg.OAuth.Resource,
			AuthorizationServers:   append([]string(nil), cfg.OAuth.AuthorizationServers...),
			ScopesSupported:        append([]string(nil), cfg.OAuth.Scopes...),
			BearerMethodsSupported: []string{"header"},
			ResourceName:           "msgmcp",
		}
		metadataHandler := mcpauth.ProtectedResourceMetadataHandler(metadata)
		_, paths := protectedResourcePaths(cfg.PublicURL)
		for _, path := range paths {
			mux.Handle(path, metadataHandler)
		}
	}

	if deps.Tokens == nil {
		mux.HandleFunc("/mcp", handleMCPNotConfigured)
	} else {
		mcpServer := newMCPServer(logger, newTools(deps.Connectors, logger, deps), deps.Notifier)
		mcpHandler := mcp.NewStreamableHTTPHandler(
			func(*http.Request) *mcp.Server { return mcpServer },
			&mcp.StreamableHTTPOptions{
				Stateless:                    true,
				Logger:                       logger,
				MaxRequestBodyBytes:          cfg.MaxRequestBodyBytes,
				PropagateRequestCancellation: true,
			},
		)
		options := auth.MiddlewareOptions{}
		if cfg.OAuth != nil {
			primary, _ := protectedResourcePaths(cfg.PublicURL)
			options.ResourceMetadataURL = resourceMetadataURL(cfg.PublicURL, primary)
			options.ClockSkew = cfg.OAuth.ClockSkew
		}
		mux.Handle("/mcp", auth.HTTPMiddleware(deps.Tokens, options)(mcpHandler))
	}

	handler := withTraceContext(requestLogger(logger, mux))
	server.httpServer = &http.Server{
		Addr:              cfg.Listen,
		Handler:           observability.HTTPMiddleware(handler, deps.Metrics, "msgmcp.gateway"),
		ReadHeaderTimeout: 5 * time.Second,
		// Media uploads are base64 JSON and can be tens of megabytes.
		ReadTimeout: 120 * time.Second,
		// Long-lived subscriptions/listen streams and wait_for_events
		// long-polls must not be cut off by the server.
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}
	return server
}

// protectedResourcePaths returns the canonical metadata path and the paths the
// gateway serves it on. RFC 9728 inserts the resource path after the well-known
// prefix; serving both the base URL and the /mcp endpoint variant covers common
// client discovery strategies.
func protectedResourcePaths(publicURL string) (string, []string) {
	const base = "/.well-known/oauth-protected-resource"
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return base, []string{base}
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	primary := base + path
	paths := []string{primary}
	endpoint := primary + "/mcp"
	if path == "" {
		endpoint = base + "/mcp"
	}
	if endpoint != primary {
		paths = append(paths, endpoint)
	}
	return primary, paths
}

// resourceMetadataURL builds the absolute URL advertised in authentication
// challenges.
func resourceMetadataURL(publicURL, path string) string {
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return strings.TrimSuffix(publicURL, "/") + path
	}
	parsed.Path = path
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

// Notifier returns the gateway notifier so the ingester can wake waiters and
// emit resource updates.
func (s *Server) Notifier() *Notifier {
	return s.deps.Notifier
}

// Close stops background notification work.
func (s *Server) Close() {
	if s.deps.Notifier != nil {
		s.deps.Notifier.Close()
	}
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
	defer s.Close()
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
