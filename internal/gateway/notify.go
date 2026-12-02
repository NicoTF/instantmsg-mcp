package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	notifyQueueSize   = 64
	notifySendTimeout = 5 * time.Second
	accountsResource  = "messaging://accounts"
)

// Notifier wakes wait_for_events callers and pushes resources/updated
// notifications to subscriptions/listen sessions. Notifications are process
// local: only the replica that consumed an event can notify its own sessions.
type Notifier struct {
	logger *slog.Logger

	mu      sync.Mutex
	changed chan struct{}

	queue  chan string
	quit   chan struct{}
	once   sync.Once
	server atomic.Pointer[mcp.Server]
}

// NewNotifier builds a notifier. Call setServer once the MCP server exists.
func NewNotifier(logger *slog.Logger) *Notifier {
	if logger == nil {
		logger = slog.Default()
	}
	n := &Notifier{
		logger:  logger,
		changed: make(chan struct{}),
		queue:   make(chan string, notifyQueueSize),
		quit:    make(chan struct{}),
	}
	go n.run()
	return n
}

// setServer attaches the MCP server that receives resources/updated
// notifications.
func (n *Notifier) setServer(server *mcp.Server) {
	if n == nil {
		return
	}
	n.server.Store(server)
}

// NotifyEvent wakes event waiters and maps the event to resource URIs.
func (n *Notifier) NotifyEvent(_ string, eventType, chatID string) {
	if n == nil {
		return
	}
	n.wake()
	if chatID == "" {
		if eventType == "account.status" {
			n.enqueue(accountsResource)
		}
		return
	}
	chatURI := ChatResourceURI(chatID)
	switch eventType {
	case "message.new", "message.edited", "message.deleted":
		n.enqueue(MessagesResourceURI(chatID))
		n.enqueue(chatURI)
	case "chat.updated":
		n.enqueue(chatURI)
	case "account.status":
		n.enqueue(accountsResource)
	}
}

// Wait blocks until the next event is notified, the timeout elapses or ctx is
// canceled. It reports whether a notification arrived.
func (n *Notifier) Wait(ctx context.Context, timeout time.Duration) bool {
	if n == nil {
		if timeout > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(timeout):
			}
		}
		return false
	}
	n.mu.Lock()
	changed := n.changed
	n.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-changed:
		return true
	case <-timer.C:
		return false
	}
}

// Close stops the notification worker.
func (n *Notifier) Close() {
	if n == nil {
		return
	}
	n.once.Do(func() { close(n.quit) })
}

func (n *Notifier) wake() {
	n.mu.Lock()
	close(n.changed)
	n.changed = make(chan struct{})
	n.mu.Unlock()
}

func (n *Notifier) enqueue(uri string) {
	if uri == "" {
		return
	}
	select {
	case n.queue <- uri:
	default:
		n.logger.Debug("resource notification queue full; dropping", "uri", uri)
	}
}

func (n *Notifier) run() {
	for {
		select {
		case <-n.quit:
			return
		case uri := <-n.queue:
			server := n.server.Load()
			if server == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), notifySendTimeout)
			if err := server.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri}); err != nil {
				n.logger.Debug("resource update notification failed", "uri", uri, "error", err)
			}
			cancel()
		}
	}
}

// ChatResourceURI returns the canonical resource URI of one chat.
func ChatResourceURI(chatID string) string {
	return "messaging://chats/" + escapeResourceSegment(chatID)
}

// MessagesResourceURI returns the canonical messages resource URI of one chat.
func MessagesResourceURI(chatID string) string {
	return ChatResourceURI(chatID) + "/messages"
}

// escapeResourceSegment percent-encodes every character that RFC 6570 does
// not allow in a simple {var} expansion. Go's url.PathEscape leaves ':' and
// '@' alone, but the SDK's URI template matcher requires them encoded.
func escapeResourceSegment(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		switch {
		case char >= 'a' && char <= 'z',
			char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9',
			char == '-', char == '.', char == '_', char == '~':
			builder.WriteByte(char)
		default:
			_, _ = fmt.Fprintf(&builder, "%%%02X", char)
		}
	}
	return builder.String()
}

// MediaResourceURI returns the canonical resource URI of one media object.
func MediaResourceURI(mediaID string) string {
	return "messaging://media/" + escapeResourceSegment(mediaID)
}
