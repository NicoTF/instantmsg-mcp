package store_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
	gatewaystore "github.com/NicoTF/instantmsg-mcp/internal/store"
)

const (
	testAccount = "wa:test"
	aliceJID    = "393331234567@s.whatsapp.net"
	groupJID    = "120363000000000000@g.us"
	channelJID  = "120363000000000001@newsletter"
	aliceLID    = "123456789@lid"
)

var baseTime = time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T) (*pgxpool.Pool, *wastore.Store) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run WhatsApp store integration tests")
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
	if _, err := pool.Exec(ctx, `TRUNCATE accounts, whatsapp_chats, whatsapp_chat_aliases,
		whatsapp_messages, connector_outbox, connector_event_cursors,
		connector_send_results CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	st := wastore.New(pool, testAccount)
	if err := st.EnsureAccount(ctx); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	return pool, st
}

func chatSeed(nativeJID, title string) wastore.ChatSeed {
	return wastore.ChatSeed{
		NativeJID: nativeJID,
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Title:     title,
	}
}

func messageRecord(nativeJID, nativeID string, timestamp time.Time) wastore.MessageRecord {
	return wastore.MessageRecord{
		Chat:      chatSeed(nativeJID, "Alice"),
		NativeID:  nativeID,
		SenderID:  testAccount + ":" + nativeJID,
		Timestamp: timestamp,
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "hello " + nativeID,
		Payload:   []byte{0x01, 0x02},
		Raw:       []byte(`{"chat":"x"}`),
	}
}

func countEvents(t *testing.T, pool *pgxpool.Pool, eventType string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM connector_outbox WHERE account_id = $1 AND event_type = $2`,
		testAccount, eventType).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

func TestIngestMessageIdempotent(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()

	first := messageRecord(aliceJID, "M1", baseTime)
	first.Chat.UnreadDelta = 1
	inserted, err := st.IngestMessage(ctx, first)
	if err != nil {
		t.Fatalf("IngestMessage: %v", err)
	}
	if !inserted {
		t.Fatal("first ingest did not insert")
	}
	if inserted, err := st.IngestMessage(ctx, first); err != nil || inserted {
		t.Fatalf("duplicate ingest = %v, %v", inserted, err)
	}
	if got := countEvents(t, pool, "message.new"); got != 1 {
		t.Fatalf("message.new events = %d, want 1", got)
	}
	if got := countEvents(t, pool, "chat.updated"); got != 1 {
		t.Fatalf("chat.updated events = %d, want 1", got)
	}

	second := messageRecord(aliceJID, "M2", baseTime.Add(time.Minute))
	second.Chat.UnreadDelta = 1
	second.Chat.Title = ""
	if inserted, err := st.IngestMessage(ctx, second); err != nil || !inserted {
		t.Fatalf("second ingest = %v, %v", inserted, err)
	}

	chats, next, err := st.ListChats(ctx, wastore.ListChatsOptions{})
	if err != nil || next != "" {
		t.Fatalf("ListChats = %v, %v", next, err)
	}
	if len(chats) != 1 {
		t.Fatalf("chats = %d", len(chats))
	}
	chat := chats[0]
	if chat.GetId() != testAccount+":"+aliceJID || chat.GetUnread() != 2 || chat.GetTitle() != "Alice" {
		t.Fatalf("chat = %+v", chat)
	}
	if !chat.GetLastMessageAt().AsTime().Equal(baseTime.Add(time.Minute)) {
		t.Fatalf("last message at = %v", chat.GetLastMessageAt().AsTime())
	}

	if _, _, err := st.GetChat(ctx, testAccount+":missing@s.whatsapp.net"); !errors.Is(err, wastore.ErrChatNotFound) {
		t.Fatalf("GetChat missing = %v", err)
	}

	messages, next, err := st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chat.GetId(), Limit: 1})
	if err != nil || len(messages) != 1 || messages[0].GetText() != "hello M2" || next == "" {
		t.Fatalf("first page = %+v, next %q, %v", messages, next, err)
	}
	if messages[0].GetChatId() != chat.GetId() || messages[0].GetId() != chat.GetId()+"#M2" {
		t.Fatalf("message ids = %q, %q", messages[0].GetChatId(), messages[0].GetId())
	}
	older, next, err := st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chat.GetId(), Limit: 1, Cursor: next})
	if err != nil || len(older) != 1 || older[0].GetText() != "hello M1" || next != "" {
		t.Fatalf("second page = %+v, next %q, %v", older, next, err)
	}

	after := baseTime.Add(30 * time.Second)
	filtered, _, err := st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chat.GetId(), After: &after})
	if err != nil || len(filtered) != 1 || filtered[0].GetId() != chat.GetId()+"#M2" {
		t.Fatalf("after filter = %+v, %v", filtered, err)
	}
	before := baseTime.Add(30 * time.Second)
	filtered, _, err = st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chat.GetId(), Before: &before})
	if err != nil || len(filtered) != 1 || filtered[0].GetId() != chat.GetId()+"#M1" {
		t.Fatalf("before filter = %+v, %v", filtered, err)
	}
}

func TestChatFiltersAndPagination(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()

	seeds := []wastore.ChatSeed{
		{NativeJID: aliceJID, Kind: connectorv1.ChatKind_CHAT_KIND_DIRECT, Title: "Alice", LastMessageAt: baseTime.Add(3 * time.Minute)},
		{NativeJID: groupJID, Kind: connectorv1.ChatKind_CHAT_KIND_GROUP, Title: "Team", LastMessageAt: baseTime.Add(2 * time.Minute)},
		{NativeJID: channelJID, Kind: connectorv1.ChatKind_CHAT_KIND_CHANNEL, Title: "News", LastMessageAt: baseTime.Add(time.Minute)},
	}
	for _, seed := range seeds {
		if _, err := st.EnsureChat(ctx, seed); err != nil {
			t.Fatalf("EnsureChat: %v", err)
		}
	}
	unread := int32(3)
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{NativeJID: aliceJID, Kind: connectorv1.ChatKind_CHAT_KIND_DIRECT, UnreadDelta: unread}); err != nil {
		t.Fatalf("increment unread: %v", err)
	}

	chats, _, err := st.ListChats(ctx, wastore.ListChatsOptions{Query: "tea"})
	if err != nil || len(chats) != 1 || chats[0].GetTitle() != "Team" {
		t.Fatalf("query filter = %+v, %v", chats, err)
	}
	chats, _, err = st.ListChats(ctx, wastore.ListChatsOptions{Kind: connectorv1.ChatKind_CHAT_KIND_CHANNEL})
	if err != nil || len(chats) != 1 || chats[0].GetId() != testAccount+":"+channelJID {
		t.Fatalf("kind filter = %+v, %v", chats, err)
	}
	chats, _, err = st.ListChats(ctx, wastore.ListChatsOptions{UnreadOnly: true})
	if err != nil || len(chats) != 1 || chats[0].GetUnread() != 3 {
		t.Fatalf("unread filter = %+v, %v", chats, err)
	}

	page, next, err := st.ListChats(ctx, wastore.ListChatsOptions{Limit: 2})
	if err != nil || len(page) != 2 || next == "" {
		t.Fatalf("page 1 = %+v, %q, %v", page, next, err)
	}
	if page[0].GetId() != testAccount+":"+aliceJID || page[1].GetId() != testAccount+":"+groupJID {
		t.Fatalf("page 1 order = %v, %v", page[0].GetId(), page[1].GetId())
	}
	page, next, err = st.ListChats(ctx, wastore.ListChatsOptions{Limit: 2, Cursor: next})
	if err != nil || len(page) != 1 || next != "" || page[0].GetId() != testAccount+":"+channelJID {
		t.Fatalf("page 2 = %+v, %q, %v", page, next, err)
	}
	if _, _, err := st.ListChats(ctx, wastore.ListChatsOptions{Cursor: "not-a-cursor"}); !errors.Is(err, wastore.ErrInvalidCursor) {
		t.Fatalf("invalid cursor = %v", err)
	}
}

func TestIngestEditAndDeletion(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()

	if _, err := st.IngestMessage(ctx, messageRecord(aliceJID, "M1", baseTime)); err != nil {
		t.Fatalf("IngestMessage: %v", err)
	}
	edit := messageRecord(aliceJID, "M1", baseTime.Add(time.Minute))
	edit.Text = "edited"
	edit.Kind = connectorv1.MessageKind_MESSAGE_KIND_TEXT
	edit.EditedAt = baseTime.Add(time.Minute)
	if err := st.IngestEdit(ctx, edit); err != nil {
		t.Fatalf("IngestEdit: %v", err)
	}
	if err := st.IngestEdit(ctx, edit); err != nil {
		t.Fatalf("second IngestEdit: %v", err)
	}
	if got := countEvents(t, pool, "message.edited"); got != 2 {
		t.Fatalf("message.edited events = %d", got)
	}
	chatID := testAccount + ":" + aliceJID
	messages, _, err := st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chatID})
	if err != nil || len(messages) != 1 || messages[0].GetText() != "edited" || messages[0].GetEditedAt() == nil {
		t.Fatalf("edited messages = %+v, %v", messages, err)
	}

	if err := st.IngestDeletion(ctx, chatSeed(aliceJID, ""), "M1"); err != nil {
		t.Fatalf("IngestDeletion: %v", err)
	}
	messages, _, err = st.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chatID})
	if err != nil || len(messages) != 1 || !messages[0].GetDeleted() || messages[0].GetText() != "" {
		t.Fatalf("deleted messages = %+v, %v", messages, err)
	}
	if got := countEvents(t, pool, "message.deleted"); got != 1 {
		t.Fatalf("message.deleted events = %d", got)
	}
}

func TestAliasesPreventChatSplit(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()

	lidNative := aliceLID
	if _, err := st.IngestMessage(ctx, wastore.MessageRecord{
		Chat:      chatSeed(lidNative, "Alice LID"),
		NativeID:  "M1",
		Timestamp: baseTime,
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "from lid",
	}); err != nil {
		t.Fatalf("IngestMessage lid: %v", err)
	}
	native, found, err := st.ResolveChatJID(ctx, []string{aliceJID, lidNative}, aliceJID)
	if err != nil || !found || native != lidNative {
		t.Fatalf("ResolveChatJID = %q, %v, %v", native, found, err)
	}
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: lidNative,
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Aliases:   []string{aliceJID},
	}); err != nil {
		t.Fatalf("add alias: %v", err)
	}
	chats, _, err := st.ListChats(ctx, wastore.ListChatsOptions{})
	if err != nil || len(chats) != 1 {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	native, found, err = st.ResolveChatJID(ctx, []string{aliceJID}, aliceJID)
	if err != nil || !found || native != lidNative {
		t.Fatalf("ResolveChatJID phone alias = %q, %v, %v", native, found, err)
	}
}

func TestResetUnreadAndMarkReadCandidates(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()

	chatID := testAccount + ":" + groupJID
	alice := messageRecord(groupJID, "M1", baseTime)
	alice.Chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
	alice.Chat.UnreadDelta = 1
	alice.SenderID = testAccount + ":" + aliceJID
	if _, err := st.IngestMessage(ctx, alice); err != nil {
		t.Fatalf("IngestMessage alice: %v", err)
	}
	bob := messageRecord(groupJID, "M2", baseTime.Add(time.Minute))
	bob.Chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
	bob.Chat.UnreadDelta = 1
	bob.SenderID = testAccount + ":393339999999@s.whatsapp.net"
	if _, err := st.IngestMessage(ctx, bob); err != nil {
		t.Fatalf("IngestMessage bob: %v", err)
	}

	groups, err := st.MarkReadCandidates(ctx, chatID, nil, 100)
	if err != nil || len(groups) != 2 {
		t.Fatalf("MarkReadCandidates = %+v, %v", groups, err)
	}
	if len(groups[0].NativeIDs) != 1 || groups[0].NativeIDs[0] != "M2" {
		t.Fatalf("first group = %+v", groups[0])
	}
	upTo := baseTime
	groups, err = st.MarkReadCandidates(ctx, chatID, &upTo, 100)
	if err != nil || len(groups) != 1 || groups[0].NativeIDs[0] != "M1" {
		t.Fatalf("up-to groups = %+v, %v", groups, err)
	}

	chat, _, err := st.GetChat(ctx, chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if chat.GetUnread() != 2 {
		t.Fatalf("unread before reset = %d", chat.GetUnread())
	}
	if _, err := st.ResetUnread(ctx, chatID); err != nil {
		t.Fatalf("ResetUnread: %v", err)
	}
	chat, _, err = st.GetChat(ctx, chatID)
	if err != nil || chat.GetUnread() != 0 {
		t.Fatalf("unread after reset = %d, %v", chat.GetUnread(), err)
	}
}

func TestIngestReceipt(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	chatID := testAccount + ":" + aliceJID
	if err := st.IngestReceipt(ctx, &connectorv1.Receipt{
		ChatId:     chatID,
		MessageIds: []string{chatID + "#M1"},
		Type:       connectorv1.ReceiptType_RECEIPT_TYPE_READ,
	}); err != nil {
		t.Fatalf("IngestReceipt: %v", err)
	}
	if got := countEvents(t, pool, "receipt"); got != 1 {
		t.Fatalf("receipt events = %d", got)
	}
}

// ingestIncoming mirrors one live incoming message that raises the counter.
func ingestIncoming(t *testing.T, st *wastore.Store, nativeID string, at time.Time, kind connectorv1.MessageKind) {
	t.Helper()
	record := messageRecord(aliceJID, nativeID, at)
	record.Kind = kind
	if kind != connectorv1.MessageKind_MESSAGE_KIND_REACTION {
		record.Chat.UnreadDelta = 1
	}
	if _, err := st.IngestMessage(context.Background(), record); err != nil {
		t.Fatalf("IngestMessage %s: %v", nativeID, err)
	}
}

func unreadOf(t *testing.T, st *wastore.Store, chatID string) int32 {
	t.Helper()
	chat, _, err := st.GetChat(context.Background(), chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	return chat.GetUnread()
}

func TestApplyRead(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	chatID := testAccount + ":" + aliceJID

	ingestIncoming(t, st, "M1", baseTime, connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	ingestIncoming(t, st, "M2", baseTime.Add(time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	ingestIncoming(t, st, "R1", baseTime.Add(90*time.Second), connectorv1.MessageKind_MESSAGE_KIND_REACTION)
	ingestIncoming(t, st, "M3", baseTime.Add(2*time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	if got := unreadOf(t, st, chatID); got != 3 {
		t.Fatalf("unread before read = %d, want 3", got)
	}
	updates := countEvents(t, pool, "chat.updated")

	// A read covering M2 leaves only M3; the reaction is not counted.
	chat, changed, err := st.ApplyRead(ctx, chatID, []string{"M1", "M2"}, baseTime.Add(time.Hour))
	if err != nil || !changed || chat.GetUnread() != 1 {
		t.Fatalf("ApplyRead known ids = %+v, %v, %v", chat, changed, err)
	}
	if got := countEvents(t, pool, "chat.updated"); got != updates+1 {
		t.Fatalf("chat.updated events = %d, want %d", got, updates+1)
	}

	// An older threshold never raises the counter and emits nothing.
	if _, changed, err := st.ApplyRead(ctx, chatID, []string{"unknown"}, baseTime.Add(-time.Hour)); err != nil || changed {
		t.Fatalf("ApplyRead older threshold = %v, %v", changed, err)
	}
	if got := unreadOf(t, st, chatID); got != 1 {
		t.Fatalf("unread after older read = %d, want 1", got)
	}
	if got := countEvents(t, pool, "chat.updated"); got != updates+1 {
		t.Fatalf("chat.updated events after no-op = %d", got)
	}

	// Unknown ids fall back to the receipt timestamp.
	if _, changed, err := st.ApplyRead(ctx, chatID, []string{"unknown"}, baseTime.Add(3*time.Minute)); err != nil || !changed {
		t.Fatalf("ApplyRead fallback = %v, %v", changed, err)
	}
	if got := unreadOf(t, st, chatID); got != 0 {
		t.Fatalf("unread after fallback read = %d, want 0", got)
	}

	// Unknown chats are ignored.
	if _, changed, err := st.ApplyRead(ctx, testAccount+":missing@s.whatsapp.net", nil, baseTime); err != nil || changed {
		t.Fatalf("ApplyRead unknown chat = %v, %v", changed, err)
	}
}

func TestMarkChatUnread(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()
	chatID := testAccount + ":" + aliceJID
	if _, err := st.EnsureChat(ctx, chatSeed(aliceJID, "Alice")); err != nil {
		t.Fatalf("EnsureChat: %v", err)
	}
	if _, changed, err := st.MarkChatUnread(ctx, chatID); err != nil || !changed {
		t.Fatalf("MarkChatUnread = %v, %v", changed, err)
	}
	if got := unreadOf(t, st, chatID); got != 1 {
		t.Fatalf("unread = %d, want 1", got)
	}
	ingestIncoming(t, st, "M1", baseTime, connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	ingestIncoming(t, st, "M2", baseTime.Add(time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	if _, changed, err := st.MarkChatUnread(ctx, chatID); err != nil || changed {
		t.Fatalf("MarkChatUnread on unread chat = %v, %v", changed, err)
	}
	if got := unreadOf(t, st, chatID); got != 3 {
		t.Fatalf("unread = %d, want 3", got)
	}
	if _, changed, err := st.MarkChatUnread(ctx, testAccount+":missing@s.whatsapp.net"); err != nil || changed {
		t.Fatalf("MarkChatUnread unknown chat = %v, %v", changed, err)
	}
}

func TestUnreadSnapshot(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	chatID := testAccount + ":" + aliceJID
	for i, id := range []string{"M1", "M2", "M3", "M4", "M5"} {
		ingestIncoming(t, st, id, baseTime.Add(time.Duration(i)*time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	}
	if got := unreadOf(t, st, chatID); got != 5 {
		t.Fatalf("unread = %d, want 5", got)
	}

	// A snapshot older than the mirrored messages is ignored.
	zero := int32(0)
	stale := wastore.ChatSeed{NativeJID: aliceJID, UnreadSet: &zero, UnreadSnapshot: true, LastMessageAt: baseTime}
	if _, err := st.EnsureChat(ctx, stale); err != nil {
		t.Fatalf("EnsureChat stale snapshot: %v", err)
	}
	if got := unreadOf(t, st, chatID); got != 5 {
		t.Fatalf("unread after stale snapshot = %d, want 5", got)
	}

	// Without the snapshot flag the counter of an existing chat is kept.
	plain := wastore.ChatSeed{NativeJID: aliceJID, UnreadSet: &zero, LastMessageAt: baseTime.Add(time.Hour)}
	if _, err := st.EnsureChat(ctx, plain); err != nil {
		t.Fatalf("EnsureChat plain: %v", err)
	}
	if got := unreadOf(t, st, chatID); got != 5 {
		t.Fatalf("unread after plain seed = %d, want 5", got)
	}

	// A current snapshot is authoritative and emits chat.updated.
	updates := countEvents(t, pool, "chat.updated")
	two := int32(2)
	current := wastore.ChatSeed{NativeJID: aliceJID, UnreadSet: &two, UnreadSnapshot: true, LastMessageAt: baseTime.Add(2 * time.Hour)}
	if _, err := st.EnsureChat(ctx, current); err != nil {
		t.Fatalf("EnsureChat current snapshot: %v", err)
	}
	if got := unreadOf(t, st, chatID); got != 2 {
		t.Fatalf("unread after snapshot = %d, want 2", got)
	}
	if got := countEvents(t, pool, "chat.updated"); got != updates+1 {
		t.Fatalf("chat.updated events = %d, want %d", got, updates+1)
	}
}

func TestReconcileUnread(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	chatID := testAccount + ":" + aliceJID

	ingestIncoming(t, st, "M1", baseTime, connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	reply := messageRecord(aliceJID, "O1", baseTime.Add(time.Minute))
	reply.Direction = connectorv1.Direction_DIRECTION_OUTGOING
	if _, err := st.IngestMessage(ctx, reply); err != nil {
		t.Fatalf("IngestMessage reply: %v", err)
	}
	ingestIncoming(t, st, "M2", baseTime.Add(2*time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	ingestIncoming(t, st, "M3", baseTime.Add(3*time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)

	// A group without any outgoing message is left alone.
	groupChatID := testAccount + ":" + groupJID
	group := messageRecord(groupJID, "G1", baseTime)
	group.Chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
	group.Chat.UnreadDelta = 1
	if _, err := st.IngestMessage(ctx, group); err != nil {
		t.Fatalf("IngestMessage group: %v", err)
	}

	if got := unreadOf(t, st, chatID); got != 3 {
		t.Fatalf("unread before reconcile = %d, want 3", got)
	}
	updates := countEvents(t, pool, "chat.updated")
	changed, err := st.ReconcileUnread(ctx)
	if err != nil || changed != 1 {
		t.Fatalf("ReconcileUnread = %d, %v", changed, err)
	}
	if got := unreadOf(t, st, chatID); got != 2 {
		t.Fatalf("unread after reconcile = %d, want 2", got)
	}
	if got := unreadOf(t, st, groupChatID); got != 1 {
		t.Fatalf("group unread after reconcile = %d, want 1", got)
	}
	if got := countEvents(t, pool, "chat.updated"); got != updates+1 {
		t.Fatalf("chat.updated events = %d, want %d", got, updates+1)
	}
	if changed, err := st.ReconcileUnread(ctx); err != nil || changed != 0 {
		t.Fatalf("second reconcile = %d, %v", changed, err)
	}
}

func TestEnsureSchemaAndAccountLock(t *testing.T) {
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run WhatsApp store integration tests")
	}
	pool, _ := setup(t)
	ctx := context.Background()

	if err := wastore.EnsureSchema(ctx, dsn, "wa_test_schema"); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = 'wa_test_schema')`).Scan(&exists); err != nil || !exists {
		t.Fatalf("schema exists = %v, %v", exists, err)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA wa_test_schema CASCADE`); err != nil {
		t.Fatalf("drop schema: %v", err)
	}
	if err := wastore.EnsureSchema(ctx, dsn, "Bad Schema"); err == nil {
		t.Fatal("EnsureSchema accepted an invalid identifier")
	}

	first, err := whatsapp.AcquireAccountLock(ctx, dsn, "wa:test-lock")
	if err != nil {
		t.Fatalf("AcquireAccountLock: %v", err)
	}
	if _, err := whatsapp.AcquireAccountLock(ctx, dsn, "wa:test-lock"); !errors.Is(err, whatsapp.ErrAccountLocked) {
		t.Fatalf("second lock = %v", err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatalf("release lock: %v", err)
	}
	second, err := whatsapp.AcquireAccountLock(ctx, dsn, "wa:test-lock")
	if err != nil {
		t.Fatalf("re-acquire lock: %v", err)
	}
	if err := second.Close(ctx); err != nil {
		t.Fatalf("release second lock: %v", err)
	}
}

func TestReconcileRetainedDirectRead(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	chatID := wastore.ChatID(testAccount, aliceJID)
	ingestIncoming(t, st, "M1", baseTime, connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	ingestIncoming(t, st, "M2", baseTime.Add(time.Minute), connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	gateway := gatewaystore.New(pool)
	apply := func(event *connectorv1.Event) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := gateway.ApplyEvent(ctx, tx, testAccount, event)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	receipt := func(chat, id string, kind connectorv1.ReceiptType) {
		t.Helper()
		apply(&connectorv1.Event{
			Type: connectorv1.EventType_EVENT_TYPE_RECEIPT,
			Payload: &connectorv1.Event_Receipt{Receipt: &connectorv1.Receipt{
				ChatId: chat, MessageIds: []string{wastore.MessageID(chat, id)}, Type: kind,
			}},
		})
	}
	check := func(want int32, changes int) {
		t.Helper()
		got, err := st.ReconcileUnread(ctx)
		if err != nil || got != changes {
			t.Fatalf("changed %d, want %d: %v", got, changes, err)
		}
		if unread := unreadOf(t, st, chatID); unread != want {
			t.Fatalf("unread = %d, want %d", unread, want)
		}
	}
	group := messageRecord(groupJID, "G1", baseTime)
	group.Chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
	group.Chat.UnreadDelta = 1
	if _, err := st.IngestMessage(ctx, group); err != nil {
		t.Fatal(err)
	}
	groupID := wastore.ChatID(testAccount, groupJID)
	const read = connectorv1.ReceiptType_RECEIPT_TYPE_READ
	receipt(groupID, "G1", read)
	receipt(chatID, "M2", connectorv1.ReceiptType_RECEIPT_TYPE_DELIVERED)
	receipt(chatID, "missing", read)
	check(2, 0)
	receipt(chatID, "M1", read)
	check(1, 1)
	check(1, 0)
	receipt(chatID, "M2", read)
	check(0, 1)
	chats, _, err := st.ListChats(ctx, wastore.ListChatsOptions{UnreadOnly: true})
	if err != nil || len(chats) != 1 || chats[0].GetId() != groupID {
		t.Fatalf("expected only the group to remain unread, got %v, %v", chats, err)
	}
	chat, _, err := st.MarkChatUnread(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	apply(&connectorv1.Event{
		Type:    connectorv1.EventType_EVENT_TYPE_CHAT_UPDATED,
		Payload: &connectorv1.Event_ChatUpdated{ChatUpdated: &connectorv1.ChatUpdate{Chat: chat}},
	})
	check(1, 0)
}

func TestListDirectChats(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()

	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: aliceJID,
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Title:     "Alice",
		Aliases:   []string{aliceLID},
	}); err != nil {
		t.Fatalf("EnsureChat alice: %v", err)
	}
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: groupJID,
		Kind:      connectorv1.ChatKind_CHAT_KIND_GROUP,
		Title:     "Team",
	}); err != nil {
		t.Fatalf("EnsureChat group: %v", err)
	}

	chats, err := st.ListDirectChats(ctx)
	if err != nil {
		t.Fatalf("ListDirectChats: %v", err)
	}
	if len(chats) != 1 || chats[0].NativeJID != aliceJID || chats[0].Title != "Alice" {
		t.Fatalf("direct chats = %+v", chats)
	}
	if len(chats[0].Aliases) != 2 {
		t.Fatalf("aliases = %v", chats[0].Aliases)
	}
	aliases := make(map[string]bool, 2)
	for _, alias := range chats[0].Aliases {
		aliases[alias] = true
	}
	if !aliases[aliceJID] || !aliases[aliceLID] {
		t.Fatalf("aliases = %v", chats[0].Aliases)
	}
}
