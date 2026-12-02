// Package fake implements an in-memory connector used by the M1 gateway when
// no real connector is configured. It never talks to WhatsApp or Telegram.
package fake

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// AccountID is the opaque account id exposed by the fake connector.
const AccountID = "wa:demo"

const (
	aliceChatID   = AccountID + ":alice@s.whatsapp.net"
	teamChatID    = AccountID + ":120363000000000000@g.us"
	updatesChatID = AccountID + ":updates@newsletter"

	defaultPageSize = 50
	maxPageSize     = 100
)

var baseTime = time.Date(2026, time.January, 15, 9, 0, 0, 0, time.UTC)

// Server is a deterministic in-memory ConnectorService implementation.
type Server struct {
	connectorv1.UnimplementedConnectorServiceServer

	mu       sync.Mutex
	account  *connectorv1.AccountInfo
	chats    []*connectorv1.Chat
	details  map[string]*connectorv1.ChatDetails
	messages map[string][]*connectorv1.Message
	contacts []*connectorv1.Contact

	outbox      []*connectorv1.Event
	nextSeq     uint64
	ackSeq      uint64
	notify      chan struct{}
	sentResults map[string]*connectorv1.SendResult
	mediaBytes  map[string][]byte
}

// New builds the seeded fake connector.
func New() *Server {
	s := &Server{
		account: &connectorv1.AccountInfo{
			AccountId:   AccountID,
			Connector:   "whatsapp",
			DisplayName: "Demo WhatsApp",
			Status:      connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
			Capabilities: &connectorv1.Capabilities{
				HistoryFetch: true,
				Reactions:    true,
				ReadReceipts: true,
				MaxUploadMb:  16,
				Formatting: []connectorv1.Formatting{
					connectorv1.Formatting_FORMATTING_MARKDOWN,
					connectorv1.Formatting_FORMATTING_WHATSAPP,
				},
			},
		},
		details:     make(map[string]*connectorv1.ChatDetails, 3),
		messages:    make(map[string][]*connectorv1.Message, 3),
		nextSeq:     uint64(time.Now().UnixNano()), //nolint:gosec // dev fixture sequence
		notify:      make(chan struct{}, 1),
		sentResults: make(map[string]*connectorv1.SendResult),
		mediaBytes:  make(map[string][]byte),
	}

	self := contact(AccountID+":self", "You", "", "", true)
	alice := contact(aliceChatID, "Alice", "+393331234567", "", true)
	bob := contact(AccountID+":bob@s.whatsapp.net", "Bob", "+393339876543", "", true)
	carol := contact(AccountID+":carol@s.whatsapp.net", "Carol", "", "carol", false)

	aliceMessages := seedMessages(aliceChatID, "alice", aliceChatID, AccountID, 130, 0)
	teamMessages := seedMessages(teamChatID, "team", bob.GetId(), AccountID, 8, 140)
	updatesMessages := seedMessages(updatesChatID, "updates", updatesChatID, updatesChatID, 3, 150)

	s.chats = []*connectorv1.Chat{
		{
			Id:            aliceChatID,
			AccountId:     AccountID,
			Kind:          connectorv1.ChatKind_CHAT_KIND_DIRECT,
			Title:         "Alice",
			Unread:        2,
			LastMessageAt: aliceMessages[len(aliceMessages)-1].Timestamp,
		},
		{
			Id:            teamChatID,
			AccountId:     AccountID,
			Kind:          connectorv1.ChatKind_CHAT_KIND_GROUP,
			Title:         "Team",
			Unread:        0,
			LastMessageAt: teamMessages[len(teamMessages)-1].Timestamp,
			Muted:         true,
		},
		{
			Id:            updatesChatID,
			AccountId:     AccountID,
			Kind:          connectorv1.ChatKind_CHAT_KIND_CHANNEL,
			Title:         "Updates",
			Unread:        5,
			LastMessageAt: updatesMessages[len(updatesMessages)-1].Timestamp,
			Archived:      true,
		},
	}
	s.messages[aliceChatID] = aliceMessages
	s.messages[teamChatID] = teamMessages
	s.messages[updatesChatID] = updatesMessages

	for _, chat := range s.chats {
		participants := []*connectorv1.Contact{self}
		switch chat.Id {
		case aliceChatID:
			participants = []*connectorv1.Contact{alice, self}
		case teamChatID:
			participants = []*connectorv1.Contact{alice, bob, carol, self}
		case updatesChatID:
			participants = nil
		}
		s.details[chat.Id] = &connectorv1.ChatDetails{Chat: chat, Participants: participants}
	}
	sortChats(s.chats)
	s.contacts = []*connectorv1.Contact{self, alice, bob, carol}
	// Seed the outbox so the gateway ingester can populate the demo read model
	// on first start: one chat update per chat, then every fixture message.
	for _, chat := range s.chats {
		s.appendEventLocked(&connectorv1.Event{
			Type:    connectorv1.EventType_EVENT_TYPE_CHAT_UPDATED,
			Payload: &connectorv1.Event_ChatUpdated{ChatUpdated: &connectorv1.ChatUpdate{Chat: chat}},
		})
	}
	for _, chat := range s.chats {
		for _, message := range s.messages[chat.Id] {
			s.appendEventLocked(&connectorv1.Event{
				Type:    connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
				Payload: &connectorv1.Event_MessageNew{MessageNew: message},
			})
		}
	}
	return s
}

func (s *Server) appendEventLocked(event *connectorv1.Event) {
	s.nextSeq++
	event.Seq = s.nextSeq
	if event.GetCreatedAt() == nil {
		event.CreatedAt = timestamppb.New(time.Now().UTC())
	}
	s.outbox = append(s.outbox, event)
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// StreamEvents serves the fixture backlog and then new sends until the context
// is canceled.
func (s *Server) StreamEvents(req *connectorv1.StreamEventsRequest, stream connectorv1.ConnectorService_StreamEventsServer) error {
	fromSeq := req.GetFromSeq()
	maxBatch := int(req.GetMaxBatch())
	if maxBatch <= 0 || maxBatch > 1000 {
		maxBatch = 100
	}
	for {
		s.mu.Lock()
		batch := make([]*connectorv1.Event, 0, maxBatch)
		for _, event := range s.outbox {
			if event.GetSeq() < fromSeq || event.GetSeq() <= s.ackSeq {
				continue
			}
			batch = append(batch, event)
			if len(batch) >= maxBatch {
				break
			}
		}
		s.mu.Unlock()
		for _, event := range batch {
			if err := stream.Send(&connectorv1.StreamEventsResponse{Event: event}); err != nil {
				return err
			}
			fromSeq = event.GetSeq() + 1
		}
		if len(batch) == maxBatch {
			continue
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.notify:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// AckEvents drops events at or below the given sequence.
func (s *Server) AckEvents(_ context.Context, req *connectorv1.AckEventsRequest) (*connectorv1.AckEventsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.GetUpToSeq() > s.ackSeq {
		s.ackSeq = req.GetUpToSeq()
	}
	kept := s.outbox[:0]
	for _, event := range s.outbox {
		if event.GetSeq() > s.ackSeq {
			kept = append(kept, event)
		}
	}
	s.outbox = kept
	return &connectorv1.AckEventsResponse{Ack: &connectorv1.Ack{
		AcknowledgedAt: timestamppb.New(time.Now().UTC()),
	}}, nil
}

// ListContacts pages over the fixture contacts.
func (s *Server) ListContacts(_ context.Context, req *connectorv1.ListContactsRequest) (*connectorv1.ListContactsResponse, error) {
	s.mu.Lock()
	contacts := append([]*connectorv1.Contact(nil), s.contacts...)
	s.mu.Unlock()
	start, end, err := pageBounds(req.GetPageSize(), req.GetPageToken(), len(contacts))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &connectorv1.ListContactsResponse{
		Contacts:      contacts[start:end],
		NextPageToken: nextPageToken(end, len(contacts)),
	}, nil
}

// DownloadMedia returns deterministic bytes for fixture media.
func (s *Server) DownloadMedia(req *connectorv1.DownloadMediaRequest, stream connectorv1.ConnectorService_DownloadMediaServer) error {
	mediaID := req.GetMediaRef().GetMediaId()
	if mediaID == "" {
		return status.Error(codes.InvalidArgument, "media id is required")
	}
	s.mu.Lock()
	var ref *connectorv1.MediaRef
	for _, messages := range s.messages {
		for _, message := range messages {
			if message.GetMediaRef().GetMediaId() == mediaID {
				ref = message.GetMediaRef()
				break
			}
		}
		if ref != nil {
			break
		}
	}
	s.mu.Unlock()
	if ref == nil {
		return status.Error(codes.NotFound, "media not found")
	}
	data, stored := s.mediaBytes[mediaID]
	if !stored {
		data = fixtureMedia(ref)
	}
	if err := stream.Send(&connectorv1.DownloadMediaResponse{
		Data:      data,
		Offset:    0,
		MimeType:  ref.GetMimeType(),
		FileName:  ref.GetFileName(),
		SizeBytes: uint64(len(data)), //nolint:gosec // fixture data is small
	}); err != nil {
		return err
	}
	return nil
}

// fixturePNG is a tiny valid 1x1 PNG used by the demo media responses.
var fixturePNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func fixtureMedia(ref *connectorv1.MediaRef) []byte {
	if strings.HasPrefix(ref.GetMimeType(), "image/") {
		return fixturePNG
	}
	return []byte("fixture media " + ref.GetMediaId())
}

// Describe reports the demo account and its capabilities.
func (s *Server) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return &connectorv1.DescribeResponse{Account: s.account}, nil
}

// ListChats filters, sorts and paginates chats.
func (s *Server) ListChats(_ context.Context, req *connectorv1.ListChatsRequest) (*connectorv1.ListChatsResponse, error) {
	if req.GetAccountId() != "" && req.GetAccountId() != AccountID {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	query := strings.ToLower(strings.TrimSpace(req.GetQuery()))
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := make([]*connectorv1.Chat, 0, len(s.chats))
	for _, chat := range s.chats {
		if req.GetKind() != connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED && chat.GetKind() != req.GetKind() {
			continue
		}
		if req.GetUnreadOnly() && chat.GetUnread() <= 0 {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(chat.GetTitle()), query) {
			continue
		}
		filtered = append(filtered, chat)
	}
	sortChats(filtered)

	start, end, err := pageBounds(req.GetPageSize(), req.GetPageToken(), len(filtered))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &connectorv1.ListChatsResponse{
		Chats:         filtered[start:end],
		NextPageToken: nextPageToken(end, len(filtered)),
	}, nil
}

// GetChat returns one chat with its participants.
func (s *Server) GetChat(_ context.Context, req *connectorv1.GetChatRequest) (*connectorv1.GetChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	details, ok := s.details[req.GetChatId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "chat not found")
	}
	return &connectorv1.GetChatResponse{Details: details}, nil
}

// FetchHistory streams one page of messages, newest first.
func (s *Server) FetchHistory(req *connectorv1.FetchHistoryRequest, stream connectorv1.ConnectorService_FetchHistoryServer) error {
	s.mu.Lock()
	messages, ok := s.messages[req.GetChatId()]
	if !ok {
		s.mu.Unlock()
		return status.Error(codes.NotFound, "chat not found")
	}
	filtered := make([]*connectorv1.Message, 0, len(messages))
	for _, message := range messages {
		ts := message.GetTimestamp().AsTime()
		if before := req.GetBefore(); before != nil && !ts.Before(before.AsTime()) {
			continue
		}
		if after := req.GetAfter(); after != nil && !ts.After(after.AsTime()) {
			continue
		}
		filtered = append(filtered, message)
	}
	s.mu.Unlock()
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].GetTimestamp().AsTime().Equal(filtered[j].GetTimestamp().AsTime()) {
			return filtered[i].GetId() > filtered[j].GetId()
		}
		return filtered[i].GetTimestamp().AsTime().After(filtered[j].GetTimestamp().AsTime())
	})

	start, end, err := pageBounds(req.GetPageSize(), req.GetPageToken(), len(filtered))
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	token := nextPageToken(end, len(filtered))
	for i := start; i < end; i++ {
		response := &connectorv1.FetchHistoryResponse{Message: filtered[i]}
		if i == end-1 {
			response.NextPageToken = token
		}
		if err := stream.Send(response); err != nil {
			return err
		}
	}
	return nil
}

func seedMessages(chatID, slug, incomingSender, outgoingSender string, count, startMinute int) []*connectorv1.Message {
	messages := make([]*connectorv1.Message, 0, count)
	for i := 1; i <= count; i++ {
		nativeID := fmt.Sprintf("%s-m%04d", slug, i)
		messageID := AccountID + ":" + nativeID
		ts := baseTime.Add(time.Duration(startMinute+i) * time.Minute)
		message := &connectorv1.Message{
			Id:        messageID,
			ChatId:    chatID,
			SenderId:  incomingSender,
			Timestamp: timestamppb.New(ts),
			Direction: connectorv1.Direction_DIRECTION_INCOMING,
			Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
			Text:      fmt.Sprintf("fixture message %03d", i),
			Raw:       []byte(`{"fixture":true}`),
		}
		if i%2 == 0 {
			message.Direction = connectorv1.Direction_DIRECTION_OUTGOING
			message.SenderId = outgoingSender
		}
		if i%10 == 0 {
			message.Kind = connectorv1.MessageKind_MESSAGE_KIND_IMAGE
			message.Text = fmt.Sprintf("fixture image %03d", i)
			message.MediaRef = &connectorv1.MediaRef{
				MediaId:   chatID + "#" + nativeID + "#media",
				ChatId:    chatID,
				MessageId: messageID,
				MimeType:  "image/jpeg",
				FileName:  fmt.Sprintf("fixture-%03d.jpg", i),
				SizeBytes: 12345,
			}
		}
		if i%25 == 0 {
			edited := ts.Add(2 * time.Minute)
			message.EditedAt = timestamppb.New(edited)
		}
		if i%40 == 0 {
			message.Deleted = true
		}
		if i > 1 && i%7 == 0 {
			message.ReplyToId = AccountID + ":" + fmt.Sprintf("%s-m%04d", slug, i-1)
		}
		messages = append(messages, message)
	}
	return messages
}

func contact(id, displayName, phone, username string, saved bool) *connectorv1.Contact {
	return &connectorv1.Contact{
		Id:          id,
		AccountId:   AccountID,
		DisplayName: displayName,
		Phone:       phone,
		Username:    username,
		IsSaved:     saved,
	}
}

func sortChats(chats []*connectorv1.Chat) {
	sort.SliceStable(chats, func(i, j int) bool {
		left, right := chats[i].GetLastMessageAt().AsTime(), chats[j].GetLastMessageAt().AsTime()
		if left.Equal(right) {
			return chats[i].GetId() > chats[j].GetId()
		}
		return left.After(right)
	})
}

func pageBounds(pageSize int32, token string, total int) (start, end int, err error) {
	size := int(pageSize)
	if size <= 0 {
		size = defaultPageSize
	}
	if size > maxPageSize {
		size = maxPageSize
	}
	start = 0
	if token != "" {
		start, err = parsePageToken(token)
		if err != nil {
			return 0, 0, err
		}
	}
	if start > total {
		start = total
	}
	end = start + size
	if end > total {
		end = total
	}
	return start, end, nil
}

func nextPageToken(offset, total int) string {
	if offset >= total {
		return ""
	}
	return "o:" + strconv.Itoa(offset)
}

func parsePageToken(token string) (int, error) {
	value, ok := strings.CutPrefix(token, "o:")
	if !ok {
		return 0, fmt.Errorf("invalid page token")
	}
	offset, err := strconv.Atoi(value)
	if err != nil || offset < 0 {
		return 0, fmt.Errorf("invalid page token")
	}
	return offset, nil
}

// Send appends a text or media message to the in-memory chat and emits a
// message.new event for the gateway ingester.
func (s *Server) Send(_ context.Context, req *connectorv1.SendRequest) (*connectorv1.SendResponse, error) {
	if req.GetAccountId() != "" && req.GetAccountId() != AccountID {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	if req.GetIdempotencyKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "idempotency key is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.sentResults[req.GetIdempotencyKey()]; ok {
		return &connectorv1.SendResponse{Result: existing}, nil
	}
	messages, ok := s.messages[req.GetChatId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "chat not found")
	}

	nativeID := len(messages) + 1
	messageID := AccountID + ":" + fmt.Sprintf("sent-%04d", nativeID)
	ts := baseTime.Add(time.Duration(200+nativeID) * time.Minute)
	message := &connectorv1.Message{
		Id:        messageID,
		ChatId:    req.GetChatId(),
		SenderId:  AccountID + ":self",
		Timestamp: timestamppb.New(ts),
		Direction: connectorv1.Direction_DIRECTION_OUTGOING,
		ReplyToId: req.GetReplyToId(),
	}
	var mediaData []byte
	switch content := req.GetContent().(type) {
	case *connectorv1.SendRequest_Text:
		if content.Text == nil || strings.TrimSpace(content.Text.GetBody()) == "" {
			return nil, status.Error(codes.InvalidArgument, "text is required")
		}
		message.Kind = connectorv1.MessageKind_MESSAGE_KIND_TEXT
		message.Text = content.Text.GetBody()
	case *connectorv1.SendRequest_Media:
		if content.Media == nil || len(content.Media.GetData()) == 0 {
			return nil, status.Error(codes.InvalidArgument, "media data is required")
		}
		kind := content.Media.GetKind()
		if kind == connectorv1.MessageKind_MESSAGE_KIND_UNSPECIFIED {
			kind = connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT
		}
		message.Kind = kind
		message.Text = content.Media.GetCaption()
		mediaData = append([]byte(nil), content.Media.GetData()...)
		message.MediaRef = &connectorv1.MediaRef{
			MediaId:   req.GetChatId() + "#" + fmt.Sprintf("sent-%04d", nativeID) + "#media",
			ChatId:    req.GetChatId(),
			MessageId: messageID,
			MimeType:  content.Media.GetMimeType(),
			FileName:  content.Media.GetFileName(),
			SizeBytes: uint64(len(content.Media.GetData())), //nolint:gosec // bounded by the gateway
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "text or media content is required")
	}

	result := &connectorv1.SendResult{
		MessageId: messageID,
		NativeId:  fmt.Sprintf("%d", nativeID),
		Timestamp: timestamppb.New(ts),
	}
	s.messages[req.GetChatId()] = append(messages, message)
	s.sentResults[req.GetIdempotencyKey()] = result
	if message.GetMediaRef() != nil {
		s.mediaBytes[message.GetMediaRef().GetMediaId()] = mediaData
	}
	s.appendEventLocked(&connectorv1.Event{
		Type:    connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		Payload: &connectorv1.Event_MessageNew{MessageNew: message},
	})
	return &connectorv1.SendResponse{Result: result}, nil
}

// MarkRead acknowledges a read marker in the in-memory chat.
func (s *Server) MarkRead(_ context.Context, req *connectorv1.MarkReadRequest) (*connectorv1.MarkReadResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.details[req.GetChatId()]; !ok {
		return nil, status.Error(codes.NotFound, "chat not found")
	}
	return &connectorv1.MarkReadResponse{Ack: &connectorv1.Ack{
		AcknowledgedAt: timestamppb.New(baseTime.Add(300 * time.Minute)),
	}}, nil
}
