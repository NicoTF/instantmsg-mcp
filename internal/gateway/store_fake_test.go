package gateway

import (
	"context"
	"sync"

	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

type fakeMessageStore struct {
	mu       sync.Mutex
	messages []store.MessageHit
	contacts []store.ContactHit
	events   []store.EventRecord
	latest   uint64
}

func (f *fakeMessageStore) SearchMessages(_ context.Context, query store.MessageQuery) ([]store.MessageHit, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := query.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	hits := append([]store.MessageHit(nil), f.messages...)
	if query.Cursor != nil {
		for index, hit := range hits {
			if hit.Message.GetId() == query.Cursor.ID {
				hits = hits[index+1:]
				break
			}
		}
	}
	if len(hits) > limit {
		return hits[:limit], true, nil
	}
	return hits, false, nil
}

func (f *fakeMessageStore) SearchContacts(_ context.Context, query store.ContactQuery) ([]store.ContactHit, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := query.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	hits := append([]store.ContactHit(nil), f.contacts...)
	if len(hits) > limit {
		return hits[:limit], true, nil
	}
	return hits, false, nil
}

func (f *fakeMessageStore) ListEvents(_ context.Context, query store.EventQuery) ([]store.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := query.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	events := make([]store.EventRecord, 0, limit+1)
	for _, event := range f.events {
		if event.Seq <= query.AfterSeq {
			continue
		}
		if query.AccountID != "" && event.AccountID != query.AccountID {
			continue
		}
		if len(query.Types) > 0 && !containsString(query.Types, event.Type) {
			continue
		}
		events = append(events, event)
		if len(events) > limit {
			break
		}
	}
	return events, nil
}

func (f *fakeMessageStore) LatestEventSeq(_ context.Context, accountID string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
