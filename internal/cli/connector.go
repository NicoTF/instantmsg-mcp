package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/gotd/td/telegram/user"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram/store"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp"
	whatsappstore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

// runConnector dispatches the connector subcommand. The connector kind is an
// optional positional argument; Telegram stays the default for compatibility.
func runConnector(ctx context.Context, args []string, stderr io.Writer) int {
	kind := "telegram"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind = args[0]
		args = args[1:]
	}
	switch kind {
	case "telegram":
		return runTelegramConnector(ctx, args, stderr)
	case "whatsapp":
		return runWhatsAppConnector(ctx, args, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "msgmcp connector: unknown connector %q (want telegram or whatsapp)\n", kind)
		return 2
	}
}

func runTelegramConnector(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("connector", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp connector: %v\n", err)
		return 1
	}
	if err := cfg.ValidateTelegram(); err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp connector: %v\n", err)
		return 1
	}
	if len(cfg.Telegram.SendAllowlist) == 0 {
		logger.Warn("telegram send allowlist is empty; sending to any chat is allowed",
			"account_id", cfg.Telegram.AccountID)
	}

	telemetry, err := startTelemetry(ctx, cfg, logger, cfg.Observability.ServiceName+"-connector", cfg.Telegram.AccountID)
	if err != nil {
		logger.Error("configure observability", "error", err)
		return 1
	}
	defer telemetry.Close()

	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		logger.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	st := store.New(pool, cfg.Telegram.AccountID)
	if err := st.EnsureAccount(ctx); err != nil {
		logger.Error("ensure telegram account", "error", err)
		return 1
	}

	var runtime *telegram.Runtime
	runtime, err = telegram.NewRuntime(telegramRuntimeConfig(cfg), st, logger, func(ctx context.Context, status connectorv1.AccountStatus, reason string) error {
		if runtime == nil {
			return nil
		}
		return runtime.PersistStatus(ctx, status, reason)
	})
	if err != nil {
		logger.Error("create telegram runtime", "error", err)
		return 1
	}

	if err := runtime.Start(ctx, nil); err != nil {
		status := "offline"
		if errors.Is(err, user.ErrNotAuthorized) {
			status = "logged_out"
		}
		_ = st.SetAccountStatus(context.WithoutCancel(ctx), status, "", telegram.AccountCapabilities(cfg.Telegram.Mode))
		if errors.Is(err, user.ErrNotAuthorized) {
			_, _ = fmt.Fprintln(stderr, "msgmcp connector: no authorized Telegram session; run \"msgmcp login\" first")
		} else {
			logger.Error("start telegram client", "error", err)
		}
		return 1
	}
	listener, err := net.Listen("tcp", cfg.Telegram.GRPCListen)
	if err != nil {
		_ = runtime.Close()
		logger.Error("listen for connector gRPC", "addr", cfg.Telegram.GRPCListen, "error", err)
		return 1
	}
	server := connectorsdk.NewServer()
	connectorsdk.Register(server, telegram.NewService(
		cfg.Telegram.AccountID,
		cfg.Telegram.Mode,
		cfg.Telegram.SendAllowlist,
		runtime,
		logger,
	).WithMetrics(telemetry.metrics))
	healthServer := health.NewServer()
	healthpb.RegisterHealthServer(server, healthServer)
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	runtimeErr := make(chan error, 1)
	go func() { runtimeErr <- runtime.Wait(ctx) }()

	logger.Info("telegram connector listening",
		"addr", listener.Addr().String(),
		"account_id", cfg.Telegram.AccountID,
		"mode", cfg.Telegram.Mode,
	)

	exitCode := 0
	select {
	case <-ctx.Done():
	case err := <-runtimeErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("telegram client stopped", "error", err)
			exitCode = 1
		}
	case err := <-serveErr:
		if err != nil {
			logger.Error("connector gRPC stopped", "error", err)
			exitCode = 1
		}
	}

	healthServer.Shutdown()
	stopped := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		// Long-lived StreamEvents calls must not block process shutdown.
		server.Stop()
	}
	if err := runtime.Close(); err != nil {
		logger.Warn("close telegram client", "error", err)
	}
	return exitCode
}

func runLogin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("login", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	phone := fs.String("phone", "", "phone number in international format")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp login: %v\n", err)
		return 1
	}
	if *phone != "" {
		cfg.Telegram.Phone = *phone
	}
	if err := cfg.ValidateTelegram(); err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp login: %v\n", err)
		return 1
	}

	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		logger.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	st := store.New(pool, cfg.Telegram.AccountID)
	if err := st.EnsureAccount(ctx); err != nil {
		logger.Error("ensure telegram account", "error", err)
		return 1
	}

	prompter := telegram.NewTerminalPrompter(stdin, stdout)
	result, err := telegram.Login(ctx, telegramRuntimeConfig(cfg), st, prompter, logger)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp login: %v\n", err)
		return 1
	}
	if err := st.SetAccountStatus(context.WithoutCancel(ctx), "offline", result.DisplayName, telegram.AccountCapabilities(cfg.Telegram.Mode)); err != nil {
		logger.Warn("persist telegram login status", "error", err)
	}
	_, _ = fmt.Fprintf(stdout, "account: %s\nuser_id: %d\ndisplay_name: %s\n",
		cfg.Telegram.AccountID, result.UserID, result.DisplayName)
	return 0
}

func telegramRuntimeConfig(cfg *config.Config) telegram.Config {
	return telegram.Config{
		AccountID:          cfg.Telegram.AccountID,
		Mode:               cfg.Telegram.Mode,
		APIID:              cfg.Telegram.APIID,
		APIHash:            cfg.Telegram.APIHashValue,
		BotToken:           cfg.Telegram.BotTokenValue,
		Phone:              cfg.Telegram.Phone,
		SessionKey:         cfg.Telegram.SessionKeyBytes,
		MaxFloodWait:       cfg.Telegram.MaxFloodWaitDuration,
		RateLimitPerSecond: cfg.Telegram.RateLimitPerSecond,
		RateLimitBurst:     cfg.Telegram.RateLimitBurst,
	}
}

func runWhatsAppConnector(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("connector", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp connector: %v\n", err)
		return 1
	}
	if err := cfg.ValidateWhatsApp(); err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp connector: %v\n", err)
		return 1
	}
	if len(cfg.WhatsApp.SendAllowlist) == 0 {
		logger.Warn("whatsapp send allowlist is empty; sending to any known chat is allowed",
			"account_id", cfg.WhatsApp.AccountID)
	}

	telemetry, err := startTelemetry(ctx, cfg, logger, cfg.Observability.ServiceName+"-connector", cfg.WhatsApp.AccountID)
	if err != nil {
		logger.Error("configure observability", "error", err)
		return 1
	}
	defer telemetry.Close()

	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		logger.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	st := whatsappstore.New(pool, cfg.WhatsApp.AccountID)
	if err := st.EnsureAccount(ctx); err != nil {
		logger.Error("ensure whatsapp account", "error", err)
		return 1
	}
	lock, err := whatsapp.AcquireAccountLock(ctx, cfg.Database.URL, cfg.WhatsApp.AccountID)
	if err != nil {
		if errors.Is(err, whatsapp.ErrAccountLocked) {
			_, _ = fmt.Fprintln(stderr, "msgmcp connector: another WhatsApp connector instance is already running for this account")
		} else {
			logger.Error("acquire whatsapp account lock", "error", err)
		}
		return 1
	}
	defer func() { _ = lock.Close(context.Background()) }()

	runtime, err := whatsapp.NewRuntime(ctx, whatsappRuntimeConfig(cfg), st, logger)
	if err != nil {
		logger.Error("create whatsapp runtime", "error", err)
		return 1
	}
	if err := runtime.Start(ctx); err != nil {
		if errors.Is(err, whatsapp.ErrNotPaired) {
			_ = st.SetAccountStatus(context.WithoutCancel(ctx), "logged_out", "", whatsapp.AccountCapabilities())
			_, _ = fmt.Fprintln(stderr, "msgmcp connector: no paired WhatsApp device; run \"msgmcp pair\" first")
		} else {
			logger.Error("start whatsapp client", "error", err)
		}
		_ = runtime.Close()
		return 1
	}

	listener, err := net.Listen("tcp", cfg.WhatsApp.GRPCListen)
	if err != nil {
		_ = runtime.Close()
		logger.Error("listen for connector gRPC", "addr", cfg.WhatsApp.GRPCListen, "error", err)
		return 1
	}
	server := connectorsdk.NewServer()
	connectorsdk.Register(server, whatsapp.NewService(
		cfg.WhatsApp.AccountID,
		cfg.WhatsApp.SendAllowlist,
		runtime,
		logger,
	))
	healthServer := health.NewServer()
	healthpb.RegisterHealthServer(server, healthServer)
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	runtimeErr := make(chan error, 1)
	go func() { runtimeErr <- runtime.Wait(ctx) }()

	logger.Info("whatsapp connector listening",
		"addr", listener.Addr().String(),
		"account_id", cfg.WhatsApp.AccountID,
	)

	exitCode := 0
	select {
	case <-ctx.Done():
	case err := <-runtimeErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("whatsapp connector stopped", "error", err)
			exitCode = 1
		}
	case err := <-serveErr:
		if err != nil {
			logger.Error("connector gRPC stopped", "error", err)
			exitCode = 1
		}
	}

	healthServer.Shutdown()
	stopped := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		// Long-lived StreamEvents calls must not block process shutdown.
		server.Stop()
	}
	if err := runtime.Close(); err != nil {
		logger.Warn("close whatsapp client", "error", err)
	}
	return exitCode
}

func whatsappRuntimeConfig(cfg *config.Config) whatsapp.Config {
	return whatsapp.Config{
		AccountID:       cfg.WhatsApp.AccountID,
		StoreURL:        cfg.WhatsApp.StoreURL,
		StoreSchema:     cfg.WhatsApp.StoreSchema,
		PairSyncTimeout: cfg.WhatsApp.PairSyncTimeoutDuration,
	}
}
