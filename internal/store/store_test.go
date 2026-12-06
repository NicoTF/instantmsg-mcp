package store_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

const testAccount = "wa:test"

var testBaseTime = time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)

func setup(t *testing.T) (*pgxpool.Pool, *store.Store) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run store integration tests")
	}
	dbtest.Lock(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE contacts, events, messages, chats, accounts CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	st := store.New(pool)
	if err := st.EnsureAccount(ctx, testAccount, "whatsapp"); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	return pool, st
}

func chatID() string { return testAccount + ":alice@s.whatsapp.net" }

func messageEvent(nativeID, text string, at time.Time) *connectorv1.Event {
	chat := chatID()
	messageID := chat + "#" + nativeID
	return &connectorv1.Event{
		Seq:       uint64(at.Unix()), //nolint:gosec // test fixtures use post-1970 timestamps
		Type:      connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		CreatedAt: timestamppb.New(at),
		Payload: &connectorv1.Event_MessageNew{MessageNew: &connectorv1.Message{
			Id:        messageID,
			ChatId:    chat,
			SenderId:  testAccount + ":bob@s.whatsapp.net",
			Timestamp: timestamppb.New(at),
			Direction: connectorv1.Direction_DIRECTION_INCOMING,
			Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
			Text:      text,
		}},
	}
}

func apply(t *testing.T, st *store.Store, pool *pgxpool.Pool, chat string, event *connectorv1.Event) store.ApplyResult {
	t.Helper()
	ctx := context.Background()
	if err := st.EnsureChat(ctx, store.ChatSeed{
		ID:            chat,
		AccountID:     testAccount,
		Kind:          "direct",
		Title:         "Alice",
		LastMessageAt: timestampPtr(event.GetCreatedAt()),
	}); err != nil {
		t.Fatalf("EnsureChat: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := st.ApplyEvent(ctx, tx, testAccount, event)
	if err != nil {
		t.Fatalf("ApplyEvent: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return result
}

func timestampPtr(ts *timestamppb.Timestamp) *time.Time {
	value := ts.AsTime().UTC()
	return &value
}

func TestSearchMessages(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	events := []*connectorv1.Event{
		messageEvent("m1", "Ciao, ci vediamo domani per il progetto", testBaseTime),
		messageEvent("m2", "The quick brown fox jumps over the lazy dog", testBaseTime.Add(time.Minute)),
		messageEvent("m3", "Il progetto di messaggistica è pronto", testBaseTime.Add(2*time.Minute)),
	}
	for _, event := range events {
		if result := apply(t, st, pool, chatID(), event); !result.Appended {
			t.Fatalf("event was not appended: %+v", result)
		}
	}

	tests := []struct {
		name    string
		query   store.MessageQuery
		wantIDs []string
	}{
		{name: "simple english", query: store.MessageQuery{Query: "quick fox", Language: "simple"}, wantIDs: []string{chatID() + "#m2"}},
		// m1 and m3 both contain the singular "progetto"; the Italian stemmer
		// maps the plural query "progetti" to the same stem, so both match.
		{name: "italian stemming", query: store.MessageQuery{Query: "progetti", Language: "italian"}, wantIDs: []string{chatID() + "#m3", chatID() + "#m1"}},
		{name: "auto", query: store.MessageQuery{Query: "progetto", Language: "auto"}, wantIDs: []string{chatID() + "#m3", chatID() + "#m1"}},
		{name: "sender filter", query: store.MessageQuery{Query: "progetto", SenderID: "nobody"}, wantIDs: nil},
		{name: "time filter", query: store.MessageQuery{Query: "progetto", After: ptrTime(testBaseTime.Add(90 * time.Second))}, wantIDs: []string{chatID() + "#m3"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits, more, err := st.SearchMessages(ctx, tc.query)
			if err != nil {
				t.Fatalf("SearchMessages: %v", err)
			}
			if more {
				t.Fatal("unexpected more results")
			}
			got := make([]string, 0, len(hits))
			for _, hit := range hits {
				got = append(got, hit.Message.GetId())
				if hit.ChatTitle != "Alice" {
					t.Fatalf("chat title = %q", hit.ChatTitle)
				}
			}
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("ids = %v, want %v", got, tc.wantIDs)
			}
			gotSet := make(map[string]struct{}, len(got))
			for _, id := range got {
				gotSet[id] = struct{}{}
			}
			for _, id := range tc.wantIDs {
				if _, ok := gotSet[id]; !ok {
					t.Fatalf("ids = %v, want %v", got, tc.wantIDs)
				}
			}
		})
	}

	// Pagination: one result at a time.
	first, more, err := st.SearchMessages(ctx, store.MessageQuery{Query: "progetto", Limit: 1})
	if err != nil || !more || len(first) != 1 {
		t.Fatalf("first page: %v %v %v", first, more, err)
	}
	second, more, err := st.SearchMessages(ctx, store.MessageQuery{
		Query:  "progetto",
		Limit:  1,
		Cursor: &store.MessageCursor{Score: first[0].Score, TS: first[0].Message.GetTimestamp().AsTime(), ID: first[0].Message.GetId()},
	})
	if err != nil || more || len(second) != 1 {
		t.Fatalf("second page: %v %v %v", second, more, err)
	}
	if second[0].Message.GetId() == first[0].Message.GetId() {
		t.Fatal("pagination returned the same message twice")
	}
}

func TestMessageEditAndDelete(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	apply(t, st, pool, chatID(), messageEvent("m1", "original", testBaseTime))

	edited := messageEvent("m1", "edited text", testBaseTime)
	edited.Type = connectorv1.EventType_EVENT_TYPE_MESSAGE_EDITED
	edited.Payload = &connectorv1.Event_MessageEdited{MessageEdited: edited.GetMessageNew()}
	edited.Seq = 99
	if result := apply(t, st, pool, chatID(), edited); !result.Appended {
		t.Fatalf("edit was not applied: %+v", result)
	}
	var text string
	if err := pool.QueryRow(ctx, `SELECT text FROM messages WHERE id = $1`, chatID()+"#m1").Scan(&text); err != nil {
		t.Fatalf("select text: %v", err)
	}
	if text != "edited text" {
		t.Fatalf("text = %q", text)
	}

	deleted := &connectorv1.Event{
		Seq:       100,
		Type:      connectorv1.EventType_EVENT_TYPE_MESSAGE_DELETED,
		CreatedAt: timestamppb.New(testBaseTime),
		Payload: &connectorv1.Event_MessageDeleted{MessageDeleted: &connectorv1.MessageDeleted{
			ChatId: chatID(), MessageId: chatID() + "#m1",
		}},
	}
	if result := apply(t, st, pool, chatID(), deleted); !result.Appended {
		t.Fatalf("delete was not applied: %+v", result)
	}
	var isDeleted bool
	if err := pool.QueryRow(ctx, `SELECT deleted FROM messages WHERE id = $1`, chatID()+"#m1").Scan(&isDeleted); err != nil || !isDeleted {
		t.Fatalf("deleted = %v, err = %v", isDeleted, err)
	}
	if hits, _, err := st.SearchMessages(ctx, store.MessageQuery{Query: "edited"}); err != nil || len(hits) != 0 {
		t.Fatalf("deleted message is searchable: %v %v", hits, err)
	}
}

func TestEventIdempotencyAndListing(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	event := messageEvent("m1", "hello", testBaseTime)
	first := apply(t, st, pool, chatID(), event)
	if !first.Appended {
		t.Fatalf("first event not appended: %+v", first)
	}
	replay := apply(t, st, pool, chatID(), event)
	if replay.Appended {
		t.Fatalf("replayed event was appended twice: %+v", replay)
	}

	latest, err := st.LatestEventSeq(ctx, testAccount)
	if err != nil {
		t.Fatalf("LatestEventSeq: %v", err)
	}
	if latest != uint64(first.Seq) { //nolint:gosec // ApplyResult sequences are positive
		t.Fatalf("latest = %d, want %d", latest, first.Seq)
	}
	events, err := st.ListEvents(ctx, store.EventQuery{AfterSeq: 0, Limit: 10})
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(events) != 1 || events[0].Type != "message.new" {
		t.Fatalf("events = %+v", events)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("event payload is not JSON: %v", err)
	}
	if _, ok := payload["message_new"]; !ok {
		t.Fatalf("payload = %v", payload)
	}
}

func TestContactSyncAndSearch(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	contacts := []*connectorv1.Contact{
		{Id: testAccount + ":alice", AccountId: testAccount, DisplayName: "Alice Rossi", Phone: "+393331234567", IsSaved: true},
		{Id: testAccount + ":bob", AccountId: testAccount, DisplayName: "Bob Bianchi", Username: "bob", IsSaved: true},
		{Id: testAccount + ":carol", AccountId: testAccount, DisplayName: "Carol Verdi"},
	}
	if err := st.SyncContacts(ctx, testAccount, "whatsapp", contacts, true); err != nil {
		t.Fatalf("SyncContacts: %v", err)
	}
	tests := []struct {
		query string
		want  int
	}{
		{"Alice", 1},
		{"333123", 1},
		{"bob", 1},
		{"Verdi", 1},
		{"zzz", 0},
	}
	for _, tc := range tests {
		hits, _, err := st.SearchContacts(ctx, store.ContactQuery{Query: tc.query})
		if err != nil {
			t.Fatalf("SearchContacts(%q): %v", tc.query, err)
		}
		if len(hits) != tc.want {
			t.Fatalf("SearchContacts(%q) = %d hits, want %d", tc.query, len(hits), tc.want)
		}
	}

	// A complete resync removes stale contacts.
	if err := st.SyncContacts(ctx, testAccount, "whatsapp", contacts[:2], true); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if hits, _, err := st.SearchContacts(ctx, store.ContactQuery{Query: "Carol"}); err != nil || len(hits) != 0 {
		t.Fatalf("stale contact remains: %v %v", hits, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM accounts WHERE id = $1`, testAccount); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if hits, _, err := st.SearchContacts(ctx, store.ContactQuery{Query: "Alice"}); err != nil || len(hits) != 0 {
		t.Fatalf("contacts survived account deletion: %v %v", hits, err)
	}
}

func ptrTime(value time.Time) *time.Time {
	return &value
}
