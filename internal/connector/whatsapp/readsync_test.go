package whatsapp

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

const readAccount = "wa:read"

var readBase = time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)

func TestIsMuted(t *testing.T) {
	now := readBase
	cases := []struct {
		name  string
		muted bool
		end   int64
		want  bool
	}{
		{"unmuted", false, -1, false},
		{"forever", true, -1, true},
		{"no end", true, 0, true},
		{"future end", true, now.Add(time.Hour).UnixMilli(), true},
		{"expired", true, now.Add(-time.Hour).UnixMilli(), false},
	}
	for _, tc := range cases {
		if got := isMuted(tc.muted, tc.end, now); got != tc.want {
			t.Errorf("%s: isMuted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCountsAsUnread(t *testing.T) {
	if !countsAsUnread(connectorv1.MessageKind_MESSAGE_KIND_TEXT) || !countsAsUnread(connectorv1.MessageKind_MESSAGE_KIND_IMAGE) {
		t.Fatal("content messages must count as unread")
	}
	if countsAsUnread(connectorv1.MessageKind_MESSAGE_KIND_REACTION) || countsAsUnread(connectorv1.MessageKind_MESSAGE_KIND_SYSTEM) {
		t.Fatal("reactions and system notices must not count as unread")
	}
}

func TestCarriesUnreadSnapshot(t *testing.T) {
	for _, syncType := range []waHistorySync.HistorySync_HistorySyncType{
		waHistorySync.HistorySync_INITIAL_BOOTSTRAP, waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_FULL,
	} {
		if !carriesUnreadSnapshot(syncType) {
			t.Errorf("%s should carry an unread snapshot", syncType)
		}
	}
	for _, syncType := range []waHistorySync.HistorySync_HistorySyncType{
		waHistorySync.HistorySync_ON_DEMAND, waHistorySync.HistorySync_PUSH_NAME,
	} {
		if carriesUnreadSnapshot(syncType) {
			t.Errorf("%s should not carry an unread snapshot", syncType)
		}
	}
}

func setupReadSync(t *testing.T) (*wastore.Store, *normalizer) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run WhatsApp read sync integration tests")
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
	st := wastore.New(pool, readAccount)
	if err := st.EnsureAccount(ctx); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	return st, newNormalizer(readAccount, st, logger)
}

func liveMessage(t *testing.T, chat, sender types.JID, id string, at time.Time, fromMe bool, message *waE2E.Message) *events.Message {
	t.Helper()
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: fromMe},
			ID:            id,
			Timestamp:     at,
		},
		Message: message,
	}
}

func textMessage(text string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(text)}
}

func readUnread(t *testing.T, st *wastore.Store, chatID string) int32 {
	t.Helper()
	chat, _, err := st.GetChat(context.Background(), chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	return chat.GetUnread()
}

func TestReadSyncFromOtherDevices(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	alice := testJID(t, "393331234567@s.whatsapp.net")
	me := testJID(t, "393330000000@s.whatsapp.net")
	chatID := wastore.ChatID(readAccount, alice.String())

	for i, id := range []string{"M1", "M2", "M3"} {
		if err := n.handleMessage(ctx, liveMessage(t, alice, alice, id, readBase.Add(time.Duration(i)*time.Minute), false, textMessage("hi"))); err != nil {
			t.Fatalf("handleMessage %s: %v", id, err)
		}
	}
	// Reactions do not raise the counter.
	reaction := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:  &waCommon.MessageKey{ID: proto.String("M1")},
		Text: proto.String("👍"),
	}}
	if err := n.handleMessage(ctx, liveMessage(t, alice, alice, "R1", readBase.Add(3*time.Minute), false, reaction)); err != nil {
		t.Fatalf("handleMessage reaction: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 3 {
		t.Fatalf("unread after incoming = %d, want 3", got)
	}

	// A read receipt from the contact concerns our messages: no change.
	if err := n.handleReceipt(ctx, &events.Receipt{
		MessageSource: types.MessageSource{Chat: alice, Sender: alice},
		MessageIDs:    []types.MessageID{"OUT"},
		Timestamp:     readBase.Add(4 * time.Minute),
		Type:          types.ReceiptTypeRead,
	}); err != nil {
		t.Fatalf("handleReceipt contact: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 3 {
		t.Fatalf("unread after contact receipt = %d, want 3", got)
	}

	// Reading M1 and M2 on the phone leaves M3 unread.
	if err := n.handleReceipt(ctx, &events.Receipt{
		MessageSource: types.MessageSource{Chat: alice, Sender: me, IsFromMe: true},
		MessageIDs:    []types.MessageID{"M1", "M2"},
		Timestamp:     readBase.Add(5 * time.Minute),
		Type:          types.ReceiptTypeReadSelf,
	}); err != nil {
		t.Fatalf("handleReceipt self: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 1 {
		t.Fatalf("unread after read-self = %d, want 1", got)
	}

	// Mark as unread, then as read, from the phone.
	if err := n.handleMarkChatAsRead(ctx, &events.MarkChatAsRead{
		JID: alice, Timestamp: readBase.Add(6 * time.Minute),
		Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(true)},
	}); err != nil {
		t.Fatalf("handleMarkChatAsRead read: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 0 {
		t.Fatalf("unread after mark read = %d, want 0", got)
	}
	if err := n.handleMarkChatAsRead(ctx, &events.MarkChatAsRead{
		JID: alice, Timestamp: readBase.Add(7 * time.Minute),
		Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(false)},
	}); err != nil {
		t.Fatalf("handleMarkChatAsRead unread: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 1 {
		t.Fatalf("unread after mark unread = %d, want 1", got)
	}

	// Replying from the phone marks the chat read.
	if err := n.handleMessage(ctx, liveMessage(t, alice, me, "O1", readBase.Add(8*time.Minute), true, textMessage("reply"))); err != nil {
		t.Fatalf("handleMessage reply: %v", err)
	}
	if got := readUnread(t, st, chatID); got != 0 {
		t.Fatalf("unread after reply = %d, want 0", got)
	}

	// Archive and mute flags follow the phone.
	if err := n.handleArchive(ctx, &events.Archive{JID: alice, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}}); err != nil {
		t.Fatalf("handleArchive: %v", err)
	}
	if err := n.handleMute(ctx, &events.Mute{JID: alice, Action: &waSyncAction.MuteAction{Muted: proto.Bool(true), MuteEndTimestamp: proto.Int64(-1)}}); err != nil {
		t.Fatalf("handleMute: %v", err)
	}
	chat, _, err := st.GetChat(ctx, chatID)
	if err != nil || !chat.GetArchived() || !chat.GetMuted() {
		t.Fatalf("chat flags = %+v, %v", chat, err)
	}
}

type fakeContacts map[types.JID]types.ContactInfo

func (f fakeContacts) GetContact(_ context.Context, user types.JID) (types.ContactInfo, error) {
	return f[user], nil
}

func readTitle(t *testing.T, st *wastore.Store, chatID string) string {
	t.Helper()
	chat, _, err := st.GetChat(context.Background(), chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	return chat.GetTitle()
}

func TestDirectChatTitleUsesDisplayName(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	alice := testJID(t, "393331234567@s.whatsapp.net")
	bob := testJID(t, "393337654321@s.whatsapp.net")
	carol := testJID(t, "393339999999@s.whatsapp.net")
	me := testJID(t, "393330000000@s.whatsapp.net")
	n.setContacts(fakeContacts{bob: {Found: true, FullName: "Bob Saved"}})
	n.setWebParser(func(types.JID, *waWeb.WebMessageInfo) (*events.Message, error) { return nil, nil })

	if err := n.handleHistorySync(ctx, &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		Conversations: []*waHistorySync.Conversation{
			{ID: proto.String(alice.String()), DisplayName: proto.String("Alice Display")},
			{ID: proto.String(bob.String()), DisplayName: proto.String("Bob Display")},
		},
	}); err != nil {
		t.Fatalf("handleHistorySync: %v", err)
	}
	aliceID := wastore.ChatID(readAccount, alice.String())
	if got := readTitle(t, st, aliceID); got != "Alice Display" {
		t.Fatalf("alice title = %q, want conversation display name", got)
	}
	if got := readTitle(t, st, wastore.ChatID(readAccount, bob.String())); got != "Bob Saved" {
		t.Fatalf("bob title = %q, want contact display name", got)
	}

	// An outgoing message carries the account's own push name.
	outgoing := liveMessage(t, alice, me, "O1", readBase, true, textMessage("hi"))
	outgoing.Info.PushName = "Me"
	if err := n.handleMessage(ctx, outgoing); err != nil {
		t.Fatalf("handleMessage outgoing: %v", err)
	}
	if got := readTitle(t, st, aliceID); got != "Alice Display" {
		t.Fatalf("alice title after outgoing = %q", got)
	}

	// An incoming message from an unknown contact uses the sender push name.
	incoming := liveMessage(t, carol, carol, "I1", readBase, false, textMessage("hi"))
	incoming.Info.PushName = "Carol Push"
	if err := n.handleMessage(ctx, incoming); err != nil {
		t.Fatalf("handleMessage incoming: %v", err)
	}
	if got := readTitle(t, st, wastore.ChatID(readAccount, carol.String())); got != "Carol Push" {
		t.Fatalf("carol title = %q", got)
	}
}

func TestUnreadOnlySelfReceiptsWithoutSenderFlag(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	alice := testJID(t, "393331234567@s.whatsapp.net")
	for i, kind := range []types.ReceiptType{types.ReceiptTypeReadSelf, types.ReceiptTypePlayedSelf} {
		id := []string{"M1", "M2"}[i]
		at := readBase.Add(time.Duration(i) * time.Minute)
		if err := n.handleMessage(ctx, liveMessage(t, alice, alice, id, at, false, textMessage("hello"))); err != nil {
			t.Fatal(err)
		}
		if err := n.handleReceipt(ctx, &events.Receipt{
			MessageSource: types.MessageSource{Chat: alice},
			MessageIDs:    []types.MessageID{id}, Timestamp: at, Type: kind,
		}); err != nil {
			t.Fatal(err)
		}
		chats, _, err := st.ListChats(ctx, wastore.ListChatsOptions{UnreadOnly: true})
		if err != nil || len(chats) != 0 {
			t.Errorf("%s: unread chats = %v, err = %v", kind, chats, err)
		}
	}
}

func TestUnreadOnlyHistoryLastMsgTimestamp(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	n.setWebParser(func(types.JID, *waWeb.WebMessageInfo) (*events.Message, error) { return nil, nil })
	alice := testJID(t, "393331234567@s.whatsapp.net")
	if err := n.handleMessage(ctx, liveMessage(t, alice, alice, "M1", readBase, false, textMessage("hello"))); err != nil {
		t.Fatal(err)
	}
	apply := func(kind waHistorySync.HistorySync_HistorySyncType, at uint64, marked bool, want int) {
		t.Helper()
		conv := &waHistorySync.Conversation{
			ID: proto.String(alice.String()), LastMsgTimestamp: proto.Uint64(at),
			UnreadCount: proto.Uint32(0), MarkedAsUnread: proto.Bool(marked),
		}
		if err := n.handleHistorySync(ctx, &waHistorySync.HistorySync{SyncType: kind.Enum(), Conversations: []*waHistorySync.Conversation{conv}}); err != nil {
			t.Fatal(err)
		}
		chats, _, err := st.ListChats(ctx, wastore.ListChatsOptions{UnreadOnly: true})
		if err != nil || len(chats) != want {
			t.Errorf("%s: unread chats = %v, err = %v, want %d", kind, chats, err, want)
		}
	}
	ts := uint64(readBase.Unix()) //nolint:gosec // fixed positive test date
	apply(waHistorySync.HistorySync_ON_DEMAND, ts, false, 1)
	apply(waHistorySync.HistorySync_RECENT, ts-1, false, 1)
	apply(waHistorySync.HistorySync_RECENT, ts, false, 0)
	apply(waHistorySync.HistorySync_FULL, ts*1000, true, 1)
	apply(waHistorySync.HistorySync_FULL, ts*1000, false, 0)
}

func TestDirectChatTitleResolvesLIDHistory(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	phone := testJID(t, "393331234567@s.whatsapp.net")
	lid := testJID(t, "123456789@lid")
	n.setLIDResolver(fakeLIDs{lid.String(): phone})
	n.setContacts(fakeContacts{phone: {Found: true, FullName: "Alice Saved"}})
	n.setWebParser(func(types.JID, *waWeb.WebMessageInfo) (*events.Message, error) { return nil, nil })

	if err := n.handleHistorySync(ctx, &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		Conversations: []*waHistorySync.Conversation{{
			ID:          proto.String(lid.String()),
			PnJID:       proto.String(phone.String()),
			DisplayName: proto.String("Alice Push"),
		}},
	}); err != nil {
		t.Fatalf("handleHistorySync: %v", err)
	}

	chatID := wastore.ChatID(readAccount, phone.String())
	if got := readTitle(t, st, chatID); got != "Alice Saved" {
		t.Fatalf("title = %q, want saved contact name", got)
	}
	nativeJID, found, err := st.ResolveChatJID(ctx, []string{lid.String(), phone.String()}, phone.String())
	if err != nil || !found || nativeJID != phone.String() {
		t.Fatalf("ResolveChatJID = %q, %v, %v; want %v", nativeJID, found, err, phone)
	}
}

func TestContactUpdateRetitlesDirectChat(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	carol := testJID(t, "393339999999@s.whatsapp.net")
	n.setWebParser(func(types.JID, *waWeb.WebMessageInfo) (*events.Message, error) { return nil, nil })

	incoming := liveMessage(t, carol, carol, "I1", readBase, false, textMessage("hi"))
	incoming.Info.PushName = "Carol Push"
	if err := n.handleMessage(ctx, incoming); err != nil {
		t.Fatalf("handleMessage: %v", err)
	}
	chatID := wastore.ChatID(readAccount, carol.String())
	if got := readTitle(t, st, chatID); got != "Carol Push" {
		t.Fatalf("initial title = %q", got)
	}

	n.setContacts(fakeContacts{carol: {Found: true, FullName: "Carol Saved"}})
	if err := n.handleContact(ctx, carol, types.EmptyJID); err != nil {
		t.Fatalf("handleContact: %v", err)
	}
	if got := readTitle(t, st, chatID); got != "Carol Saved" {
		t.Fatalf("updated title = %q, want saved contact name", got)
	}
}

func TestRetitleDirectChats(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	alice := testJID(t, "393331234567@s.whatsapp.net")
	aliceLID := testJID(t, "123456789@lid")
	bob := testJID(t, "393337654321@s.whatsapp.net")
	group := testJID(t, "120363000000000000@g.us")
	n.setLIDResolver(fakeLIDs{aliceLID.String(): alice})
	n.setContacts(fakeContacts{
		alice:    {Found: true, FullName: "Alice Saved"},
		aliceLID: {Found: true, FullName: "Alice Saved"},
		bob:      {Found: true, FullName: "Bob Saved"},
	})

	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: alice.String(),
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Title:     "Alice Push",
		Aliases:   []string{aliceLID.String()},
	}); err != nil {
		t.Fatalf("seed alice: %v", err)
	}
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: bob.String(),
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Title:     "Bob Push",
	}); err != nil {
		t.Fatalf("seed bob: %v", err)
	}
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: group.String(),
		Kind:      connectorv1.ChatKind_CHAT_KIND_GROUP,
		Title:     "Team",
	}); err != nil {
		t.Fatalf("seed group: %v", err)
	}

	directChats, err := st.ListDirectChats(ctx)
	if err != nil {
		t.Fatalf("ListDirectChats: %v", err)
	}
	if len(directChats) != 2 {
		t.Fatalf("direct chats = %v", directChats)
	}

	updated, err := n.retitleDirectChats(ctx)
	if err != nil {
		t.Fatalf("retitleDirectChats: %v", err)
	}
	if updated != 2 {
		t.Fatalf("updated = %d, want 2", updated)
	}
	if got := readTitle(t, st, wastore.ChatID(readAccount, alice.String())); got != "Alice Saved" {
		t.Fatalf("alice title = %q", got)
	}
	if got := readTitle(t, st, wastore.ChatID(readAccount, bob.String())); got != "Bob Saved" {
		t.Fatalf("bob title = %q", got)
	}
	if got := readTitle(t, st, wastore.ChatID(readAccount, group.String())); got != "Team" {
		t.Fatalf("group title = %q", got)
	}

	updated, err = n.retitleDirectChats(ctx)
	if err != nil {
		t.Fatalf("retitleDirectChats second run: %v", err)
	}
	if updated != 0 {
		t.Fatalf("second run updated = %d, want 0", updated)
	}
}

func TestContactUpdateRetitlesLIDDirectChat(t *testing.T) {
	st, n := setupReadSync(t)
	ctx := context.Background()
	phone := testJID(t, "393331234567@s.whatsapp.net")
	lid := testJID(t, "123456789@lid")
	n.setLIDResolver(fakeLIDs{lid.String(): phone})
	n.setWebParser(func(types.JID, *waWeb.WebMessageInfo) (*events.Message, error) { return nil, nil })

	incoming := liveMessage(t, phone, phone, "I1", readBase, false, textMessage("hi"))
	incoming.Info.PushName = "Alice Push"
	if err := n.handleMessage(ctx, incoming); err != nil {
		t.Fatalf("handleMessage: %v", err)
	}
	chatID := wastore.ChatID(readAccount, phone.String())
	if got := readTitle(t, st, chatID); got != "Alice Push" {
		t.Fatalf("initial title = %q", got)
	}

	// The app state contact event can arrive keyed by the LID only.
	n.setContacts(fakeContacts{lid: {Found: true, FullName: "Alice Saved"}})
	if err := n.handleContact(ctx, lid, types.EmptyJID); err != nil {
		t.Fatalf("handleContact: %v", err)
	}
	if got := readTitle(t, st, chatID); got != "Alice Saved" {
		t.Fatalf("updated title = %q, want saved contact name", got)
	}
}
