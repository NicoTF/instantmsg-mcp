package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"rsc.io/qr"

	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
)

// pairClientDisplay is the companion display name WhatsApp requires. It must be
// formatted as "Browser (OS)" and match a common device.
const pairClientDisplay = "Chrome (Linux)"

// PairOptions configures the interactive WhatsApp linking flow.
type PairOptions struct {
	// Phone selects the pairing-code flow. QR selects the QR-code flow.
	Phone string
	QR    bool
	// Force replaces an existing linked device.
	Force bool
	// SyncTimeout is how long the initial history sync is imported after a
	// successful link. Zero skips the grace period.
	SyncTimeout time.Duration
	Output      io.Writer
}

// PairResult describes a successful link.
type PairResult struct {
	JID             string
	DisplayName     string
	HistorySyncs    int64
	SyncInterrupted bool
}

type pairStats struct {
	mu       sync.Mutex
	seen     int64
	progress int32
	lastSync time.Time
}

func (s *pairStats) record(progress uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen++
	s.progress = int32(progress) //nolint:gosec // progress is 0..100
	s.lastSync = time.Now()
}

func (s *pairStats) snapshot() (int64, int32, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen, s.progress, s.lastSync
}

// Pair links a new WhatsApp device and imports the initial history sync. The
// caller must hold the account advisory lock.
func Pair(ctx context.Context, cfg Config, st *wastore.Store, opts PairOptions, logger *slog.Logger) (PairResult, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.Output == nil {
		opts.Output = io.Discard
	}
	phone := strings.TrimSpace(opts.Phone)
	if opts.QR == (phone != "") {
		return PairResult{}, errors.New("choose exactly one of --phone or --qr")
	}
	if opts.SyncTimeout < 0 {
		return PairResult{}, errors.New("sync timeout must not be negative")
	}

	container, err := openContainer(ctx, cfg, logger)
	if err != nil {
		return PairResult{}, err
	}
	defer func() { _ = container.Close() }()

	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return PairResult{}, fmt.Errorf("load whatsapp device: %w", err)
	}
	if device.ID != nil {
		if !opts.Force {
			return PairResult{}, errors.New("account is already paired; re-run with --force to replace the linked device")
		}
		if err := device.Delete(ctx); err != nil {
			return PairResult{}, fmt.Errorf("delete existing whatsapp device: %w", err)
		}
		device = container.NewDevice()
	}

	client := whatsmeow.NewClient(device, newWhatsAppLogger(logger))
	qrChan, err := client.GetQRChannel(ctx)
	if err != nil {
		return PairResult{}, fmt.Errorf("prepare whatsapp pairing: %w", err)
	}

	normalizer := newNormalizer(cfg.AccountID, st, logger)
	normalizer.setLIDResolver(container.LIDMap)
	normalizer.setContacts(&deviceContacts{device: device})
	normalizer.setWebParser(client.ParseWebMessage)
	stats := &pairStats{}
	handlerID := client.AddEventHandler(func(evt any) {
		switch event := evt.(type) {
		case *events.Message:
			_ = normalizer.handleMessage(ctx, event)
		case *events.Receipt:
			if err := normalizer.handleReceipt(ctx, event); err != nil {
				logger.Warn("whatsapp pairing receipt failed", "error", err)
			}
		case *events.MarkChatAsRead:
			if err := normalizer.handleMarkChatAsRead(ctx, event); err != nil {
				logger.Warn("whatsapp pairing read sync failed", "error", err)
			}
		case *events.GroupInfo:
			_ = normalizer.handleGroupInfo(ctx, event)
		case *events.JoinedGroup:
			_ = normalizer.handleJoinedGroup(ctx, &event.GroupInfo)
		case *events.Contact:
			if err := normalizer.handleContact(ctx, event.JID, types.EmptyJID); err != nil {
				logger.Warn("whatsapp pairing contact update failed", "error", err)
			}
		case *events.PushName:
			if err := normalizer.handleContact(ctx, event.JID, event.JIDAlt); err != nil {
				logger.Warn("whatsapp pairing push name update failed", "error", err)
			}
		case *events.BusinessName:
			if err := normalizer.handleContact(ctx, event.JID, types.EmptyJID); err != nil {
				logger.Warn("whatsapp pairing business name update failed", "error", err)
			}
		case *events.HistorySync:
			if event.Data != nil {
				stats.record(event.Data.GetProgress())
			}
			if err := normalizer.handleHistorySync(ctx, event.Data); err != nil {
				logger.Warn("whatsapp history sync import failed", "error", err)
			}
		case *events.PairError:
			logger.Error("whatsapp pairing failed", "account_id", cfg.AccountID, "error", event.Error)
		}
	})
	defer client.RemoveEventHandler(handlerID)

	if err := client.ConnectContext(ctx); err != nil {
		return PairResult{}, fmt.Errorf("connect whatsapp client: %w", err)
	}
	defer client.Disconnect()

	if opts.QR {
		_, _ = fmt.Fprintln(opts.Output, "Scan this QR code in WhatsApp > Linked devices:")
	}
	pairErr := waitForPairing(ctx, client, qrChan, opts, phone, opts.Output)
	if pairErr != nil {
		return PairResult{}, pairErr
	}
	client.WaitForConnection(30 * time.Second)

	jid := ""
	if client.Store.ID != nil {
		jid = client.Store.ID.String()
	}
	displayName := strings.TrimSpace(client.Store.PushName)
	_, _ = fmt.Fprintf(opts.Output, "paired as %s (%s)\n", jid, displayName)

	result := PairResult{JID: jid, DisplayName: displayName}
	if opts.SyncTimeout > 0 {
		_, _ = fmt.Fprintf(opts.Output, "importing initial history sync (up to %s, Ctrl-C to skip)\n", opts.SyncTimeout)
		result.SyncInterrupted = waitForHistory(ctx, opts.Output, stats, opts.SyncTimeout)
	}
	seen, _, _ := stats.snapshot()
	result.HistorySyncs = seen

	statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := st.SetAccountStatus(statusCtx, "offline", displayName, AccountCapabilities()); err != nil {
		logger.Warn("persist whatsapp pairing status", "error", err)
	}
	return result, nil
}

// waitForPairing drives the pairing-code or QR flow until WhatsApp confirms the
// link or the flow times out.
func waitForPairing(ctx context.Context, client *whatsmeow.Client, qrChan <-chan whatsmeow.QRChannelItem, opts PairOptions, phone string, output io.Writer) error {
	codeRequested := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-qrChan:
			if !ok {
				return errors.New("whatsapp pairing channel closed unexpectedly")
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				if opts.QR {
					if err := renderQR(output, item.Code); err != nil {
						return err
					}
					continue
				}
				if codeRequested {
					continue
				}
				codeRequested = true
				code, err := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, pairClientDisplay)
				if err != nil {
					return fmt.Errorf("request pairing code: %w", err)
				}
				_, _ = fmt.Fprintf(output, "pairing code: %s\n", formatPairCode(code))
				_, _ = fmt.Fprintln(output, "Enter it on the phone in WhatsApp > Linked devices > Link with phone number instead.")
			case whatsmeow.QRChannelSuccess.Event:
				return nil
			case whatsmeow.QRChannelTimeout.Event:
				return errors.New("whatsapp pairing timed out")
			case whatsmeow.QRChannelEventError:
				if item.Error != nil {
					return fmt.Errorf("whatsapp pairing failed: %w", item.Error)
				}
				return errors.New("whatsapp pairing failed")
			case whatsmeow.QRChannelEventPasskeyRequest:
				return errors.New("whatsapp pairing requires a passkey, which is not supported; use another device or pair with a code")
			default:
				// Passkey confirmations and other informational events are ignored.
			}
		}
	}
}

// waitForHistory waits for the initial history sync chunks. It returns true when
// the wait was interrupted by the context.
func waitForHistory(ctx context.Context, output io.Writer, stats *pairStats, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	lastProgress := int32(-1)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintln(output, "history import interrupted")
			return true
		case <-ticker.C:
		}
		if time.Now().After(deadline) {
			_, _ = fmt.Fprintln(output, "history import window elapsed")
			return false
		}
		_, progress, lastSync := stats.snapshot()
		if progress != lastProgress && progress > 0 {
			_, _ = fmt.Fprintf(output, "history sync progress: %d%%\n", progress)
			lastProgress = progress
		}
		if progress >= 100 && !lastSync.IsZero() && time.Since(lastSync) > 3*time.Second {
			_, _ = fmt.Fprintln(output, "history import complete")
			return false
		}
	}
}

// formatPairCode formats the eight-character pairing code as XXXX-XXXX.
func formatPairCode(code string) string {
	if len(code) == 8 {
		return code[:4] + "-" + code[4:]
	}
	return code
}

// renderQR writes a QR code to w using half-block glyphs so it scans from a
// terminal. Both stdout of an interactive compose run and tests use it.
func renderQR(w io.Writer, code string) error {
	encoded, err := qr.Encode(code, qr.M)
	if err != nil {
		return fmt.Errorf("encode qr code: %w", err)
	}
	const quiet = 2
	width := encoded.Size + quiet*2
	blackAt := func(x, y int) bool {
		if x < quiet || y < quiet || x >= quiet+encoded.Size || y >= quiet+encoded.Size {
			return false
		}
		return encoded.Black(x-quiet, y-quiet)
	}
	var builder strings.Builder
	for y := 0; y < width; y += 2 {
		for x := 0; x < width; x++ {
			top := blackAt(x, y)
			bottom := y+1 < width && blackAt(x, y+1)
			switch {
			case top && bottom:
				builder.WriteRune('█')
			case top:
				builder.WriteRune('▀')
			case bottom:
				builder.WriteRune('▄')
			default:
				builder.WriteRune(' ')
			}
		}
		builder.WriteRune('\n')
	}
	_, err = io.WriteString(w, builder.String())
	return err
}
