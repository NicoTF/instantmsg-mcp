package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wmstore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the pgx database/sql driver used by whatsmeow

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
)

// ErrNotPaired is returned when the connector starts without a linked device.
var ErrNotPaired = errors.New("no paired WhatsApp device; run \"msgmcp pair\" first")

const (
	statusTransitionTimeout = 5 * time.Second
	unreadReconcileTimeout  = 30 * time.Second
	titleBackfillTimeout    = 60 * time.Second
	historyImportWorkers    = 2
)

// Config is the runtime configuration of one WhatsApp account.
type Config struct {
	AccountID   string
	StoreURL    string
	StoreSchema string
	// PairSyncTimeout bounds how long the pair command imports history after a
	// successful link.
	PairSyncTimeout time.Duration
}

// Runtime owns the whatsmeow client, the connector store and the event
// normalization loop.
type Runtime struct {
	cfg        Config
	store      *wastore.Store
	container  *sqlstore.Container
	client     *whatsmeow.Client
	normalizer *normalizer
	contacts   *deviceContacts
	logger     *slog.Logger

	eventCtx    context.Context
	eventCancel context.CancelFunc
	exit        chan error
	exitOnce    sync.Once
	backfill    sync.Once
	historySem  chan struct{}
	banTimer    *time.Timer

	status      atomic.Int32
	historySeen atomic.Int64
	historyDone atomic.Int64

	mu          sync.Mutex
	displayName string
	ownJID      types.JID
}

// deviceContacts lazily resolves the whatsmeow contact store, which is created
// only after pairing succeeds.
type deviceContacts struct {
	device *wmstore.Device
}

func (c *deviceContacts) GetContact(ctx context.Context, user types.JID) (types.ContactInfo, error) {
	if c == nil || c.device == nil || c.device.Contacts == nil {
		return types.ContactInfo{}, nil
	}
	return c.device.Contacts.GetContact(ctx, user)
}

// NewRuntime opens the whatsmeow session and prepares the event loop. Call
// Start to connect.
func NewRuntime(ctx context.Context, cfg Config, st *wastore.Store, logger *slog.Logger) (*Runtime, error) {
	if logger == nil {
		logger = slog.Default()
	}
	container, err := openContainer(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = container.Close()
		return nil, fmt.Errorf("load whatsapp device: %w", err)
	}
	return newRuntimeWithDevice(cfg, st, container, device, logger), nil
}

func newRuntimeWithDevice(cfg Config, st *wastore.Store, container *sqlstore.Container, device *wmstore.Device, logger *slog.Logger) *Runtime {
	client := whatsmeow.NewClient(device, newWhatsAppLogger(logger))
	eventCtx, eventCancel := context.WithCancel(context.Background())
	runtime := &Runtime{
		cfg:         cfg,
		store:       st,
		container:   container,
		client:      client,
		normalizer:  newNormalizer(cfg.AccountID, st, logger),
		contacts:    &deviceContacts{device: device},
		logger:      logger,
		eventCtx:    eventCtx,
		eventCancel: eventCancel,
		exit:        make(chan error, 1),
		historySem:  make(chan struct{}, historyImportWorkers),
	}
	runtime.status.Store(int32(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE))
	runtime.normalizer.setLIDResolver(container.LIDMap)
	runtime.normalizer.setContacts(runtime.contacts)
	runtime.normalizer.setWebParser(client.ParseWebMessage)
	client.AddEventHandler(runtime.handleEvent)
	return runtime
}

// Start connects the client. It fails with ErrNotPaired when the database has
// no linked device.
func (r *Runtime) Start(ctx context.Context) error {
	if r.client.Store.ID == nil {
		return ErrNotPaired
	}
	r.refreshIdentity()
	r.reconcileUnread(ctx)
	if err := r.client.ConnectContext(ctx); err != nil {
		return fmt.Errorf("connect whatsapp client: %w", err)
	}
	if !r.client.WaitForConnection(30 * time.Second) {
		r.logger.Warn("whatsapp connection not established yet; retrying in background",
			"account_id", r.cfg.AccountID)
	}
	go r.retitleChats()
	return nil
}

// retitleChats refreshes direct chat titles from the contact store after the
// connector starts, so chats imported before a name was known are corrected
// without waiting for new messages.
func (r *Runtime) retitleChats() {
	ctx, cancel := context.WithTimeout(r.eventCtx, titleBackfillTimeout)
	defer cancel()
	updated, err := r.normalizer.retitleDirectChats(ctx)
	if err != nil {
		r.logger.Warn("whatsapp direct chat title backfill failed",
			"account_id", r.cfg.AccountID, "error", err)
		return
	}
	if updated > 0 {
		r.logger.Info("whatsapp direct chat titles refreshed",
			"account_id", r.cfg.AccountID, "chats", updated)
	}
}

// reconcileUnread lowers unread counters left stale while read receipts from
// the account's other devices were not mirrored. Failures are not fatal.
func (r *Runtime) reconcileUnread(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, unreadReconcileTimeout)
	defer cancel()
	changed, err := r.store.ReconcileUnread(ctx)
	if err != nil {
		r.logger.Warn("whatsapp unread reconciliation failed", "account_id", r.cfg.AccountID, "error", err)
		return
	}
	if changed > 0 {
		r.logger.Info("whatsapp unread counters reconciled from replies and read receipts",
			"account_id", r.cfg.AccountID, "chats", changed)
	}
}

// Wait blocks until the process context ends or the runtime requests shutdown.
func (r *Runtime) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-r.exit:
		return err
	}
}

// Close disconnects the client and releases the session database.
func (r *Runtime) Close() error {
	if r.Status() == connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
		r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE, "connector stopped")
	}
	r.eventCancel()
	r.mu.Lock()
	if r.banTimer != nil {
		r.banTimer.Stop()
		r.banTimer = nil
	}
	r.mu.Unlock()
	r.client.RemoveEventHandlers()
	r.client.Disconnect()
	if err := r.container.Close(); err != nil {
		return fmt.Errorf("close whatsapp session store: %w", err)
	}
	return nil
}

// handleEvent dispatches one whatsmeow event. Handlers run on whatsmeow's
// dispatch goroutine, so expensive work is bounded.
func (r *Runtime) handleEvent(raw any) {
	ctx := r.eventCtx
	if ctx.Err() != nil {
		return
	}
	switch evt := raw.(type) {
	case *events.Message:
		r.runNormalizer("message", func() error { return r.normalizer.handleMessage(ctx, evt) })
	case *events.Receipt:
		r.runNormalizer("receipt", func() error { return r.normalizer.handleReceipt(ctx, evt) })
	case *events.GroupInfo:
		r.runNormalizer("group info", func() error { return r.normalizer.handleGroupInfo(ctx, evt) })
	case *events.JoinedGroup:
		r.runNormalizer("joined group", func() error { return r.normalizer.handleJoinedGroup(ctx, &evt.GroupInfo) })
	case *events.MarkChatAsRead:
		r.runNormalizer("mark chat as read", func() error { return r.normalizer.handleMarkChatAsRead(ctx, evt) })
	case *events.Archive:
		r.runNormalizer("archive", func() error { return r.normalizer.handleArchive(ctx, evt) })
	case *events.Mute:
		r.runNormalizer("mute", func() error { return r.normalizer.handleMute(ctx, evt) })
	case *events.Contact:
		r.runNormalizer("contact", func() error {
			return r.normalizer.handleContact(ctx, evt.JID, types.EmptyJID)
		})
	case *events.PushName:
		r.runNormalizer("push name", func() error {
			return r.normalizer.handleContact(ctx, evt.JID, evt.JIDAlt)
		})
	case *events.BusinessName:
		r.runNormalizer("business name", func() error {
			return r.normalizer.handleContact(ctx, evt.JID, types.EmptyJID)
		})
	case *events.AppStateSyncComplete:
		// A full sync mass-inserts contact names without dispatching one
		// Contact event per contact, so refresh titles once it completes.
		if evt.Name == appstate.WAPatchCriticalUnblockLow {
			r.backfill.Do(func() { go r.retitleChats() })
		}
	case *events.HistorySync:
		r.historySeen.Add(1)
		r.historyDone.Store(int64(evt.Data.GetProgress()))
		r.historySem <- struct{}{}
		go func() {
			defer func() { <-r.historySem }()
			r.runNormalizer("history sync", func() error { return r.normalizer.handleHistorySync(ctx, evt.Data) })
		}()
	case *events.Connected:
		r.refreshIdentity()
		r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED, "")
	case *events.Disconnected:
		if r.Status() == connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
			r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE, "disconnected")
		}
	case *events.LoggedOut:
		r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT, "logged out; re-pair required")
		r.logger.Error("whatsapp session logged out; re-pair required",
			"account_id", r.cfg.AccountID)
		r.signalExit(errors.New("whatsapp session logged out; re-pair required"))
	case *events.StreamReplaced:
		r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE, "stream replaced by another client")
		r.logger.Error("whatsapp session replaced by another client",
			"account_id", r.cfg.AccountID)
		r.signalExit(errors.New("whatsapp session replaced by another client"))
	case *events.TemporaryBan:
		r.handleTemporaryBan(evt)
	case *events.PairError:
		r.logger.Error("whatsapp pairing failed", "account_id", r.cfg.AccountID, "error", evt.Error)
	}
}

func (r *Runtime) runNormalizer(action string, fn func() error) {
	if err := fn(); err != nil {
		r.logger.Warn("whatsapp event handling failed", "action", action, "error", err)
	}
}

func (r *Runtime) handleTemporaryBan(evt *events.TemporaryBan) {
	reason := fmt.Sprintf("temporary ban: code %d", evt.Code)
	r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED, reason)
	r.logger.Error("whatsapp account temporarily banned",
		"account_id", r.cfg.AccountID,
		"reason_code", int(evt.Code),
		"expires_in", evt.Expire.String(),
	)
	expire := evt.Expire
	if expire <= 0 || expire > 24*time.Hour {
		r.signalExit(errors.New("whatsapp account temporarily banned"))
		return
	}
	r.mu.Lock()
	if r.banTimer != nil {
		r.banTimer.Stop()
	}
	r.banTimer = time.AfterFunc(expire, func() {
		r.logger.Info("whatsapp temporary ban expired; restarting the connector to reconnect",
			"account_id", r.cfg.AccountID)
		r.transition(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE, "temporary ban expired")
		r.signalExit(errors.New("whatsapp temporary ban expired"))
	})
	r.mu.Unlock()
}

func (r *Runtime) signalExit(err error) {
	r.exitOnce.Do(func() {
		r.exit <- err
	})
}

// transition persists a status change and emits account.status. The status
// callback runs off the whatsmeow dispatch goroutine and without cancellation.
func (r *Runtime) transition(status connectorv1.AccountStatus, reason string) {
	if r.Status() == status {
		return
	}
	r.status.Store(int32(status))
	if err := r.persistStatus(status, reason); err != nil {
		r.logger.Error("persist whatsapp account status", "status", status.String(), "error", err)
	}
}

func (r *Runtime) persistStatus(status connectorv1.AccountStatus, reason string) error {
	ctx, cancel := context.WithTimeout(context.Background(), statusTransitionTimeout)
	defer cancel()
	if err := r.store.SetAccountStatus(ctx, statusName(status), r.DisplayName(), AccountCapabilities()); err != nil {
		return err
	}
	return r.normalizer.appendAccountStatus(ctx, status, reason)
}

func (r *Runtime) refreshIdentity() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil || r.client.Store == nil {
		return
	}
	if r.client.Store.ID != nil {
		r.ownJID = r.client.Store.ID.ToNonAD()
	}
	if name := strings.TrimSpace(r.client.Store.PushName); name != "" {
		r.displayName = name
	} else if r.displayName == "" && !r.ownJID.IsEmpty() {
		r.displayName = r.ownJID.User
	}
}

// Status returns the current account status.
func (r *Runtime) Status() connectorv1.AccountStatus {
	return connectorv1.AccountStatus(r.status.Load())
}

// DisplayName returns the current account display name.
func (r *Runtime) DisplayName() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.displayName
}

// OwnJID returns the linked account JID.
func (r *Runtime) OwnJID() types.JID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ownJID
}

// CanSend reports whether the account can send messages right now.
func (r *Runtime) CanSend() bool {
	if r.Status() != connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
		return false
	}
	return r.client != nil && r.client.IsConnected() && r.client.IsLoggedIn()
}

// IsConnected reports the raw websocket state.
func (r *Runtime) IsConnected() bool { return r.client != nil && r.client.IsConnected() }

// IsLoggedIn reports whether the session is authorized.
func (r *Runtime) IsLoggedIn() bool { return r.client != nil && r.client.IsLoggedIn() }

// SendMessage sends a WhatsApp message.
func (r *Runtime) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	return r.client.SendMessage(ctx, to, message, extra...)
}

// MarkRead sends a read receipt for messages of one sender.
func (r *Runtime) MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID) error {
	return r.client.MarkRead(ctx, ids, timestamp, chat, sender)
}

// GetGroupInfo fetches live group metadata.
func (r *Runtime) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	return r.client.GetGroupInfo(ctx, jid)
}

// ContactInfo returns cached contact data.
func (r *Runtime) ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error) {
	return r.contacts.GetContact(ctx, jid)
}

// downloadableMedia returns the first downloadable attachment in message.
func downloadableMedia(message *waE2E.Message) (whatsmeow.DownloadableMessage, error) {
	if message == nil {
		return nil, whatsmeow.ErrNothingDownloadableFound
	}
	switch {
	case message.ImageMessage != nil:
		return message.ImageMessage, nil
	case message.VideoMessage != nil:
		return message.VideoMessage, nil
	case message.AudioMessage != nil:
		return message.AudioMessage, nil
	case message.DocumentMessage != nil:
		return message.DocumentMessage, nil
	case message.StickerMessage != nil:
		return message.StickerMessage, nil
	default:
		return nil, whatsmeow.ErrNothingDownloadableFound
	}
}

// DownloadAny downloads and decrypts the media of a stored message.
func (r *Runtime) DownloadAny(ctx context.Context, message *waE2E.Message) ([]byte, error) {
	if r.client == nil {
		return nil, errors.New("whatsapp client is not initialized")
	}
	attachment, err := downloadableMedia(message)
	if err != nil {
		return nil, err
	}
	return r.client.Download(ctx, attachment)
}

// Upload encrypts and uploads media to the WhatsApp servers.
func (r *Runtime) Upload(ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	if r.client == nil {
		return whatsmeow.UploadResponse{}, errors.New("whatsapp client is not initialized")
	}
	return r.client.Upload(ctx, data, mediaType)
}

// AllContacts returns the device contact book, canonicalizing LIDs to phone
// JIDs where the LID map is available.
func (r *Runtime) AllContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error) {
	if r.client == nil || r.client.Store == nil || r.client.Store.Contacts == nil {
		return nil, nil
	}
	contacts, err := r.client.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return nil, err
	}
	if r.container != nil && r.container.LIDMap != nil {
		for lid, info := range contacts {
			if !IsLID(lid) {
				continue
			}
			phone, err := r.container.LIDMap.GetPNForLID(ctx, lid)
			if err != nil || phone.IsEmpty() {
				continue
			}
			contacts[phone] = info
			delete(contacts, lid)
		}
	}
	return contacts, nil
}

// Store returns the connector store.
func (r *Runtime) Store() *wastore.Store { return r.store }

// Logger returns the runtime logger.
func (r *Runtime) Logger() *slog.Logger { return r.logger }

// HistoryStats reports how many history syncs were received and the last
// progress value, for the pair command.
func (r *Runtime) HistoryStats() (int64, int32) {
	return r.historySeen.Load(), int32(r.historyDone.Load()) //nolint:gosec // bounded progress
}

// openContainer opens the whatsmeow session database in the configured schema.
func openContainer(ctx context.Context, cfg Config, logger *slog.Logger) (*sqlstore.Container, error) {
	if err := wastore.EnsureSchema(ctx, cfg.StoreURL, cfg.StoreSchema); err != nil {
		return nil, err
	}
	db, err := sql.Open("pgx", cfg.StoreURL)
	if err != nil {
		return nil, fmt.Errorf("open whatsapp session database: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(time.Hour)
	container := sqlstore.NewWithDB(db, "pgx", newWhatsAppLogger(logger))
	if err := container.Upgrade(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("upgrade whatsapp session schema: %w", err)
	}
	return container, nil
}

// AccountCapabilities returns the capabilities advertised for a WhatsApp
// account. Media, reactions sending, edit and delete are not implemented yet.
func AccountCapabilities() map[string]any {
	return map[string]any{
		"history_fetch":  true,
		"edit":           false,
		"delete_for_all": false,
		"reactions":      false,
		"read_receipts":  true,
		"typing":         false,
		"max_upload_mb":  100,
		"formatting":     []string{"markdown", "whatsapp"},
	}
}

// Capabilities returns the connector capabilities.
func Capabilities() *connectorv1.Capabilities {
	return &connectorv1.Capabilities{
		HistoryFetch: true,
		ReadReceipts: true,
		MaxUploadMb:  100,
		Formatting: []connectorv1.Formatting{
			connectorv1.Formatting_FORMATTING_MARKDOWN,
			connectorv1.Formatting_FORMATTING_WHATSAPP,
		},
	}
}

func statusName(status connectorv1.AccountStatus) string {
	switch status {
	case connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED:
		return "connected"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_PAIRING:
		return "pairing"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT:
		return "logged_out"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED:
		return "banned"
	default:
		return "offline"
	}
}
