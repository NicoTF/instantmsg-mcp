package telegram

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/message/unpack"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	"github.com/NicoTF/instantmsg-mcp/internal/observability"
)

const (
	defaultPageSize   = 50
	maxPageSize       = 100
	defaultEventBatch = 100
	maxEventBatch     = 1000
	idempotencyTTL    = 24 * time.Hour
)

// Service implements the connector gRPC contract for one Telegram account.
type Service struct {
	connectorv1.UnimplementedConnectorServiceServer

	accountID string
	mode      string
	// allowlist restricts outbound chats. An empty allowlist means no
	// restriction: any chat of the account can receive messages.
	allowlist map[string]struct{}
	runtime   *Runtime
	logger    *slog.Logger
	metrics   *observability.Metrics
	now       func() time.Time
}

// NewService builds the connector service. An empty allowlist permits sending
// to any chat; a non-empty one restricts recipients to the listed ids.
func NewService(accountID, mode string, allowlist []string, runtime *Runtime, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	allowed := make(map[string]struct{}, len(allowlist))
	for _, chatID := range allowlist {
		allowed[chatID] = struct{}{}
	}
	return &Service{
		accountID: accountID,
		mode:      mode,
		allowlist: allowed,
		runtime:   runtime,
		logger:    logger,
		now:       time.Now,
	}
}

// WithMetrics attaches process metrics. It returns the same service so it can
// be chained after NewService.
func (s *Service) WithMetrics(metrics *observability.Metrics) *Service {
	s.metrics = metrics
	return s
}

// Describe implements ConnectorService.
func (s *Service) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	maxUpload := uint32(2000)
	if s.mode == "bot" {
		maxUpload = 50
	}
	capabilities := &connectorv1.Capabilities{
		HistoryFetch: s.mode == "user",
		ReadReceipts: true,
		MaxUploadMb:  maxUpload,
		Formatting:   []connectorv1.Formatting{connectorv1.Formatting_FORMATTING_MARKDOWN},
	}
	return &connectorv1.DescribeResponse{Account: &connectorv1.AccountInfo{
		AccountId:    s.accountID,
		Connector:    "telegram",
		DisplayName:  s.runtime.DisplayName(),
		Status:       s.runtime.Status(),
		Capabilities: capabilities,
	}}, nil
}

// ListChats implements ConnectorService using messages.getDialogs.
func (s *Service) ListChats(ctx context.Context, req *connectorv1.ListChatsRequest) (*connectorv1.ListChatsResponse, error) {
	if err := s.checkAccount(req.GetAccountId()); err != nil {
		return nil, err
	}
	pageSize := normalizePageSize(req.GetPageSize())
	token, err := decodeDialogPageToken(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	request := &tg.MessagesGetDialogsRequest{
		Limit:      pageSize,
		OffsetDate: token.OffsetDate,
		OffsetID:   token.OffsetID,
		OffsetPeer: dialogOffsetPeer(token),
	}
	response, err := s.runtime.API().MessagesGetDialogs(ctx, request)
	if err != nil {
		return nil, s.rpcError(err)
	}
	data := unwrapDialogs(response)
	if len(data.dialogs) == 0 {
		return &connectorv1.ListChatsResponse{}, nil
	}

	users := indexUsers(data.users)
	chats := indexChats(data.chats)
	messages := indexMessageDates(data.messages)
	chatsOut := make([]*connectorv1.Chat, 0, len(data.dialogs))
	for _, dialog := range data.dialogs {
		chat, ok := s.chatFromDialog(dialog, users, chats, messages)
		if !ok {
			continue
		}
		if !matchesChatFilters(chat, req.GetQuery(), req.GetKind(), req.GetUnreadOnly()) {
			continue
		}
		chatsOut = append(chatsOut, chat)
	}

	nextToken := ""
	if len(data.dialogs) >= pageSize {
		last := data.dialogs[len(data.dialogs)-1]
		if encoded, err := encodeDialogPageToken(dialogPageTokenFrom(last, users, chats, messages)); err == nil {
			nextToken = encoded
		}
	}
	return &connectorv1.ListChatsResponse{Chats: chatsOut, NextPageToken: nextToken}, nil
}

// GetChat implements ConnectorService.
func (s *Service) GetChat(ctx context.Context, req *connectorv1.GetChatRequest) (*connectorv1.GetChatResponse, error) {
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	peer, err := s.resolvePeer(ctx, chatRef)
	if err != nil {
		return nil, err
	}
	details := &connectorv1.ChatDetails{Chat: s.chatFromPeer(peer)}
	details.Participants = s.participants(ctx, peer)
	return &connectorv1.GetChatResponse{Details: details}, nil
}

// FetchHistory implements ConnectorService.
func (s *Service) FetchHistory(req *connectorv1.FetchHistoryRequest, stream connectorv1.ConnectorService_FetchHistoryServer) error {
	if s.mode != "user" {
		return capabilityUnsupported("history_fetch is not available for bot accounts")
	}
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return invalidArgument(err.Error())
	}
	peer, err := s.resolvePeer(stream.Context(), chatRef)
	if err != nil {
		return err
	}
	if err := s.fetchHistory(stream.Context(), peer, req, stream); err != nil {
		return err
	}
	return nil
}

func (s *Service) fetchHistory(ctx context.Context, peer peers.Peer, req *connectorv1.FetchHistoryRequest, stream connectorv1.ConnectorService_FetchHistoryServer) error {
	pageSize := normalizePageSize(req.GetPageSize())
	offsetID, err := parseHistoryPageToken(req.GetPageToken())
	if err != nil {
		return err
	}
	var before, after time.Time
	if req.GetBefore() != nil && req.GetBefore().IsValid() {
		before = req.GetBefore().AsTime()
	}
	if req.GetAfter() != nil && req.GetAfter().IsValid() {
		after = req.GetAfter().AsTime()
	}

	collected := make([]*connectorv1.Message, 0, pageSize)
	lastRawID := 0
	for attempt := 0; attempt < 10 && len(collected) < pageSize; attempt++ {
		limit := pageSize - len(collected)
		if limit <= 0 {
			break
		}
		response, err := s.runtime.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     peer.InputPeer(),
			OffsetID: offsetID,
			Limit:    limit,
		})
		if err != nil {
			return s.rpcError(err)
		}
		rawMessages := unwrapMessages(response)
		for _, raw := range rawMessages {
			if raw == nil {
				continue
			}
			lastRawID = raw.GetID()
			message, err := s.runtime.normalizer.normalizeMessage(raw)
			if err != nil || message == nil {
				continue
			}
			ts := message.GetTimestamp().AsTime()
			if !before.IsZero() && !ts.Before(before) {
				continue
			}
			if !after.IsZero() && !ts.After(after) {
				continue
			}
			collected = append(collected, message)
			if len(collected) == pageSize {
				break
			}
		}
		if len(rawMessages) < limit || lastRawID == 0 || lastRawID == offsetID {
			break
		}
		offsetID = lastRawID
	}

	nextOffsetID := 0
	if len(collected) == pageSize {
		nextOffsetID = platformMessageID(collected[len(collected)-1].GetId())
	}
	for i, message := range collected {
		response := &connectorv1.FetchHistoryResponse{Message: message}
		if i == len(collected)-1 && nextOffsetID > 0 {
			response.NextPageToken = encodeHistoryPageToken(nextOffsetID)
		}
		if err := stream.Send(response); err != nil {
			return err
		}
	}
	return nil
}

// Send implements ConnectorService.
func (s *Service) Send(ctx context.Context, req *connectorv1.SendRequest) (*connectorv1.SendResponse, error) {
	if err := s.checkAccount(req.GetAccountId()); err != nil {
		return nil, err
	}
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	if !s.isAllowed(chatRef.String()) {
		return nil, permissionDenied("recipient is not in the send allowlist")
	}
	if req.GetText() == nil && req.GetMedia() == nil {
		return nil, capabilityUnsupported("text or media content is required")
	}
	if strings.TrimSpace(req.GetIdempotencyKey()) == "" {
		return nil, invalidArgument("idempotency_key is required")
	}
	if len(req.GetIdempotencyKey()) > 128 {
		return nil, invalidArgument("idempotency_key is too long")
	}

	record, found, err := s.runtime.Idempotency().Lookup(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, statusInternal(err)
	}
	if found {
		return &connectorv1.SendResponse{Result: &connectorv1.SendResult{
			MessageId: record.MessageID,
			NativeId:  record.NativeID,
			Timestamp: timestamppb.New(record.SentAt),
		}}, nil
	}

	peer, err := s.resolvePeer(ctx, chatRef)
	if err != nil {
		return nil, err
	}
	replyID := 0
	if req.GetReplyToId() != "" {
		replyID, err = ParseMessageID(chatRef, req.GetReplyToId())
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
	}
	if req.GetMedia() != nil {
		return s.sendMediaMessage(ctx, req, chatRef, peer, replyID)
	}
	text, entities, err := formatOutgoing(ctx, s.runtime.Peers(), req.GetText().GetBody(), req.GetText().GetFormatting(), req.GetText().GetMentionIds())
	if err != nil {
		return nil, err
	}

	sendRequest := &tg.MessagesSendMessageRequest{
		Peer:     peer.InputPeer(),
		Message:  text,
		RandomID: randomInt64(),
	}
	if len(entities) > 0 {
		sendRequest.SetEntities(entities)
	}
	if replyID > 0 {
		sendRequest.ReplyTo = &tg.InputReplyToMessage{ReplyToMsgID: replyID}
	}

	updates, sendErr := s.runtime.API().MessagesSendMessage(ctx, sendRequest)
	if sendErr != nil {
		return nil, s.rpcError(sendErr)
	}
	nativeID, err := unpack.MessageID(updates, nil)
	if err != nil {
		return nil, status.Error(codes.Internal, "could not decode telegram send result")
	}
	sent, err := unpack.Message(updates, nil)
	if err != nil || sent == nil {
		return nil, status.Error(codes.Internal, "could not decode telegram send result")
	}
	sent.Out = true
	_ = s.runtime.normalizer.newMessage(ctx, sent)
	result := &connectorv1.SendResult{
		MessageId: MessageID(chatRef, nativeID),
		NativeId:  fmt.Sprintf("%d", nativeID),
		Timestamp: timestamppb.New(time.Unix(int64(sent.Date), 0).UTC()),
	}
	if err := s.runtime.Idempotency().Store(ctx, req.GetIdempotencyKey(), persistence.SendRecord{
		MessageID: result.GetMessageId(),
		NativeID:  result.GetNativeId(),
		SentAt:    result.GetTimestamp().AsTime(),
	}, idempotencyTTL); err != nil {
		s.logger.Error("store telegram send result", "error", err)
	}
	return &connectorv1.SendResponse{Result: result}, nil
}

// MarkRead implements ConnectorService.
func (s *Service) MarkRead(ctx context.Context, req *connectorv1.MarkReadRequest) (*connectorv1.MarkReadResponse, error) {
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	peer, err := s.resolvePeer(ctx, chatRef)
	if err != nil {
		return nil, err
	}
	upTo := 0
	if req.GetUpToMessageId() != "" {
		upTo, err = ParseMessageID(chatRef, req.GetUpToMessageId())
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
	}
	switch channel := peer.(type) {
	case peers.Channel:
		if _, err := s.runtime.API().ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{
			Channel: channel.InputChannel(),
			MaxID:   upTo,
		}); err != nil {
			return nil, s.rpcError(err)
		}
	default:
		if _, err := s.runtime.API().MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{
			Peer:  peer.InputPeer(),
			MaxID: upTo,
		}); err != nil {
			return nil, s.rpcError(err)
		}
	}
	return &connectorv1.MarkReadResponse{Ack: &connectorv1.Ack{AcknowledgedAt: timestamppb.New(s.now().UTC())}}, nil
}

// StreamEvents implements ConnectorService.
func (s *Service) StreamEvents(req *connectorv1.StreamEventsRequest, stream connectorv1.ConnectorService_StreamEventsServer) error {
	maxBatch := int(req.GetMaxBatch())
	if maxBatch <= 0 {
		maxBatch = defaultEventBatch
	}
	if maxBatch > maxEventBatch {
		maxBatch = maxEventBatch
	}
	return s.runtime.Outbox().Stream(stream.Context(), req.GetFromSeq(), maxBatch, func(event *connectorv1.Event) error {
		return stream.Send(&connectorv1.StreamEventsResponse{Event: event})
	})
}

// AckEvents implements ConnectorService.
func (s *Service) AckEvents(ctx context.Context, req *connectorv1.AckEventsRequest) (*connectorv1.AckEventsResponse, error) {
	if err := s.runtime.Outbox().Ack(ctx, req.GetUpToSeq()); err != nil {
		return nil, statusInternal(err)
	}
	return &connectorv1.AckEventsResponse{Ack: &connectorv1.Ack{AcknowledgedAt: timestamppb.New(s.now().UTC())}}, nil
}

func (s *Service) checkAccount(accountID string) error {
	if accountID != "" && accountID != s.accountID {
		return notFound("account not found")
	}
	return nil
}

func (s *Service) resolvePeer(ctx context.Context, chat ChatRef) (peers.Peer, error) {
	var (
		peer peers.Peer
		err  error
	)
	switch chat.Kind {
	case peerKindUser:
		peer, err = s.runtime.Peers().ResolveUserID(ctx, chat.ID)
	case peerKindChat:
		peer, err = s.runtime.Peers().ResolveChatID(ctx, chat.ID)
	case peerKindChannel:
		peer, err = s.runtime.Peers().ResolveChannelID(ctx, chat.ID)
	default:
		return nil, invalidArgument("unknown chat kind")
	}
	if err != nil {
		if tgerr.Is(err, "PEER_ID_INVALID", "CHANNEL_INVALID", "USER_ID_INVALID") {
			return nil, notFound("chat not found")
		}
		return nil, s.rpcError(err)
	}
	return peer, nil
}

func (s *Service) chatFromPeer(peer peers.Peer) *connectorv1.Chat {
	chat := &connectorv1.Chat{
		Id:        ContactID(s.accountID, peerKind(peer), peer.ID()),
		AccountId: s.accountID,
		Title:     peer.VisibleName(),
	}
	switch value := peer.(type) {
	case peers.User:
		chat.Kind = connectorv1.ChatKind_CHAT_KIND_DIRECT
	case peers.Chat:
		chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
	case peers.Channel:
		if value.Raw().Megagroup {
			chat.Kind = connectorv1.ChatKind_CHAT_KIND_GROUP
		} else {
			chat.Kind = connectorv1.ChatKind_CHAT_KIND_CHANNEL
		}
	}
	return chat
}

func peerKind(peer peers.Peer) PeerKind {
	switch peer.(type) {
	case peers.User:
		return peerKindUser
	case peers.Chat:
		return peerKindChat
	case peers.Channel:
		return peerKindChannel
	default:
		return peerKindUser
	}
}

func (s *Service) participants(ctx context.Context, peer peers.Peer) []*connectorv1.Contact {
	switch value := peer.(type) {
	case peers.User:
		contacts := make([]*connectorv1.Contact, 0, 2)
		if self := s.runtime.Self(); self != nil {
			contacts = append(contacts, contactFromUser(s.accountID, self))
		}
		contacts = append(contacts, contactFromUser(s.accountID, value.Raw()))
		return contacts
	case peers.Chat:
		response, err := s.runtime.API().MessagesGetFullChat(ctx, value.ID())
		if err != nil {
			s.logger.Debug("fetch telegram chat participants", "error", err)
			return nil
		}
		return contactsFromUsers(s.accountID, response.GetUsers())
	case peers.Channel:
		response, err := s.runtime.API().ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
			Channel: value.InputChannel(),
			Filter:  &tg.ChannelParticipantsRecent{},
			Offset:  0,
			Limit:   100,
		})
		if err != nil {
			s.logger.Debug("fetch telegram channel participants", "error", err)
			return nil
		}
		participants, ok := response.(*tg.ChannelsChannelParticipants)
		if !ok {
			return nil
		}
		return contactsFromUsers(s.accountID, participants.Users)
	default:
		return nil
	}
}

func contactFromUser(accountID string, user *tg.User) *connectorv1.Contact {
	if user == nil {
		return nil
	}
	return &connectorv1.Contact{
		Id:          ContactID(accountID, peerKindUser, user.ID),
		AccountId:   accountID,
		DisplayName: strings.TrimSpace(strings.Join([]string{user.FirstName, user.LastName}, " ")),
		Phone:       user.Phone,
		Username:    user.Username,
		IsSaved:     user.Contact,
	}
}

func contactsFromUsers(accountID string, users []tg.UserClass) []*connectorv1.Contact {
	contacts := make([]*connectorv1.Contact, 0, len(users))
	for _, raw := range users {
		user, ok := raw.AsNotEmpty()
		if !ok {
			continue
		}
		if contact := contactFromUser(accountID, user); contact != nil {
			contacts = append(contacts, contact)
		}
	}
	return contacts
}

func (s *Service) chatFromDialog(dialog tg.DialogClass, users map[int64]*tg.User, chats map[int64]tg.ChatClass, messages map[string]time.Time) (*connectorv1.Chat, bool) {
	value, ok := dialog.(*tg.Dialog)
	if !ok {
		return nil, false
	}
	chatRef, ok := chatRefFromPeer(s.accountID, value.Peer)
	if !ok {
		return nil, false
	}
	chat := &connectorv1.Chat{
		Id:        chatRef.String(),
		AccountId: s.accountID,
		Unread:    int32(value.UnreadCount), //nolint:gosec // Telegram counters are bounded
	}
	title, kind := dialogPeerDetails(value.Peer, users, chats)
	chat.Title = title
	chat.Kind = kind
	if last, ok := messages[dialogMessageKey(value.Peer, value.TopMessage)]; ok {
		chat.LastMessageAt = timestamppb.New(last)
	}
	if muteUntil, ok := value.NotifySettings.GetMuteUntil(); ok {
		chat.Muted = muteUntil > int(s.now().Unix())
	}
	return chat, true
}

func dialogPeerDetails(peer tg.PeerClass, users map[int64]*tg.User, chats map[int64]tg.ChatClass) (string, connectorv1.ChatKind) {
	switch value := peer.(type) {
	case *tg.PeerUser:
		if user, ok := users[value.UserID]; ok {
			return strings.TrimSpace(strings.Join([]string{user.FirstName, user.LastName}, " ")), connectorv1.ChatKind_CHAT_KIND_DIRECT
		}
		return "", connectorv1.ChatKind_CHAT_KIND_DIRECT
	case *tg.PeerChat:
		if chat, ok := chats[value.ChatID].(*tg.Chat); ok {
			return chat.Title, connectorv1.ChatKind_CHAT_KIND_GROUP
		}
		return "", connectorv1.ChatKind_CHAT_KIND_GROUP
	case *tg.PeerChannel:
		if channel, ok := chats[value.ChannelID].(*tg.Channel); ok {
			kind := connectorv1.ChatKind_CHAT_KIND_CHANNEL
			if channel.Megagroup {
				kind = connectorv1.ChatKind_CHAT_KIND_GROUP
			}
			return channel.Title, kind
		}
		return "", connectorv1.ChatKind_CHAT_KIND_CHANNEL
	default:
		return "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED
	}
}

func matchesChatFilters(chat *connectorv1.Chat, query string, kind connectorv1.ChatKind, unreadOnly bool) bool {
	if query != "" && !strings.Contains(strings.ToLower(chat.GetTitle()), strings.ToLower(query)) {
		return false
	}
	if kind != connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED && chat.GetKind() != kind {
		return false
	}
	// Muted chats still carry an unread counter from Telegram, but they are
	// excluded from the unread filter (and therefore from get_unread) because
	// the account silenced them.
	if unreadOnly && (chat.GetUnread() <= 0 || chat.GetMuted()) {
		return false
	}
	return true
}

func normalizePageSize(size int32) int {
	if size <= 0 {
		return defaultPageSize
	}
	if size > maxPageSize {
		return maxPageSize
	}
	return int(size)
}

type dialogsData struct {
	dialogs  []tg.DialogClass
	messages []tg.MessageClass
	chats    []tg.ChatClass
	users    []tg.UserClass
}

func unwrapDialogs(response tg.MessagesDialogsClass) dialogsData {
	switch value := response.(type) {
	case *tg.MessagesDialogs:
		return dialogsData{dialogs: value.Dialogs, messages: value.Messages, chats: value.Chats, users: value.Users}
	case *tg.MessagesDialogsSlice:
		return dialogsData{dialogs: value.Dialogs, messages: value.Messages, chats: value.Chats, users: value.Users}
	default:
		return dialogsData{}
	}
}

func unwrapMessages(response tg.MessagesMessagesClass) []tg.MessageClass {
	switch value := response.(type) {
	case *tg.MessagesMessages:
		return value.Messages
	case *tg.MessagesMessagesSlice:
		return value.Messages
	case *tg.MessagesChannelMessages:
		return value.Messages
	default:
		return nil
	}
}

func indexUsers(users []tg.UserClass) map[int64]*tg.User {
	index := make(map[int64]*tg.User, len(users))
	for _, raw := range users {
		if user, ok := raw.AsNotEmpty(); ok {
			index[user.ID] = user
		}
	}
	return index
}

func indexChats(chats []tg.ChatClass) map[int64]tg.ChatClass {
	index := make(map[int64]tg.ChatClass, len(chats))
	for _, raw := range chats {
		switch value := raw.(type) {
		case *tg.Chat:
			index[value.ID] = value
		case *tg.Channel:
			index[value.ID] = value
		}
	}
	return index
}

func indexMessageDates(messages []tg.MessageClass) map[string]time.Time {
	index := make(map[string]time.Time, len(messages))
	for _, raw := range messages {
		if raw == nil {
			continue
		}
		message, ok := raw.AsNotEmpty()
		if !ok {
			continue
		}
		peer := message.GetPeerID()
		if peer == nil {
			continue
		}
		key := dialogMessageKey(peer, message.GetID())
		if date := message.GetDate(); date > 0 {
			index[key] = time.Unix(int64(date), 0).UTC()
		}
	}
	return index
}

func dialogMessageKey(peer tg.PeerClass, messageID int) string {
	ref, ok := chatRefFromPeer("", peer)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", ref.Kind, ref.ID, messageID)
}

type dialogPageTokenData struct {
	OffsetDate int    `json:"d,omitempty"`
	OffsetID   int    `json:"i,omitempty"`
	PeerKind   string `json:"k,omitempty"`
	PeerID     int64  `json:"p,omitempty"`
	AccessHash int64  `json:"h,omitempty"`
}

func decodeDialogPageToken(raw string) (dialogPageTokenData, error) {
	if raw == "" {
		return dialogPageTokenData{}, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return dialogPageTokenData{}, invalidArgument("page token is invalid")
	}
	var token dialogPageTokenData
	if err := json.Unmarshal(decoded, &token); err != nil {
		return dialogPageTokenData{}, invalidArgument("page token is invalid")
	}
	return token, nil
}

func encodeDialogPageToken(token dialogPageTokenData) (string, error) {
	encoded, err := json.Marshal(token)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func dialogPageTokenFrom(dialog tg.DialogClass, users map[int64]*tg.User, chats map[int64]tg.ChatClass, messages map[string]time.Time) dialogPageTokenData {
	value, ok := dialog.(*tg.Dialog)
	if !ok {
		return dialogPageTokenData{}
	}
	token := dialogPageTokenData{OffsetID: value.TopMessage}
	if date, ok := messages[dialogMessageKey(value.Peer, value.TopMessage)]; ok {
		token.OffsetDate = int(date.Unix())
	}
	switch peer := value.Peer.(type) {
	case *tg.PeerUser:
		token.PeerKind, token.PeerID = string(peerKindUser), peer.UserID
		if user, ok := users[peer.UserID]; ok {
			token.AccessHash = user.AccessHash
		}
	case *tg.PeerChat:
		token.PeerKind, token.PeerID = string(peerKindChat), peer.ChatID
	case *tg.PeerChannel:
		token.PeerKind, token.PeerID = string(peerKindChannel), peer.ChannelID
		if channel, ok := chats[peer.ChannelID].(*tg.Channel); ok {
			token.AccessHash = channel.AccessHash
		}
	}
	return token
}

func dialogOffsetPeer(token dialogPageTokenData) tg.InputPeerClass {
	switch PeerKind(token.PeerKind) {
	case peerKindUser:
		return &tg.InputPeerUser{UserID: token.PeerID, AccessHash: token.AccessHash}
	case peerKindChat:
		return &tg.InputPeerChat{ChatID: token.PeerID}
	case peerKindChannel:
		return &tg.InputPeerChannel{ChannelID: token.PeerID, AccessHash: token.AccessHash}
	default:
		return &tg.InputPeerEmpty{}
	}
}

func parseHistoryPageToken(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	value, ok := strings.CutPrefix(raw, "off:")
	if !ok {
		return 0, invalidArgument("page token is invalid")
	}
	id, err := strconv.Atoi(value)
	if err != nil || id <= 0 {
		return 0, invalidArgument("page token is invalid")
	}
	return id, nil
}

func encodeHistoryPageToken(id int) string {
	return fmt.Sprintf("off:%d", id)
}

func randomInt64() int64 {
	var buffer [8]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return time.Now().UnixNano()
	}
	value := int64(binary.LittleEndian.Uint64(buffer[:])) //nolint:gosec // random identifier, not a size
	if value == 0 {
		return 1
	}
	return value
}

func (s *Service) isAllowed(chatID string) bool {
	if len(s.allowlist) == 0 {
		return true
	}
	_, allowed := s.allowlist[chatID]
	return allowed
}
