package whatsapp_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

const (
	serviceAccount = "wa:svc"
	serviceAlice   = "393331234567@s.whatsapp.net"
	serviceGroup   = "120363000000000000@g.us"
	serviceChannel = "120363000000000001@newsletter"
	serviceBob     = "393339999999@s.whatsapp.net"
)

var serviceBase = time.Date(2026, time.November, 30, 9, 0, 0, 0, time.UTC)

type readCall struct {
	Chat   types.JID
	Sender types.JID
	IDs    []types.MessageID
	When   time.Time
}

type fakePlatform struct {
	store       *wastore.Store
	status      connectorv1.AccountStatus
	canSend     bool
	displayName string
	ownJID      types.JID
	sendResult  whatsmeow.SendResponse
	sendErr     error
	sent        []*waE2E.Message
	readCalls   []readCall
	groupInfo   *types.GroupInfo
	contacts    map[types.JID]types.ContactInfo
	upload      whatsmeow.UploadResponse
	uploadErr   error
	download    []byte
	downloadErr error
}

func (f *fakePlatform) SendMessage(_ context.Context, _ types.JID, message *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if f.sendErr != nil {
		return whatsmeow.SendResponse{}, f.sendErr
	}
	f.sent = append(f.sent, message)
	return f.sendResult, nil
}

func (f *fakePlatform) MarkRead(_ context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID) error {
	f.readCalls = append(f.readCalls, readCall{Chat: chat, Sender: sender, IDs: ids, When: timestamp})
	return nil
}

func (f *fakePlatform) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	if f.groupInfo != nil {
		return f.groupInfo, nil
	}
	return &types.GroupInfo{}, nil
}

func (f *fakePlatform) ContactInfo(_ context.Context, jid types.JID) (types.ContactInfo, error) {
	return types.ContactInfo{Found: true, FullName: jid.User}, nil
}

func (f *fakePlatform) AllContacts(context.Context) (map[types.JID]types.ContactInfo, error) {
	return f.contacts, nil
}

func (f *fakePlatform) DownloadAny(context.Context, *waE2E.Message) ([]byte, error) {
	return f.download, f.downloadErr
}

func (f *fakePlatform) Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return f.upload, f.uploadErr
}

func (f *fakePlatform) OwnJID() types.JID                 { return f.ownJID }
func (f *fakePlatform) CanSend() bool                     { return f.canSend }
func (f *fakePlatform) Status() connectorv1.AccountStatus { return f.status }
func (f *fakePlatform) DisplayName() string               { return f.displayName }
func (f *fakePlatform) Store() *wastore.Store             { return f.store }
func (f *fakePlatform) Logger() *slog.Logger              { return logSink() }

func logSink() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func setupService(t *testing.T) (*wastore.Store, *fakePlatform, *whatsapp.Service) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run WhatsApp service integration tests")
	}
	dbtest.Lock(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	logger := logSink()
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
	st := wastore.New(pool, serviceAccount)
	if err := st.EnsureAccount(ctx); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	ownJID, err := types.ParseJID("393330000000@s.whatsapp.net")
	if err != nil {
		t.Fatalf("parse own jid: %v", err)
	}
	fake := &fakePlatform{
		store:       st,
		status:      connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
		canSend:     true,
		displayName: "Test Account",
		ownJID:      ownJID,
		sendResult:  whatsmeow.SendResponse{ID: "OUT1", Timestamp: serviceBase.Add(time.Hour)},
	}
	service := whatsapp.NewService(serviceAccount, nil, fake, logger)
	return st, fake, service
}

func seedChat(t *testing.T, st *wastore.Store, nativeJID string, kind connectorv1.ChatKind, title string, unread int32) string {
	t.Helper()
	chatID := serviceAccount + ":" + nativeJID
	if _, err := st.IngestMessage(context.Background(), wastore.MessageRecord{
		Chat: wastore.ChatSeed{
			NativeJID:   nativeJID,
			Kind:        kind,
			Title:       title,
			UnreadDelta: unread,
		},
		NativeID:  "SEED",
		SenderID:  serviceAccount + ":" + nativeJID,
		Timestamp: serviceBase,
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "seed",
	}); err != nil {
		t.Fatalf("seed chat: %v", err)
	}
	return chatID
}

func TestDescribe(t *testing.T) {
	_, fake, service := setupService(t)
	response, err := service.Describe(context.Background(), &connectorv1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	account := response.GetAccount()
	if account.GetAccountId() != serviceAccount || account.GetConnector() != "whatsapp" ||
		account.GetStatus() != connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
		t.Fatalf("account = %+v", account)
	}
	if !account.GetCapabilities().GetHistoryFetch() || !account.GetCapabilities().GetReadReceipts() {
		t.Fatalf("capabilities = %+v", account.GetCapabilities())
	}
	if account.GetDisplayName() != fake.displayName {
		t.Fatalf("display name = %q", account.GetDisplayName())
	}
}

func TestReads(t *testing.T) {
	st, _, service := setupService(t)
	ctx := context.Background()
	chatID := seedChat(t, st, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 1)

	chats, err := service.ListChats(ctx, &connectorv1.ListChatsRequest{AccountId: serviceAccount})
	if err != nil || len(chats.GetChats()) != 1 || chats.GetChats()[0].GetTitle() != "Alice" {
		t.Fatalf("ListChats = %+v, %v", chats, err)
	}
	if _, err := service.ListChats(ctx, &connectorv1.ListChatsRequest{AccountId: "tg:other"}); status.Code(err) != codes.NotFound {
		t.Fatalf("ListChats wrong account = %v", err)
	}

	details, err := service.GetChat(ctx, &connectorv1.GetChatRequest{ChatId: chatID})
	if err != nil || details.GetDetails().GetChat().GetTitle() != "Alice" {
		t.Fatalf("GetChat = %+v, %v", details, err)
	}
	participants := details.GetDetails().GetParticipants()
	if len(participants) != 2 {
		t.Fatalf("participants = %+v", participants)
	}
	if _, err := service.GetChat(ctx, &connectorv1.GetChatRequest{ChatId: serviceAccount + ":missing@s.whatsapp.net"}); status.Code(err) != codes.NotFound {
		t.Fatalf("GetChat missing = %v", err)
	}

	stream := &fakeHistoryStream{}
	if err := service.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: chatID}, stream); err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(stream.messages) != 1 || stream.messages[0].GetText() != "seed" {
		t.Fatalf("history = %+v", stream.messages)
	}
	if err := service.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: serviceAccount + ":missing@s.whatsapp.net"}, stream); status.Code(err) != codes.NotFound {
		t.Fatalf("FetchHistory missing = %v", err)
	}

}

type fakeHistoryStream struct {
	connectorv1.ConnectorService_FetchHistoryServer
	messages []*connectorv1.Message
}

func (s *fakeHistoryStream) Send(response *connectorv1.FetchHistoryResponse) error {
	s.messages = append(s.messages, response.GetMessage())
	return nil
}

func (s *fakeHistoryStream) Context() context.Context { return context.Background() }

func TestSendTextAndIdempotency(t *testing.T) {
	_, fake, service := setupService(t)
	ctx := context.Background()
	chatID := seedChat(t, fake.store, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0)

	response, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         chatID,
		IdempotencyKey: "key-1",
		Content: &connectorv1.SendRequest_Text{
			Text: &connectorv1.TextContent{
				Body:       "hello",
				Formatting: connectorv1.Formatting_FORMATTING_UNSPECIFIED,
			},
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if response.GetResult().GetMessageId() != chatID+"#OUT1" || response.GetResult().GetNativeId() != "OUT1" {
		t.Fatalf("result = %+v", response.GetResult())
	}
	if len(fake.sent) != 1 || fake.sent[0].GetConversation() != "hello" {
		t.Fatalf("sent = %+v", fake.sent)
	}

	replay, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         chatID,
		IdempotencyKey: "key-1",
		Content:        &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "hello"}},
	})
	if err != nil {
		t.Fatalf("replay Send: %v", err)
	}
	if len(fake.sent) != 1 {
		t.Fatalf("replay sent %d messages", len(fake.sent))
	}
	if replay.GetResult().GetMessageId() != response.GetResult().GetMessageId() {
		t.Fatalf("replay result = %+v", replay.GetResult())
	}

	messages, _, err := fake.store.ListMessages(ctx, wastore.ListMessagesOptions{ChatID: chatID})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	found := false
	for _, message := range messages {
		if message.GetId() == chatID+"#OUT1" {
			found = true
			if message.GetDirection() != connectorv1.Direction_DIRECTION_OUTGOING || message.GetText() != "hello" {
				t.Fatalf("mirrored message = %+v", message)
			}
		}
	}
	if !found {
		t.Fatalf("sent message not mirrored: %+v", messages)
	}
}

func TestSendFormattingReplyAndMentions(t *testing.T) {
	st, fake, service := setupService(t)
	ctx := context.Background()

	directID := seedChat(t, st, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0)
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         directID,
		IdempotencyKey: "md",
		Content: &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{
			Body:       "**bold**",
			Formatting: connectorv1.Formatting_FORMATTING_MARKDOWN,
		}},
	}); err != nil {
		t.Fatalf("Send markdown: %v", err)
	}
	if fake.sent[0].GetConversation() != "*bold*" {
		t.Fatalf("markdown body = %q", fake.sent[0].GetConversation())
	}

	mentionJID := serviceAccount + ":" + serviceBob
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         directID,
		IdempotencyKey: "mention",
		Content: &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{
			Body:       "hi @393339999999",
			MentionIds: []string{mentionJID},
		}},
	}); err != nil {
		t.Fatalf("Send mention: %v", err)
	}
	extended := fake.sent[1].GetExtendedTextMessage()
	if extended == nil || len(extended.GetContextInfo().GetMentionedJID()) != 1 {
		t.Fatalf("mention message = %+v", fake.sent[1])
	}

	groupID := seedChat(t, st, serviceGroup, connectorv1.ChatKind_CHAT_KIND_GROUP, "Team", 0)
	if _, err := st.IngestMessage(ctx, wastore.MessageRecord{
		Chat:      wastore.ChatSeed{NativeJID: serviceGroup, Kind: connectorv1.ChatKind_CHAT_KIND_GROUP},
		NativeID:  "TGT",
		SenderID:  serviceAccount + ":" + serviceAlice,
		Timestamp: serviceBase.Add(time.Minute),
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "target",
	}); err != nil {
		t.Fatalf("ingest reply target: %v", err)
	}
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         groupID,
		IdempotencyKey: "reply",
		ReplyToId:      groupID + "#TGT",
		Content:        &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "reply"}},
	}); err != nil {
		t.Fatalf("Send reply: %v", err)
	}
	reply := fake.sent[2].GetExtendedTextMessage()
	if reply == nil || reply.GetContextInfo().GetStanzaID() != "TGT" {
		t.Fatalf("reply message = %+v", fake.sent[2])
	}
	if reply.GetContextInfo().GetParticipant() != serviceAlice {
		t.Fatalf("reply participant = %q", reply.GetContextInfo().GetParticipant())
	}
}

func TestSendDenials(t *testing.T) {
	st, fake, service := setupService(t)
	ctx := context.Background()
	directID := seedChat(t, st, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0)
	channelID := seedChat(t, st, serviceChannel, connectorv1.ChatKind_CHAT_KIND_CHANNEL, "News", 0)

	textContent := &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "hello"}}
	send := func(chatID, key string) error {
		_, err := service.Send(ctx, &connectorv1.SendRequest{
			AccountId:      serviceAccount,
			ChatId:         chatID,
			IdempotencyKey: key,
			Content:        textContent,
		})
		return err
	}

	if err := send(serviceAccount+":393338888888@s.whatsapp.net", "unknown"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unknown chat error = %v", err)
	}
	if err := send(channelID, "channel"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("channel error = %v", err)
	}
	if err := send(directID, ""); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing idempotency key error = %v", err)
	}
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         directID,
		IdempotencyKey: "media",
		Content:        &connectorv1.SendRequest_Media{Media: &connectorv1.MediaContent{Data: []byte("x")}},
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("media error = %v", err)
	}
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         directID,
		IdempotencyKey: "empty",
		Content:        &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "  "}},
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty text error = %v", err)
	}
	if len(fake.sent) != 0 {
		t.Fatalf("denied sends reached the platform: %d", len(fake.sent))
	}

	fake.status = connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED
	if err := send(directID, "banned"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("banned error = %v", err)
	}
	fake.status = connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT
	if err := send(directID, "logged-out"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("logged out error = %v", err)
	}
	fake.status = connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED
	fake.canSend = false
	if err := send(directID, "offline"); status.Code(err) != codes.Unavailable {
		t.Fatalf("offline error = %v", err)
	}
}

func TestSendAllowlist(t *testing.T) {
	st, fake, _ := setupService(t)
	ctx := context.Background()
	allowedID := seedChat(t, st, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0)
	deniedID := seedChat(t, st, serviceBob, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Bob", 0)
	service := whatsapp.NewService(serviceAccount, []string{allowedID}, fake, logSink())

	content := &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "hello"}}
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId: serviceAccount, ChatId: allowedID, IdempotencyKey: "allowed", Content: content,
	}); err != nil {
		t.Fatalf("allowed send: %v", err)
	}
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId: serviceAccount, ChatId: deniedID, IdempotencyKey: "denied", Content: content,
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("denied send error = %v", err)
	}
	if len(fake.sent) != 1 {
		t.Fatalf("sent = %d", len(fake.sent))
	}
}

func TestMarkRead(t *testing.T) {
	st, fake, service := setupService(t)
	ctx := context.Background()
	groupID := serviceAccount + ":" + serviceGroup
	if _, err := st.EnsureChat(ctx, wastore.ChatSeed{
		NativeJID: serviceGroup,
		Kind:      connectorv1.ChatKind_CHAT_KIND_GROUP,
		Title:     "Team",
	}); err != nil {
		t.Fatalf("EnsureChat: %v", err)
	}

	if _, err := st.IngestMessage(ctx, wastore.MessageRecord{
		Chat:      wastore.ChatSeed{NativeJID: serviceGroup, Kind: connectorv1.ChatKind_CHAT_KIND_GROUP, UnreadDelta: 1},
		NativeID:  "M1",
		SenderID:  serviceAccount + ":" + serviceAlice,
		Timestamp: serviceBase.Add(time.Minute),
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "one",
	}); err != nil {
		t.Fatalf("ingest M1: %v", err)
	}
	if _, err := st.IngestMessage(ctx, wastore.MessageRecord{
		Chat:      wastore.ChatSeed{NativeJID: serviceGroup, Kind: connectorv1.ChatKind_CHAT_KIND_GROUP, UnreadDelta: 1},
		NativeID:  "M2",
		SenderID:  serviceAccount + ":" + serviceBob,
		Timestamp: serviceBase.Add(2 * time.Minute),
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "two",
	}); err != nil {
		t.Fatalf("ingest M2: %v", err)
	}

	response, err := service.MarkRead(ctx, &connectorv1.MarkReadRequest{ChatId: groupID})
	if err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if response.GetAck() == nil {
		t.Fatal("MarkRead returned no ack")
	}
	if len(fake.readCalls) != 2 {
		t.Fatalf("read calls = %+v", fake.readCalls)
	}
	senders := map[string]bool{}
	for _, call := range fake.readCalls {
		senders[call.Sender.String()] = true
		if len(call.IDs) != 1 {
			t.Fatalf("read call ids = %v", call.IDs)
		}
	}
	if !senders[serviceAlice] || !senders[serviceBob] {
		t.Fatalf("read senders = %v", senders)
	}
	chat, _, err := st.GetChat(ctx, groupID)
	if err != nil || chat.GetUnread() != 0 {
		t.Fatalf("unread after mark read = %d, %v", chat.GetUnread(), err)
	}
}

func TestDownloadMediaRequiresMediaRef(t *testing.T) {
	// DownloadMedia validates the media ref before touching the store, so this
	// contract test intentionally avoids the Postgres-backed setup.
	service := whatsapp.NewService(serviceAccount, nil, &fakePlatform{}, logSink())
	cases := map[string]*connectorv1.DownloadMediaRequest{
		"nil request":     nil,
		"empty request":   {},
		"empty media ref": {MediaRef: &connectorv1.MediaRef{}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			err := service.DownloadMedia(req, &fakeMediaStream{})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("DownloadMedia error = %v, want InvalidArgument", err)
			}
		})
	}
}

type fakeMediaStream struct {
	connectorv1.ConnectorService_DownloadMediaServer
}

func (s *fakeMediaStream) Send(*connectorv1.DownloadMediaResponse) error { return nil }
func (s *fakeMediaStream) Context() context.Context                      { return context.Background() }

func TestStreamAndAckEvents(t *testing.T) {
	st, _, service := setupService(t)
	ctx := context.Background()
	if _, err := st.IngestMessage(ctx, wastore.MessageRecord{
		Chat:      wastore.ChatSeed{NativeJID: serviceAlice, Kind: connectorv1.ChatKind_CHAT_KIND_DIRECT, Title: "Alice"},
		NativeID:  "M1",
		Timestamp: serviceBase,
		Direction: connectorv1.Direction_DIRECTION_INCOMING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      "one",
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := &fakeEventStream{ctx: streamCtx, cancel: cancel}
	if err := service.StreamEvents(&connectorv1.StreamEventsRequest{FromSeq: 1, MaxBatch: 10}, stream); err != nil {
		t.Fatalf("StreamEvents: %v", err)
	}
	if len(stream.events) == 0 {
		t.Fatal("StreamEvents returned no events")
	}
	last := stream.events[len(stream.events)-1].GetSeq()
	if _, err := service.AckEvents(ctx, &connectorv1.AckEventsRequest{UpToSeq: last}); err != nil {
		t.Fatalf("AckEvents: %v", err)
	}
	acked, err := st.Outbox().AckedSeq(ctx)
	if err != nil || acked != last {
		t.Fatalf("AckedSeq = %d, %v", acked, err)
	}
}

type fakeEventStream struct {
	connectorv1.ConnectorService_StreamEventsServer
	ctx    context.Context
	cancel context.CancelFunc
	events []*connectorv1.Event
}

func (s *fakeEventStream) Send(response *connectorv1.StreamEventsResponse) error {
	s.events = append(s.events, response.GetEvent())
	if len(s.events) >= 2 {
		s.cancel()
	}
	return nil
}

func (s *fakeEventStream) Context() context.Context { return s.ctx }

func TestServiceSendMediaAndDownload(t *testing.T) {
	st, fake, service := setupService(t)
	ctx := context.Background()
	chatID := seedChat(t, st, serviceAlice, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0)
	fake.upload = whatsmeow.UploadResponse{
		URL:           "https://media.example/one",
		DirectPath:    "/direct/one",
		MediaKey:      []byte("media-key"),
		FileEncSHA256: []byte("enc-sha"),
		FileSHA256:    []byte("sha"),
		FileLength:    4,
	}
	response, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         chatID,
		IdempotencyKey: "media-1",
		Content: &connectorv1.SendRequest_Media{Media: &connectorv1.MediaContent{
			Kind:     connectorv1.MessageKind_MESSAGE_KIND_IMAGE,
			Data:     []byte("image"),
			MimeType: "image/jpeg",
			Caption:  "caption",
		}},
	})
	if err != nil {
		t.Fatalf("Send media: %v", err)
	}
	if len(fake.sent) != 1 || fake.sent[0].GetImageMessage() == nil || fake.sent[0].GetImageMessage().GetCaption() != "caption" {
		t.Fatalf("sent media = %+v", fake.sent)
	}
	messageID := response.GetResult().GetMessageId()

	// A retry with the same key must not upload or send again.
	if _, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      serviceAccount,
		ChatId:         chatID,
		IdempotencyKey: "media-1",
		Content: &connectorv1.SendRequest_Media{Media: &connectorv1.MediaContent{
			Kind: connectorv1.MessageKind_MESSAGE_KIND_IMAGE, Data: []byte("image"), MimeType: "image/jpeg",
		}},
	}); err != nil {
		t.Fatalf("idempotent Send: %v", err)
	}
	if len(fake.sent) != 1 {
		t.Fatalf("media was sent twice: %d", len(fake.sent))
	}

	fake.download = []byte("downloaded media")
	stream := &fakeDownloadStream{ctx: ctx}
	if err := service.DownloadMedia(&connectorv1.DownloadMediaRequest{MediaRef: &connectorv1.MediaRef{
		MediaId:   messageID + "#media",
		ChatId:    chatID,
		MessageId: messageID,
		MimeType:  "image/jpeg",
	}}, stream); err != nil {
		t.Fatalf("DownloadMedia: %v", err)
	}
	if len(stream.chunks) == 0 || string(stream.chunks[0].GetData()) != "downloaded media" {
		t.Fatalf("download chunks = %+v", stream.chunks)
	}
	if stream.chunks[0].GetMimeType() != "image/jpeg" {
		t.Fatalf("download metadata = %+v", stream.chunks[0])
	}
}

func TestServiceListContacts(t *testing.T) {
	_, fake, service := setupService(t)
	alice, _ := types.ParseJID("393331234567@s.whatsapp.net")
	bob, _ := types.ParseJID("393339876543@s.whatsapp.net")
	fake.contacts = map[types.JID]types.ContactInfo{
		alice: {Found: true, FullName: "Alice Rossi"},
		bob:   {Found: true, PushName: "Bob"},
	}
	response, err := service.ListContacts(context.Background(), &connectorv1.ListContactsRequest{AccountId: serviceAccount, PageSize: 1})
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	if len(response.GetContacts()) != 1 || response.GetNextPageToken() == "" {
		t.Fatalf("first page = %+v", response)
	}
	second, err := service.ListContacts(context.Background(), &connectorv1.ListContactsRequest{
		AccountId: serviceAccount, PageSize: 1, PageToken: response.GetNextPageToken(),
	})
	if err != nil || len(second.GetContacts()) != 1 {
		t.Fatalf("second page = %+v, %v", second, err)
	}
}

type fakeDownloadStream struct {
	grpc.ServerStream
	ctx    context.Context
	chunks []*connectorv1.DownloadMediaResponse
}

func (s *fakeDownloadStream) Context() context.Context { return s.ctx }

func (s *fakeDownloadStream) Send(response *connectorv1.DownloadMediaResponse) error {
	s.chunks = append(s.chunks, response)
	return nil
}
