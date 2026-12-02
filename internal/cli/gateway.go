package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NicoTF/instantmsg-mcp/internal/audit"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/gateway"
	"github.com/NicoTF/instantmsg-mcp/internal/policy"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

func runGateway(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("gateway", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp: %v\n", err)
		return 1
	}

	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		logger.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	runtime, err := newConnectorRuntime(ctx, cfg, logger)
	if err != nil {
		logger.Error("start connectors", "error", err)
		return 1
	}
	defer runtime.close()

	policyManager, err := policy.NewManager(policy.ManagerOptions{
		Path:   cfg.Gateway.PolicyFile,
		Logger: logger,
	})
	if err != nil {
		logger.Error("load policy", "error", err)
		return 1
	}
	logger.Info("policy loaded", "snapshot", policyManager.Current().Describe())
	go policyManager.Run(ctx)

	var confirmations *gateway.Confirmation
	if len(cfg.Gateway.ConfirmationKeyBytes) > 0 {
		confirmations, err = gateway.NewConfirmation(cfg.Gateway.ConfirmationKeyBytes, cfg.Gateway.ConfirmationDuration, time.Now)
		if err != nil {
			logger.Error("configure confirmations", "error", err)
			return 1
		}
	}
	if policyManager.Current().HasConfirm() && confirmations == nil {
		logger.Error("policy requires human confirmation but gateway.confirmation_key is not set")
		return 1
	}
	if cfg.Gateway.PolicyFile != "" {
		go watchSIGHUP(ctx, policyManager, logger)
	}

	verifier, oauthMetadata, err := buildTokenVerifier(ctx, cfg, pool, logger)
	if err != nil {
		logger.Error("configure authentication", "error", err)
		return 1
	}

	server := gateway.New(gateway.Config{
		Listen:          cfg.Gateway.Listen,
		PublicURL:       cfg.Gateway.PublicURL,
		ShutdownTimeout: cfg.Gateway.Shutdown,
		OAuth:           oauthMetadata,
	}, logger, gateway.Dependencies{
		Pinger:        pool,
		Connectors:    runtime.registry,
		Tokens:        verifier,
		Policy:        policyManager,
		Limits:        policy.NewLimiter(pool),
		Audit:         audit.NewStore(pool),
		Confirmations: confirmations,
		Now:           time.Now,
	})

	if err := server.Run(ctx); err != nil {
		logger.Error("gateway stopped with error", "error", err)
		return 1
	}
	logger.Info("gateway stopped")
	return 0
}

// buildTokenVerifier wires static tokens, OAuth and the protected-resource
// metadata. OAuth is enabled only when an issuer is configured.
func buildTokenVerifier(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, logger *slog.Logger) (auth.Verifier, *gateway.OAuthMetadata, error) {
	static := auth.NewStore(pool)
	if cfg.OAuth.Issuer == "" {
		return static, nil, nil
	}

	verifier, err := auth.NewOAuthVerifier(ctx, auth.OAuthConfig{
		Issuer:     cfg.OAuth.Issuer,
		Audience:   cfg.OAuth.Audience,
		JWKSURL:    cfg.OAuth.JWKSURL,
		Algorithms: cfg.OAuth.Algorithms,
		ClockSkew:  cfg.OAuth.ClockSkewDuration,
	})
	if err != nil {
		return nil, nil, err
	}

	chain := auth.NewChain(static, verifier)
	if !cfg.OAuth.AllowStaticTokens {
		chain = auth.NewChain(nil, verifier)
		logger.Info("static bearer tokens are disabled; OAuth only")
	}
	metadata := &gateway.OAuthMetadata{
		Resource:             cfg.OAuth.Audience,
		AuthorizationServers: []string{cfg.OAuth.Issuer},
		Scopes:               auth.KnownScopes,
		ClockSkew:            cfg.OAuth.ClockSkewDuration,
	}
	logger.Info("oauth resource server enabled",
		"issuer", cfg.OAuth.Issuer,
		"audience", cfg.OAuth.Audience,
		"algorithms", cfg.OAuth.Algorithms,
	)
	return chain, metadata, nil
}

// watchSIGHUP forces a policy reload, so the kill switch can be armed without
// waiting for the polling interval.
func watchSIGHUP(ctx context.Context, manager *policy.Manager, logger *slog.Logger) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	defer signal.Stop(signals)
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			if err := manager.Reload(); err != nil {
				logger.Error("policy reload failed", "error", err)
				continue
			}
			logger.Info("policy reloaded", "snapshot", manager.Current().Describe())
		}
	}
}

type connectorRuntime struct {
	registry *connector.Registry
	close    func()
}

func newConnectorRuntime(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*connectorRuntime, error) {
	entries := make([]connector.Entry, 0, len(cfg.Gateway.Connectors)+1)
	closers := make([]func(), 0, len(cfg.Gateway.Connectors)+1)
	closeAll := func() {
		for _, closer := range closers {
			closer()
		}
	}

	for _, endpoint := range cfg.Gateway.Connectors {
		connection, err := connectorsdk.Dial(ctx, endpoint.Address)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("dial connector %s: %w", endpoint.AccountID, err)
		}
		closers = append(closers, func() { _ = connection.Close() })
		entries = append(entries, connector.Entry{
			AccountID: endpoint.AccountID,
			Client:    connectorsdk.NewClient(connection),
		})
		logger.Info("registered remote connector", "account_id", endpoint.AccountID, "address", endpoint.Address)
	}

	if cfg.Gateway.FakeConnector {
		connection, stop, err := connectorsdk.DialInProcess(ctx, fake.New())
		if err != nil {
			closeAll()
			return nil, err
		}
		closers = append(closers, stop)
		entries = append(entries, connector.Entry{
			AccountID: fake.AccountID,
			Client:    connectorsdk.NewClient(connection),
		})
		logger.Warn("fake connector enabled: serving deterministic demo data (development only)")
	}

	registry, err := connector.NewRegistry(entries...)
	if err != nil {
		closeAll()
		return nil, err
	}
	return &connectorRuntime{registry: registry, close: closeAll}, nil
}
