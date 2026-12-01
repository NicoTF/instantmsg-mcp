package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp"
	whatsappstore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
)

// runPair links a WhatsApp account with a pairing code or a QR code.
func runPair(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("pair", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	phone := fs.String("phone", "", "phone number in international format for the pairing code")
	qr := fs.Bool("qr", false, "show a QR code instead of a pairing code")
	force := fs.Bool("force", false, "replace an existing linked device")
	syncTimeout := fs.Duration("sync-timeout", -1, "how long to import the initial history sync (default: whatsapp.pair_sync_timeout)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	phoneNumber := strings.TrimSpace(*phone)
	if *qr && phoneNumber != "" {
		_, _ = fmt.Fprintln(stderr, "msgmcp pair: choose exactly one of --phone or --qr")
		return 2
	}
	if !*qr && phoneNumber == "" {
		_, _ = fmt.Fprintln(stderr, "msgmcp pair: --phone is required unless --qr is set")
		return 2
	}
	if *syncTimeout < 0 && *syncTimeout != -1 {
		_, _ = fmt.Fprintln(stderr, "msgmcp pair: --sync-timeout must not be negative")
		return 2
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp pair: %v\n", err)
		return 1
	}
	if err := cfg.ValidateWhatsApp(); err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp pair: %v\n", err)
		return 1
	}
	if *syncTimeout >= 0 {
		cfg.WhatsApp.PairSyncTimeoutDuration = *syncTimeout
	}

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
			_, _ = fmt.Fprintln(stderr, "msgmcp pair: stop the WhatsApp connector before pairing; another instance holds the account lock")
		} else {
			logger.Error("acquire whatsapp account lock", "error", err)
		}
		return 1
	}
	defer func() { _ = lock.Close(context.Background()) }()

	if err := st.SetAccountStatus(ctx, "pairing", "", whatsapp.AccountCapabilities()); err != nil {
		logger.Warn("persist whatsapp pairing status", "error", err)
	}
	result, pairErr := whatsapp.Pair(ctx, whatsappRuntimeConfig(cfg), st, whatsapp.PairOptions{
		Phone:       *phone,
		QR:          *qr,
		Force:       *force,
		SyncTimeout: cfg.WhatsApp.PairSyncTimeoutDuration,
		Output:      stdout,
	}, logger)
	if pairErr != nil {
		_ = st.SetAccountStatus(context.WithoutCancel(ctx), "offline", "", whatsapp.AccountCapabilities())
		_, _ = fmt.Fprintf(stderr, "msgmcp pair: %v\n", pairErr)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "account: %s\njid: %s\ndisplay_name: %s\nhistory_syncs: %d\n",
		cfg.WhatsApp.AccountID, result.JID, result.DisplayName, result.HistorySyncs)
	if result.SyncInterrupted {
		_, _ = fmt.Fprintln(stdout, "history import was interrupted; the connector will import remaining chunks on its next start")
	}
	return 0
}
