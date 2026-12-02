package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
)

const (
	defaultPageSize   = 50
	maxPageSize       = 100
	defaultEventBatch = 100
	maxEventBatch     = 1000
	idempotencyTTL    = 24 * time.Hour
	groupMembersLimit = 200
	markReadLimit     = 100
)

// platform is the subset of Runtime used by the gRPC service. Tests provide a
// fake implementation.
type platform interface {
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID) error
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error)
	AllContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error)
	DownloadAny(ctx context.Context, message *waE2E.Message) ([]byte, error)
	Upload(ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	OwnJID() types.JID
	CanSend() bool
	Status() connectorv1.AccountStatus
	DisplayName() string
	Store() *wastore.Store
	Logger() *slog.Logger
}

// Service implements the connector gRPC contract for one WhatsApp account.
type Service struct {
	connectorv1.UnimplementedConnectorServiceServer

	accountID string
	// allowlist restricts outbound chats. An empty allowlist means no
	// restriction beyond the known-chat rule.
	allowlist map[string]struct{}
	runtime   platform
	logger    *slog.Logger
	now       func() time.Time
}

// NewService builds the connector service.
func NewService(accountID string, allowlist []string, runtime platform, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	allowed := make(map[string]struct{}, len(allowlist))
	for _, chatID := range allowlist {
		allowed[chatID] = struct{}{}
	}
	return &Service{
		accountID: accountID,
		allowlist: allowed,
		runtime:   runtime,
		logger:    logger,
		now:       time.Now,
	}
}

// Describe implements ConnectorService.
func (s *Service) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return &connectorv1.DescribeResponse{Account: &connectorv1.AccountInfo{
		AccountId:    s.accountID,
		Connector:    "whatsapp",
		DisplayName:  s.runtime.DisplayName(),
		Status:       s.runtime.Status(),
		Capabilities: Capabilities(),
	}}, nil
}

// ListChats implements ConnectorService from the connector mirror.
func (s *Service) ListChats(ctx context.Context, req *connectorv1.ListChatsRequest) (*connectorv1.ListChatsResponse, error) {
	if err := s.checkAccount(req.GetAccountId()); err != nil {
		return nil, err
	}
	chats, next, err := s.runtime.Store().ListChats(ctx, wastore.ListChatsOptions{
		Query:      strings.TrimSpace(req.GetQuery()),
		Kind:       req.GetKind(),
		UnreadOnly: req.GetUnreadOnly(),
		Limit:      int(req.GetPageSize()),
		Cursor:     req.GetPageToken(),
	})
	if err != nil {
		return nil, s.storeError(err)
	}
	return &connectorv1.ListChatsResponse{Chats: chats, NextPageToken: next}, nil
}

// GetChat implements ConnectorService.
func (s *Service) GetChat(ctx context.Context, req *connectorv1.GetChatRequest) (*connectorv1.GetChatResponse, error) {
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	chat, _, err := s.runtime.Store().GetChat(ctx, chatRef.String())
	if err != nil {
		return nil, s.storeError(err)
	}
	return &connectorv1.GetChatResponse{Details: &connectorv1.ChatDetails{
		Chat:         chat,
		Participants: s.participants(ctx, chatRef),
	}}, nil
}

// FetchHistory implements ConnectorService from the connector mirror.
func (s *Service) FetchHistory(req *connectorv1.FetchHistoryRequest, stream connectorv1.ConnectorService_FetchHistoryServer) error {
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return invalidArgument(err.Error())
	}
	if _, _, err := s.runtime.Store().GetChat(stream.Context(), chatRef.String()); err != nil {
		return s.storeError(err)
	}
	before, err := optionalTimestamp(req.GetBefore())
	if err != nil {
		return err
	}
	after, err := optionalTimestamp(req.GetAfter())
	if err != nil {
		return err
	}
	messages, next, err := s.runtime.Store().ListMessages(stream.Context(), wastore.ListMessagesOptions{
		ChatID: chatRef.String(),
		Limit:  int(req.GetPageSize()),
		Cursor: req.GetPageToken(),
		Before: before,
		After:  after,
	})
	if err != nil {
		return s.storeError(err)
	}
	for index, message := range messages {
		response := &connectorv1.FetchHistoryResponse{Message: message}
		if index == len(messages)-1 && next != "" {
			response.NextPageToken = next
		}
		if err := stream.Send(response); err != nil {
			return err
		}
	}
	return nil
}

// Send implements ConnectorService. It only supports text messages.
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
	if err := s.requireSendable(); err != nil {
		return nil, err
	}
	if req.GetText() == nil && req.GetMedia() == nil {
		return nil, capabilityUnsupported("text or media content is required")
	}
	key := strings.TrimSpace(req.GetIdempotencyKey())
	if key == "" {
		return nil, invalidArgument("idempotency_key is required")
	}
	if len(key) > 128 {
		return nil, invalidArgument("idempotency_key is too long")
	}

	store := s.runtime.Store()
	if record, found, lookupErr := store.Idempotency().Lookup(ctx, key); lookupErr != nil {
		return nil, statusInternal(lookupErr)
	} else if found {
		return &connectorv1.SendResponse{Result: &connectorv1.SendResult{
			MessageId: record.MessageID,
			NativeId:  record.NativeID,
			Timestamp: timestamppb.New(record.SentAt),
		}}, nil
	}

	chat, _, err := store.GetChat(ctx, chatRef.String())
	if err != nil {
		if errors.Is(err, wastore.ErrChatNotFound) {
			return nil, permissionDenied("chat is not known to this connector; refusing to message a new recipient")
		}
		return nil, statusInternal(err)
	}
	if chat.GetKind() == connectorv1.ChatKind_CHAT_KIND_CHANNEL {
		return nil, permissionDenied("WhatsApp newsletter channels are read-only in v1")
	}

	reply, err := s.replyInfo(ctx, chatRef, chat.GetKind(), req.GetReplyToId())
	if err != nil {
		return nil, err
	}
	if req.GetMedia() != nil {
		return s.sendMediaMessage(ctx, req, chatRef, chat, reply)
	}
	body, err := normalizeOutgoingText(req.GetText().GetBody(), req.GetText().GetFormatting())
	if err != nil {
		return nil, err
	}
	mentions, err := resolveMentions(s.accountID, body, req.GetText().GetMentionIds())
	if err != nil {
		return nil, err
	}
	message := buildTextMessage(body, mentions, reply)
	sent, err := s.runtime.SendMessage(ctx, chatRef.JID, message)
	if err != nil {
		s.logger.Warn("whatsapp send failed", "account_id", s.accountID, "error", err)
		return nil, rpcError(err)
	}
	timestamp := sent.Timestamp.UTC()
	if timestamp.IsZero() {
		timestamp = s.now().UTC()
	}
	messageID := wastore.MessageID(chatRef.String(), sent.ID)
	result := &connectorv1.SendResult{
		MessageId: messageID,
		NativeId:  sent.ID,
		Timestamp: timestamppb.New(timestamp),
	}

	senderID := ""
	if ownJID := s.runtime.OwnJID(); !ownJID.IsEmpty() {
		senderID = ContactID(s.accountID, ownJID)
	}
	record := wastore.MessageRecord{
		Chat: wastore.ChatSeed{
			NativeJID: chatRef.JID.String(),
			Kind:      ChatKindFor(chatRef.JID),
		},
		NativeID:  sent.ID,
		SenderID:  senderID,
		Timestamp: timestamp,
		Direction: connectorv1.Direction_DIRECTION_OUTGOING,
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
		Text:      body,
		ReplyToID: req.GetReplyToId(),
		Payload:   marshalPayload(message),
		Raw:       outboundRawMeta(chatRef, sent.ID),
	}
	if _, err := store.IngestMessage(ctx, record); err != nil {
		s.logger.Warn("mirror sent whatsapp message failed", "account_id", s.accountID, "error", err)
	}
	if err := store.Idempotency().Store(ctx, key, persistence.SendRecord{
		MessageID: result.GetMessageId(),
		NativeID:  result.GetNativeId(),
		SentAt:    result.GetTimestamp().AsTime(),
	}, idempotencyTTL); err != nil {
		s.logger.Warn("store whatsapp send result failed", "account_id", s.accountID, "error", err)
	}
	return &connectorv1.SendResponse{Result: result}, nil
}

// MarkRead implements ConnectorService.
func (s *Service) MarkRead(ctx context.Context, req *connectorv1.MarkReadRequest) (*connectorv1.MarkReadResponse, error) {
	chatRef, err := ParseChatID(s.accountID, req.GetChatId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := s.requireSendable(); err != nil {
		return nil, err
	}
	store := s.runtime.Store()
	if _, _, err := store.GetChat(ctx, chatRef.String()); err != nil {
		return nil, s.storeError(err)
	}

	var upTo *time.Time
	if req.GetUpToMessageId() != "" {
		nativeID, err := ParseMessageID(chatRef, req.GetUpToMessageId())
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
		_, timestamp, found, err := store.LookupMessage(ctx, chatRef.String(), nativeID)
		if err != nil {
			return nil, statusInternal(err)
		}
		if !found {
			return nil, notFound("message not found")
		}
		value := timestamp.UTC()
		upTo = &value
	}
	groups, err := store.MarkReadCandidates(ctx, chatRef.String(), upTo, markReadLimit)
	if err != nil {
		return nil, statusInternal(err)
	}
	timestamp := s.now().UTC()
	delivered := 0
	var firstErr error
	for _, group := range groups {
		ids := make([]types.MessageID, 0, len(group.NativeIDs))
		ids = append(ids, group.NativeIDs...)
		sender := types.EmptyJID
		if group.SenderID != "" {
			if jid, err := ParseContactID(s.accountID, group.SenderID); err == nil {
				sender = jid
			}
		}
		if err := s.runtime.MarkRead(ctx, ids, timestamp, chatRef.JID, sender); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		delivered++
	}
	if delivered == 0 && firstErr != nil {
		return nil, rpcError(firstErr)
	}
	if _, err := store.ResetUnread(ctx, chatRef.String()); err != nil && !errors.Is(err, wastore.ErrChatNotFound) {
		return nil, statusInternal(err)
	}
	return &connectorv1.MarkReadResponse{Ack: &connectorv1.Ack{
		AcknowledgedAt: timestamppb.New(timestamp),
	}}, nil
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
	return s.runtime.Store().Outbox().Stream(stream.Context(), req.GetFromSeq(), maxBatch, func(event *connectorv1.Event) error {
		return stream.Send(&connectorv1.StreamEventsResponse{Event: event})
	})
}

// AckEvents implements ConnectorService.
func (s *Service) AckEvents(ctx context.Context, req *connectorv1.AckEventsRequest) (*connectorv1.AckEventsResponse, error) {
	if err := s.runtime.Store().Outbox().Ack(ctx, req.GetUpToSeq()); err != nil {
		return nil, statusInternal(err)
	}
	return &connectorv1.AckEventsResponse{Ack: &connectorv1.Ack{
		AcknowledgedAt: timestamppb.New(s.now().UTC()),
	}}, nil
}

func (s *Service) checkAccount(accountID string) error {
	if accountID != "" && accountID != s.accountID {
		return notFound("account not found")
	}
	return nil
}

func (s *Service) requireSendable() error {
	switch s.runtime.Status() {
	case connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT:
		return reasonError(codes.PermissionDenied, "WhatsApp account is logged out; re-pair required", reasonAccountLoggedOut)
	case connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED:
		return reasonError(codes.PermissionDenied, "WhatsApp account is temporarily banned", reasonAccountBanned)
	}
	if !s.runtime.CanSend() {
		return unavailable("WhatsApp connector is not connected")
	}
	return nil
}

func (s *Service) isAllowed(chatID string) bool {
	if len(s.allowlist) == 0 {
		return true
	}
	_, allowed := s.allowlist[chatID]
	return allowed
}

func (s *Service) replyInfo(ctx context.Context, chat ChatRef, chatKind connectorv1.ChatKind, rawReplyID string) (replyInfo, error) {
	if rawReplyID == "" {
		return replyInfo{}, nil
	}
	nativeID, err := ParseMessageID(chat, rawReplyID)
	if err != nil {
		return replyInfo{}, invalidArgument(err.Error())
	}
	senderID, _, found, err := s.runtime.Store().LookupMessage(ctx, chat.String(), nativeID)
	if err != nil {
		return replyInfo{}, statusInternal(err)
	}
	if !found && chatKind == connectorv1.ChatKind_CHAT_KIND_GROUP {
		return replyInfo{}, notFound("reply target is not known to this connector")
	}
	reply := replyInfo{StanzaID: nativeID}
	if found && senderID != "" {
		if sender, parseErr := ParseContactID(s.accountID, senderID); parseErr == nil && chatKind == connectorv1.ChatKind_CHAT_KIND_GROUP {
			reply.Participant = sender.String()
		}
	}
	return reply, nil
}

func (s *Service) participants(ctx context.Context, chat ChatRef) []*connectorv1.Contact {
	switch ChatKindFor(chat.JID) {
	case connectorv1.ChatKind_CHAT_KIND_GROUP:
		fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		info, err := s.runtime.GetGroupInfo(fetchCtx, chat.JID)
		if err != nil {
			s.logger.Debug("fetch whatsapp group participants", "error", err)
			return nil
		}
		contacts := make([]*connectorv1.Contact, 0, len(info.Participants))
		for index, participant := range info.Participants {
			if index >= groupMembersLimit {
				break
			}
			contact := s.contact(fetchCtx, participant.JID)
			if name := strings.TrimSpace(participant.DisplayName); name != "" && contact.GetDisplayName() == "" {
				contact.DisplayName = name
			}
			if !participant.PhoneNumber.IsEmpty() {
				contact.Phone = phoneFor(participant.PhoneNumber)
			}
			contacts = append(contacts, contact)
		}
		return contacts
	case connectorv1.ChatKind_CHAT_KIND_CHANNEL:
		return nil
	default:
		contacts := make([]*connectorv1.Contact, 0, 2)
		if ownJID := s.runtime.OwnJID(); !ownJID.IsEmpty() {
			self := s.contact(ctx, ownJID)
			self.DisplayName = firstNonEmpty(self.GetDisplayName(), s.runtime.DisplayName())
			self.IsSaved = true
			contacts = append(contacts, self)
		}
		contacts = append(contacts, s.contact(ctx, chat.JID))
		return contacts
	}
}

func (s *Service) contact(ctx context.Context, jid types.JID) *connectorv1.Contact {
	contact := &connectorv1.Contact{
		Id:        ContactID(s.accountID, jid),
		AccountId: s.accountID,
		Phone:     phoneFor(jid),
	}
	info, err := s.runtime.ContactInfo(ctx, jid)
	if err != nil {
		return contact
	}
	contact.DisplayName = firstNonEmpty(info.FullName, info.FirstName, info.PushName, info.BusinessName)
	contact.IsSaved = info.Found && contact.DisplayName != ""
	return contact
}

func (s *Service) storeError(err error) error {
	switch {
	case errors.Is(err, wastore.ErrInvalidCursor):
		return invalidArgument(err.Error())
	case errors.Is(err, wastore.ErrChatNotFound):
		return notFound("chat not found")
	default:
		s.logger.Warn("whatsapp store operation failed", "error", err)
		return statusInternal(err)
	}
}

func optionalTimestamp(value *timestamppb.Timestamp) (*time.Time, error) {
	if value == nil {
		return nil, nil
	}
	if !value.IsValid() {
		return nil, invalidArgument("invalid timestamp")
	}
	timestamp := value.AsTime().UTC()
	return &timestamp, nil
}

func phoneFor(jid types.JID) string {
	if jid.IsEmpty() || !IsUserJID(jid) || IsLID(jid) {
		return ""
	}
	for _, char := range jid.User {
		if char < '0' || char > '9' {
			return ""
		}
	}
	return "+" + jid.User
}

func outboundRawMeta(chat ChatRef, nativeID string) []byte {
	encoded, err := json.Marshal(map[string]any{
		"chat":    chat.String(),
		"message": nativeID,
		"type":    connectorv1.MessageKind_MESSAGE_KIND_TEXT.String(),
		"from_me": true,
	})
	if err != nil {
		return nil
	}
	return encoded
}
