// Package ingest consumes the connector outbox into the gateway read model.
// One ingester is active per deployment, elected through a Postgres advisory
// lock; all gateway replicas can still read the resulting events.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/observability"
	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

const (
	// advisoryLockID is distinct from the integration-test lock and from the
	// policy limiter lock.
	advisoryLockID int64 = 0x6d73676d637033 // "msgmcp3"

	lockRetryInterval  = 10 * time.Second
	heartbeatInterval  = 15 * time.Second
	maxEventBatch      = 50
	batchFlushInterval = 500 * time.Millisecond
	maxAccountBackoff  = 30 * time.Second
	rpcTimeout         = 15 * time.Second
	contactSyncTimeout = 60 * time.Second
	maxContactsPerSync = 10000
	contactPageSize    = 500
	maxChatMetaEntries = 4096
)

// Notifier receives events that were durably appended to the gateway event
// table. Implementations must be non-blocking.
type Notifier interface {
	NotifyEvent(accountID, eventType, chatID string)
}

// Options configures the ingester.
type Options struct {
	Logger              *slog.Logger
	Notifier            Notifier
	ContactSyncInterval time.Duration
	Metrics             *observability.Metrics
}

// Ingester consumes connector events into the gateway store.
type Ingester struct {
	pool     *pgxpool.Pool
	registry *connector.Registry
	store    *store.Store
	logger   *slog.Logger
	notifier Notifier
	contacts time.Duration
	metrics  *observability.Metrics
}

// New builds an ingester. The caller owns the pool and registry.
func New(pool *pgxpool.Pool, registry *connector.Registry, opts Options) *Ingester {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Ingester{
		pool:     pool,
		registry: registry,
		store:    store.New(pool),
		logger:   logger,
		notifier: opts.Notifier,
		contacts: opts.ContactSyncInterval,
		metrics:  opts.Metrics,
	}
}

// Run acquires the ingester advisory lock and processes every configured
// account until ctx is canceled. A replica that cannot get the lock stays in
// standby and retries until it can take over.
func (i *Ingester) Run(ctx context.Context) error {
	if i == nil || i.pool == nil || i.registry == nil {
		return errors.New("ingest: not configured")
	}
	for ctx.Err() == nil {
		conn, err := i.pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			i.logger.Warn("ingester could not acquire database connection", "error", err)
			if !sleep(ctx, lockRetryInterval) {
				return nil
			}
			continue
		}

		var acquired bool
		lockCtx, cancelLock := context.WithTimeout(ctx, rpcTimeout)
		err = conn.QueryRow(lockCtx, `SELECT pg_try_advisory_lock($1)`, advisoryLockID).Scan(&acquired)
		cancelLock()
		if err != nil || !acquired {
			conn.Release()
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				i.logger.Warn("ingester lock check failed", "error", err)
			} else {
				i.logger.Info("ingester standby: another replica holds the lock")
			}
			if !sleep(ctx, lockRetryInterval) {
				return nil
			}
			continue
		}

		i.logger.Info("ingester acquired advisory lock", "accounts", len(i.registry.Entries()))
		runCtx, cancelRun := context.WithCancel(ctx)
		heartbeatDone := make(chan struct{})
		go i.heartbeat(runCtx, conn, cancelRun, heartbeatDone)
		i.runAccounts(runCtx)
		cancelRun()
		<-heartbeatDone

		unlockCtx, cancelUnlock := context.WithTimeout(context.WithoutCancel(ctx), rpcTimeout)
		_, unlockErr := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, advisoryLockID)
		cancelUnlock()
		conn.Release()
		if unlockErr != nil {
			i.logger.Warn("ingester unlock failed", "error", unlockErr)
		}
		if ctx.Err() != nil {
			return nil
		}
		if !sleep(ctx, time.Second) {
			return nil
		}
	}
	return nil
}

// heartbeat cancels the run if the dedicated lock connection stops responding;
// losing the connection releases the advisory lock server-side.
func (i *Ingester) heartbeat(ctx context.Context, conn *pgxpool.Conn, cancel context.CancelFunc, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(pingCtx)
			pingCancel()
			if err != nil && ctx.Err() == nil {
				i.logger.Warn("ingester lock connection lost; releasing lock", "error", err)
				cancel()
				return
			}
		}
	}
}

func (i *Ingester) runAccounts(ctx context.Context) {
	entries := i.registry.Entries()
	var wg sync.WaitGroup
	for _, entry := range entries {
		wg.Add(1)
		go func(entry connector.Entry) {
			defer wg.Done()
			i.runAccount(ctx, entry)
		}(entry)
	}
	if i.contacts > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i.contactSyncLoop(ctx)
		}()
	}
	if len(entries) == 0 && i.contacts <= 0 {
		<-ctx.Done()
		return
	}
	wg.Wait()
}

func (i *Ingester) runAccount(ctx context.Context, entry connector.Entry) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := i.accountSession(ctx, entry)
		if ctx.Err() != nil {
			return
		}
		i.metrics.SetConnectorConnected(entry.AccountID, connectorName(entry.AccountID), false)
		i.logger.Warn("ingester account stream stopped; retrying",
			"account_id", entry.AccountID, "error", err, "retry_in", backoff)
		if !sleep(ctx, jitter(backoff)) {
			return
		}
		backoff *= 2
		if backoff > maxAccountBackoff {
			backoff = maxAccountBackoff
		}
	}
}

// accountSession describes the account, then consumes its outbox until an
// error or context cancellation.
func (i *Ingester) accountSession(ctx context.Context, entry connector.Entry) error {
	ctx, span := observability.Tracer("msgmcp/ingest").Start(ctx, "ingest.account",
		trace.WithAttributes(attribute.String("account.id", entry.AccountID)),
	)
	defer span.End()

	info, err := i.describe(ctx, entry)
	if err != nil {
		i.metrics.SetConnectorConnected(entry.AccountID, connectorName(entry.AccountID), false)
		return err
	}
	if info != nil {
		i.metrics.SetConnectorConnected(entry.AccountID, connectorName(entry.AccountID),
			info.GetStatus() == connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED)
		if _, err := i.store.SetAccount(ctx, entry.AccountID, connectorName(entry.AccountID),
			info.GetDisplayName(), accountStatusName(info.GetStatus()), capabilitiesMap(info.GetCapabilities()),
		); err != nil {
			return err
		}
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := entry.Client.StreamEvents(sessionCtx, &connectorv1.StreamEventsRequest{
		FromSeq:  0,
		MaxBatch: 100,
	})
	if err != nil {
		return err
	}

	events := make(chan *connectorv1.Event, maxEventBatch*2)
	streamErr := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			response, err := stream.Recv()
			if err != nil {
				select {
				case streamErr <- err:
				default:
				}
				return
			}
			if response.GetEvent() == nil {
				continue
			}
			select {
			case events <- response.GetEvent():
			case <-sessionCtx.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		select {
		case <-readerDone:
		case <-time.After(5 * time.Second):
		}
	}()

	resolver := newChatMetaResolver(entry.Client)
	ticker := time.NewTicker(batchFlushInterval)
	defer ticker.Stop()
	batch := make([]*connectorv1.Event, 0, maxEventBatch)

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		lastSeq := batch[len(batch)-1].GetSeq()
		newest := newestEventTime(batch)
		results, err := i.applyBatch(ctx, entry.AccountID, batch, resolver)
		if err != nil {
			return err
		}
		ackCtx, cancelAck := context.WithTimeout(context.WithoutCancel(ctx), rpcTimeout)
		_, ackErr := entry.Client.AckEvents(ackCtx, &connectorv1.AckEventsRequest{UpToSeq: lastSeq})
		cancelAck()
		if ackErr != nil {
			return fmt.Errorf("ack connector events: %w", ackErr)
		}
		connectorType := connectorName(entry.AccountID)
		for _, result := range results {
			if !result.Appended {
				continue
			}
			if result.EventType == "message.new" {
				i.metrics.IncMessagesIngested(entry.AccountID, connectorType)
			}
			if i.notifier != nil {
				i.notifier.NotifyEvent(entry.AccountID, result.EventType, result.ChatID)
			}
		}
		if !newest.IsZero() {
			i.metrics.SetEventLag(entry.AccountID, time.Since(newest).Seconds())
		}
		batch = batch[:0]
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			_ = flush()
			return ctx.Err()
		case err := <-streamErr:
			if flushErr := flush(); flushErr != nil {
				return flushErr
			}
			return err
		case event := <-events:
			batch = append(batch, event)
			if len(batch) >= maxEventBatch {
				if err := flush(); err != nil {
					return err
				}
				resolver.prune()
			}
		case <-ticker.C:
			if err := flush(); err != nil {
				return err
			}
			resolver.prune()
		}
	}
}

func (i *Ingester) applyBatch(ctx context.Context, accountID string, batch []*connectorv1.Event, resolver *chatMetaResolver) ([]store.ApplyResult, error) {
	ctx, span := observability.Tracer("msgmcp/ingest").Start(ctx, "ingest.batch",
		trace.WithAttributes(
			attribute.String("account.id", accountID),
			attribute.Int("event.count", len(batch)),
		),
	)
	defer span.End()

	// Status changes and chat metadata are resolved before the batch
	// transaction so they do not need a second pool connection while the
	// transaction holds one.
	for _, event := range batch {
		if statusUpdate := event.GetAccountStatus(); statusUpdate != nil {
			if err := i.store.SetAccountStatus(ctx, accountID, accountStatusName(statusUpdate.GetStatus())); err != nil {
				return nil, err
			}
			i.metrics.SetConnectorConnected(accountID, connectorName(accountID),
				statusUpdate.GetStatus() == connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED)
		}
		if meta, ok := resolver.resolve(ctx, event); ok {
			if err := i.store.EnsureChat(ctx, store.ChatSeed{
				ID:            meta.chatID,
				AccountID:     accountID,
				Kind:          meta.kind,
				Title:         meta.title,
				LastMessageAt: meta.lastMessageAt,
			}); err != nil {
				return nil, err
			}
		}
	}
	tx, err := i.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin ingest batch: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	results := make([]store.ApplyResult, 0, len(batch))
	for _, event := range batch {
		result, err := i.store.ApplyEvent(ctx, tx, accountID, event)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit ingest batch: %w", err)
	}
	return results, nil
}

func (i *Ingester) describe(ctx context.Context, entry connector.Entry) (*connectorv1.AccountInfo, error) {
	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	response, err := entry.Client.Describe(callCtx, &connectorv1.DescribeRequest{})
	if err != nil {
		return nil, fmt.Errorf("describe connector: %w", err)
	}
	return response.GetAccount(), nil
}

func (i *Ingester) contactSyncLoop(ctx context.Context) {
	for {
		i.syncAllContacts(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(i.contacts):
		}
	}
}

func (i *Ingester) syncAllContacts(ctx context.Context) {
	for _, entry := range i.registry.Entries() {
		syncCtx, cancel := context.WithTimeout(ctx, contactSyncTimeout)
		err := i.syncContacts(syncCtx, entry)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, errContactsUnsupported):
			i.logger.Debug("connector does not expose contacts", "account_id", entry.AccountID)
		case ctx.Err() != nil:
			return
		default:
			i.logger.Warn("contact sync failed", "account_id", entry.AccountID, "error", err)
		}
	}
}

var errContactsUnsupported = errors.New("connector does not support contacts")

func (i *Ingester) syncContacts(ctx context.Context, entry connector.Entry) error {
	contacts := make([]*connectorv1.Contact, 0, contactPageSize)
	token := ""
	complete := false
	for page := 0; page < 100; page++ {
		response, err := entry.Client.ListContacts(ctx, &connectorv1.ListContactsRequest{
			AccountId: entry.AccountID,
			PageSize:  contactPageSize,
			PageToken: token,
		})
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				return errContactsUnsupported
			}
			return err
		}
		contacts = append(contacts, response.GetContacts()...)
		token = response.GetNextPageToken()
		if token == "" {
			complete = true
			break
		}
		if len(contacts) >= maxContactsPerSync {
			break
		}
	}
	return i.store.SyncContacts(ctx, entry.AccountID, connectorName(entry.AccountID), contacts, complete)
}

// chatMeta is the resolved metadata of one chat.
type chatMeta struct {
	chatID        string
	kind          string
	title         string
	lastMessageAt *time.Time
}

// chatMetaResolver derives chat kind and title for message events. WhatsApp
// ids encode the kind; Telegram channels need one GetChat call, cached per
// chat.
type chatMetaResolver struct {
	client connectorv1.ConnectorServiceClient
	mu     sync.Mutex
	cache  map[string]chatMeta
}

func newChatMetaResolver(client connectorv1.ConnectorServiceClient) *chatMetaResolver {
	return &chatMetaResolver{client: client, cache: make(map[string]chatMeta)}
}

// resolve returns the metadata for a message event, or false for events that
// do not carry a message.
func (r *chatMetaResolver) resolve(ctx context.Context, event *connectorv1.Event) (chatMeta, bool) {
	var message *connectorv1.Message
	switch payload := event.GetPayload().(type) {
	case *connectorv1.Event_MessageNew:
		message = payload.MessageNew
	case *connectorv1.Event_MessageEdited:
		message = payload.MessageEdited
	default:
		return chatMeta{}, false
	}
	if message == nil || message.GetChatId() == "" {
		return chatMeta{}, false
	}
	chatID := message.GetChatId()
	kind, known := connector.ChatKindFromChatID(chatID)
	r.mu.Lock()
	meta, cached := r.cache[chatID]
	r.mu.Unlock()
	if cached {
		meta.lastMessageAt = timePtr(message.GetTimestamp())
		return meta, true
	}
	meta = chatMeta{chatID: chatID, kind: normalizeKind(kind), lastMessageAt: timePtr(message.GetTimestamp())}
	// Resolve the kind for ambiguous ids (Telegram channels) and fetch the
	// title for every new chat. WhatsApp will send chat.updated too, but the
	// extra call keeps the read model useful for connectors that do not.
	if details, err := r.fetchDetails(ctx, chatID); err == nil {
		meta.kind = normalizeKind(chatKindName(details.GetChat().GetKind()))
		meta.title = details.GetChat().GetTitle()
	} else if !known {
		meta.kind = "direct"
	}
	r.mu.Lock()
	if len(r.cache) >= maxChatMetaEntries {
		r.cache = make(map[string]chatMeta)
	}
	r.cache[chatID] = meta
	r.mu.Unlock()
	return meta, true
}

func (r *chatMetaResolver) fetchDetails(ctx context.Context, chatID string) (*connectorv1.ChatDetails, error) {
	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	response, err := r.client.GetChat(callCtx, &connectorv1.GetChatRequest{ChatId: chatID})
	if err != nil {
		return nil, err
	}
	return response.GetDetails(), nil
}

func (r *chatMetaResolver) prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) > maxChatMetaEntries {
		r.cache = make(map[string]chatMeta)
	}
}

func connectorName(accountID string) string {
	name, err := connector.NameFromAccountID(accountID)
	if err != nil {
		return "unknown"
	}
	return name
}

func accountStatusName(value connectorv1.AccountStatus) string {
	switch value {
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

func capabilitiesMap(capabilities *connectorv1.Capabilities) map[string]any {
	if capabilities == nil {
		return map[string]any{}
	}
	formatting := make([]string, 0, len(capabilities.GetFormatting()))
	for _, value := range capabilities.GetFormatting() {
		switch value {
		case connectorv1.Formatting_FORMATTING_MARKDOWN:
			formatting = append(formatting, "markdown")
		case connectorv1.Formatting_FORMATTING_WHATSAPP:
			formatting = append(formatting, "whatsapp")
		case connectorv1.Formatting_FORMATTING_HTML:
			formatting = append(formatting, "html")
		}
	}
	return map[string]any{
		"history_fetch":  capabilities.GetHistoryFetch(),
		"edit":           capabilities.GetEdit(),
		"delete_for_all": capabilities.GetDeleteForAll(),
		"reactions":      capabilities.GetReactions(),
		"read_receipts":  capabilities.GetReadReceipts(),
		"typing":         capabilities.GetTyping(),
		"max_upload_mb":  capabilities.GetMaxUploadMb(),
		"formatting":     formatting,
	}
}

func chatKindName(value connectorv1.ChatKind) string {
	switch value {
	case connectorv1.ChatKind_CHAT_KIND_GROUP:
		return "group"
	case connectorv1.ChatKind_CHAT_KIND_CHANNEL:
		return "channel"
	default:
		return "direct"
	}
}

func normalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "group":
		return "group"
	case "channel":
		return "channel"
	default:
		return "direct"
	}
}

func timePtr(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil || !ts.IsValid() {
		return nil
	}
	value := ts.AsTime().UTC()
	return &value
}

func jitter(value time.Duration) time.Duration {
	if value <= 0 {
		return time.Second
	}
	// #nosec G404 -- jitter does not need a cryptographic source.
	return value/2 + time.Duration(rand.Int63n(int64(value/2)+1))
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// newestEventTime returns the most recent connector event timestamp in a
// batch, or the zero time when the connector did not provide one.
func newestEventTime(batch []*connectorv1.Event) time.Time {
	var newest time.Time
	for _, event := range batch {
		created := event.GetCreatedAt()
		if created == nil {
			continue
		}
		value := created.AsTime()
		if value.After(newest) {
			newest = value
		}
	}
	return newest
}
