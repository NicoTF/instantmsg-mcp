package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/log/logslog"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/bot"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"golang.org/x/time/rate"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram/store"
	"github.com/NicoTF/instantmsg-mcp/internal/version"
)

// StatusFunc is called when the connector account status changes.
type StatusFunc func(ctx context.Context, status connectorv1.AccountStatus, reason string) error

// Config is the runtime configuration of one Telegram account.
type Config struct {
	AccountID string
	Mode      string
	APIID     int
	APIHash   string
	BotToken  string
	Phone     string
	// SessionKey decrypts the persisted session. It must be 32 bytes.
	SessionKey []byte
	// MaxFloodWait is the longest FLOOD_WAIT the client waits through.
	MaxFloodWait time.Duration
	// RateLimitPerSecond and RateLimitBurst throttle outgoing MTProto calls.
	RateLimitPerSecond int
	RateLimitBurst     int
	// ClientOptions carries advanced transport options. It is mainly useful
	// for tests that point the client at a local tgtest cluster.
	ClientOptions gotd.Options
}

// Runtime owns the gotd client, update handlers and connector persistence.
type Runtime struct {
	cfg        Config
	store      *store.Store
	session    *store.SessionStorage
	state      *store.StateStorage
	peers      *store.PeerStorage
	outbox     *persistence.Outbox
	idem       *persistence.Idempotency
	normalizer *normalizer
	logger     *slog.Logger
	onStatus   StatusFunc

	client telegramClient
	status atomic.Int32

	mu          sync.Mutex
	displayName string
	selfID      int64
}

// telegramClient is the subset shared by user.User and bot.Bot.
type telegramClient interface {
	API() *tg.Client
	Peers() *peers.Manager
	Sender() *message.Sender
	Self() *tg.User
	ID() int64
	Start(ctx context.Context, options ...gotd.StartOption) error
	Close() error
	Wait(ctx context.Context) error
	Done() <-chan struct{}
}

// NewRuntime builds the persistence and update handling for an account. Call
// Start to connect.
func NewRuntime(cfg Config, st *store.Store, logger *slog.Logger, onStatus StatusFunc) (*Runtime, error) {
	if logger == nil {
		logger = slog.Default()
	}
	session, err := st.Session(cfg.SessionKey)
	if err != nil {
		return nil, err
	}
	outbox := st.Outbox()
	runtime := &Runtime{
		cfg:        cfg,
		store:      st,
		session:    session,
		state:      st.State(),
		peers:      st.Peers(),
		outbox:     outbox,
		idem:       st.Idempotency(),
		logger:     logger,
		onStatus:   onStatus,
		normalizer: newNormalizer(cfg.AccountID, outbox, logger),
	}
	runtime.status.Store(int32(connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE))
	return runtime, nil
}

// Start connects and signs in (if an authenticator is provided). For the
// connector serve command auth is nil: an existing session is required.
func (r *Runtime) Start(ctx context.Context, authenticator user.Authenticator) error {
	dispatcher := tg.NewUpdateDispatcher()
	dispatcher.OnAnyNewMessage(func(ctx context.Context, _ tg.Entities, msg tg.MessageClass) error {
		return r.normalizer.newMessage(ctx, msg)
	})
	dispatcher.OnAnyEditMessage(func(ctx context.Context, _ tg.Entities, msg tg.MessageClass) error {
		return r.normalizer.editMessage(ctx, msg)
	})
	dispatcher.OnAnyDeleteMessages(func(ctx context.Context, _ tg.Entities, channelID int64, ids []int) error {
		return r.normalizer.deleteMessages(ctx, channelID, ids)
	})
	dispatcher.OnAnyReadOutbox(func(ctx context.Context, _ tg.Entities, read tg.AnyRead) error {
		return r.normalizer.readOutbox(ctx, read.Peer, read.MaxID)
	})

	clientOptions := r.cfg.ClientOptions
	clientOptions.SessionStorage = r.session
	clientOptions.Logger = logslog.New(r.logger)
	if clientOptions.Device.DeviceModel == "" {
		clientOptions.Device = gotd.DeviceConfig{
			DeviceModel:    "msgmcp",
			SystemVersion:  "1.0",
			AppVersion:     version.Version,
			SystemLangCode: "en",
			LangCode:       "en",
		}
	}
	clientOptions.Middlewares = append(clientOptions.Middlewares,
		ratelimit.New(rate.Limit(r.cfg.RateLimitPerSecond), r.cfg.RateLimitBurst),
		floodwait.NewSimpleWaiter().WithMaxWait(r.cfg.MaxFloodWait),
	)
	clientOptions.OnConnectionState = func(state gotd.ConnectionState) {
		r.logger.Debug("telegram connection state", "state", state.String())
	}
	clientOptions.OnAuthLost = func(ctx context.Context, err error) error {
		r.logger.Warn("telegram authorization lost")
		r.transition(ctx, connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT, "authorization lost")
		return err
	}
	clientOptions.OnSelfSuccess = func(self *tg.User) {
		r.setSelf(self)
	}

	updateOptions := updates.Config{
		Storage:          r.state,
		AccessHasher:     r.state,
		UserAccessHasher: r.state,
		StopOnApplyError: true,
	}
	peerOptions := peers.Options{Storage: r.peers}

	var client telegramClient
	var err error
	switch r.cfg.Mode {
	case "bot":
		client, err = bot.New(r.cfg.APIID, r.cfg.APIHash, r.cfg.BotToken, bot.Options{
			Client:  clientOptions,
			Handler: dispatcher,
			Updates: updateOptions,
			Peers:   peerOptions,
		})
	case "user":
		client, err = user.New(r.cfg.APIID, r.cfg.APIHash, user.Options{
			Client:  clientOptions,
			Handler: dispatcher,
			Updates: updateOptions,
			Peers:   peerOptions,
			Auth:    authenticator,
		})
	default:
		return fmt.Errorf("telegram: unsupported mode %q", r.cfg.Mode)
	}
	if err != nil {
		return fmt.Errorf("create telegram client: %w", err)
	}

	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("start telegram client: %w", err)
	}
	r.client = client
	if self := client.Self(); self != nil {
		r.setSelf(self)
	}
	r.transition(ctx, connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED, "")
	return nil
}

// Wait blocks until the Telegram client stops.
func (r *Runtime) Wait(ctx context.Context) error {
	if r.client == nil {
		return nil
	}
	return r.client.Wait(ctx)
}

// Done returns a channel closed when the Telegram client stops.
func (r *Runtime) Done() <-chan struct{} {
	if r.client == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return r.client.Done()
}

// Close stops the client and marks the account offline.
func (r *Runtime) Close() error {
	if r.client == nil {
		return nil
	}
	err := r.client.Close()
	if connectorv1.AccountStatus(r.status.Load()) != connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT {
		r.transition(context.Background(), connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE, "connector stopped")
	}
	return err
}

// API returns the raw Telegram API client.
func (r *Runtime) API() *tg.Client { return r.client.API() }

// Peers returns the peer manager.
func (r *Runtime) Peers() *peers.Manager { return r.client.Peers() }

// Sender returns the message sender.
func (r *Runtime) Sender() *message.Sender { return r.client.Sender() }

// Self returns the authorized account.
func (r *Runtime) Self() *tg.User { return r.client.Self() }

// SelfID returns the authorized user ID.
func (r *Runtime) SelfID() int64 { return r.client.ID() }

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

// Logger returns the runtime logger.
func (r *Runtime) Logger() *slog.Logger { return r.logger }

// Outbox returns the connector outbox.
func (r *Runtime) Outbox() *persistence.Outbox { return r.outbox }

// Idempotency returns the send idempotency store.
func (r *Runtime) Idempotency() *persistence.Idempotency { return r.idem }

// Store returns the connector store.
func (r *Runtime) Store() *store.Store { return r.store }

func (r *Runtime) setSelf(self *tg.User) {
	if self == nil {
		return
	}
	name := strings.TrimSpace(strings.Join([]string{self.FirstName, self.LastName}, " "))
	if name == "" {
		name = self.Username
	}
	r.mu.Lock()
	r.displayName = name
	r.selfID = self.ID
	r.mu.Unlock()
	r.normalizer.setSelfID(self.ID)
}

func (r *Runtime) transition(ctx context.Context, status connectorv1.AccountStatus, reason string) {
	if connectorv1.AccountStatus(r.status.Load()) == status {
		return
	}
	r.status.Store(int32(status))
	if r.onStatus == nil {
		return
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.onStatus(callCtx, status, reason); err != nil {
		r.logger.Error("persist telegram account status", "status", status.String(), "error", err)
	}
}

// PersistStatus writes the account status and capabilities to Postgres and
// appends an account.status event to the outbox.
func (r *Runtime) PersistStatus(ctx context.Context, status connectorv1.AccountStatus, reason string) error {
	if err := r.store.SetAccountStatus(ctx, statusName(status), r.DisplayName(), r.capabilities()); err != nil {
		return err
	}
	return r.normalizer.accountStatus(ctx, status, reason)
}

func (r *Runtime) capabilities() map[string]any {
	return AccountCapabilities(r.cfg.Mode)
}

// AccountCapabilities returns the capabilities persisted for an account mode.
func AccountCapabilities(mode string) map[string]any {
	maxUpload := 2000
	if mode == "bot" {
		maxUpload = 50
	}
	return map[string]any{
		"history_fetch":  mode == "user",
		"edit":           false,
		"delete_for_all": false,
		"reactions":      false,
		"read_receipts":  true,
		"typing":         false,
		"max_upload_mb":  maxUpload,
		"formatting":     []string{"markdown"},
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
