package gateway

import (
	"context"

	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

// MessageStore is the gateway read model used by search and event tools.
// *store.Store implements it; tests may provide a fake.
type MessageStore interface {
	SearchMessages(ctx context.Context, query store.MessageQuery) ([]store.MessageHit, bool, error)
	SearchContacts(ctx context.Context, query store.ContactQuery) ([]store.ContactHit, bool, error)
	ListEvents(ctx context.Context, query store.EventQuery) ([]store.EventRecord, error)
	LatestEventSeq(ctx context.Context, accountID string) (uint64, error)
}

// MediaConfig carries the media limits used by the MCP tools.
type MediaConfig struct {
	InlineMaxBytes   int64
	UploadMaxBytes   int64
	DownloadMaxBytes int64
	ResourceMaxBytes int64
}
