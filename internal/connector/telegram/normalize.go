package telegram

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	"github.com/gotd/td/tg"
)

const messageIndexLimit = 10_000

// normalizer converts Telegram updates into the normalized connector events
// stored in the outbox.
type normalizer struct {
	accountID string
	outbox    *persistence.Outbox
	logger    *slog.Logger

	mu     sync.Mutex
	index  map[int]ChatRef
	order  []int
	selfID int64
}

func newNormalizer(accountID string, outbox *persistence.Outbox, logger *slog.Logger) *normalizer {
	return &normalizer{
		accountID: accountID,
		outbox:    outbox,
		logger:    logger,
		index:     make(map[int]ChatRef),
	}
}

func (n *normalizer) setSelfID(id int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.selfID = id
}

func (n *normalizer) self() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.selfID
}

func (n *normalizer) newMessage(ctx context.Context, msg tg.MessageClass) error {
	message, err := n.normalizeMessage(msg)
	if err != nil || message == nil {
		return err
	}
	if chat, err := ParseChatID(n.accountID, message.GetChatId()); err == nil {
		n.remember(chat, platformMessageID(message.GetId()))
	}
	return n.append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		Payload: &connectorv1.Event_MessageNew{
			MessageNew: message,
		},
	})
}

func (n *normalizer) editMessage(ctx context.Context, msg tg.MessageClass) error {
	message, err := n.normalizeMessage(msg)
	if err != nil || message == nil {
		return err
	}
	return n.append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_EDITED,
		Payload: &connectorv1.Event_MessageEdited{
			MessageEdited: message,
		},
	})
}

func (n *normalizer) deleteMessages(ctx context.Context, channelID int64, ids []int) error {
	for _, id := range ids {
		chat, ok := n.resolveDeletedChat(channelID, id)
		if !ok {
			n.logger.Debug("telegram delete without known chat", "message_id", id)
			continue
		}
		if err := n.append(ctx, &connectorv1.Event{
			Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_DELETED,
			Payload: &connectorv1.Event_MessageDeleted{
				MessageDeleted: &connectorv1.MessageDeleted{
					ChatId:    chat.String(),
					MessageId: MessageID(chat, id),
				},
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (n *normalizer) readOutbox(ctx context.Context, peer tg.PeerClass, maxID int) error {
	chat, ok := chatRefFromPeer(n.accountID, peer)
	if !ok || maxID <= 0 {
		return nil
	}
	return n.append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_RECEIPT,
		Payload: &connectorv1.Event_Receipt{
			Receipt: &connectorv1.Receipt{
				ChatId:        chat.String(),
				Type:          connectorv1.ReceiptType_RECEIPT_TYPE_READ,
				Timestamp:     timestamppb.Now(),
				UpToMessageId: MessageID(chat, maxID),
			},
		},
	})
}

func (n *normalizer) accountStatus(ctx context.Context, status connectorv1.AccountStatus, reason string) error {
	return n.append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_ACCOUNT_STATUS,
		Payload: &connectorv1.Event_AccountStatus{
			AccountStatus: &connectorv1.AccountStatusUpdate{Status: status, Reason: reason},
		},
	})
}

func (n *normalizer) append(ctx context.Context, event *connectorv1.Event) error {
	event.CreatedAt = timestamppb.Now()
	if err := n.outbox.Append(ctx, event); err != nil {
		n.logger.Error("append telegram event", "event_type", event.GetType().String(), "error", err)
		return err
	}
	return nil
}

func (n *normalizer) remember(chat ChatRef, platformID int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, exists := n.index[platformID]; !exists {
		n.order = append(n.order, platformID)
	}
	n.index[platformID] = chat
	for len(n.order) > messageIndexLimit {
		oldest := n.order[0]
		n.order = n.order[1:]
		delete(n.index, oldest)
	}
}

func (n *normalizer) resolveDeletedChat(channelID int64, platformID int) (ChatRef, bool) {
	if channelID != 0 {
		return ChatRef{AccountID: n.accountID, Kind: peerKindChannel, ID: channelID}, true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	chat, ok := n.index[platformID]
	return chat, ok
}

func (n *normalizer) normalizeMessage(value tg.MessageClass) (*connectorv1.Message, error) {
	switch msg := value.(type) {
	case *tg.Message:
		return n.normalizeRegularMessage(msg)
	case *tg.MessageService:
		return n.normalizeServiceMessage(msg)
	default:
		return nil, nil
	}
}

func (n *normalizer) normalizeRegularMessage(msg *tg.Message) (*connectorv1.Message, error) {
	chat, ok := chatRefFromPeer(n.accountID, msg.PeerID)
	if !ok {
		return nil, nil
	}
	message := &connectorv1.Message{
		Id:        MessageID(chat, msg.ID),
		ChatId:    chat.String(),
		SenderId:  n.senderID(msg.Out, msg.FromID),
		Timestamp: timestamppb.New(time.Unix(int64(msg.Date), 0).UTC()),
		Direction: direction(msg.Out),
		Kind:      messageKind(msg.Media),
		Text:      msg.Message,
		MediaRef:  mediaRef(chat, msg.ID, msg.Media),
		Raw:       rawMetadata(chat, msg.ID, msg.Date, msg.Media),
	}
	if reply, ok := msg.GetReplyTo(); ok {
		if header, ok := reply.(*tg.MessageReplyHeader); ok {
			if replyID, ok := header.GetReplyToMsgID(); ok && replyID > 0 {
				message.ReplyToId = MessageID(chat, replyID)
			}
		}
	}
	if msg.EditDate > 0 {
		edited := time.Unix(int64(msg.EditDate), 0).UTC()
		message.EditedAt = timestamppb.New(edited)
	}
	return message, nil
}

func (n *normalizer) normalizeServiceMessage(msg *tg.MessageService) (*connectorv1.Message, error) {
	peer := msg.PeerID
	if peer == nil {
		peer = msg.FromID
	}
	chat, ok := chatRefFromPeer(n.accountID, peer)
	if !ok {
		return nil, nil
	}
	return &connectorv1.Message{
		Id:        MessageID(chat, msg.ID),
		ChatId:    chat.String(),
		SenderId:  n.senderID(msg.Out, msg.FromID),
		Timestamp: timestamppb.New(time.Unix(int64(msg.Date), 0).UTC()),
		Direction: direction(msg.Out),
		Kind:      connectorv1.MessageKind_MESSAGE_KIND_SYSTEM,
		Raw:       rawMetadata(chat, msg.ID, msg.Date, nil),
	}, nil
}

func (n *normalizer) senderID(out bool, peer tg.PeerClass) string {
	if out {
		if self := n.self(); self != 0 {
			return ContactID(n.accountID, peerKindUser, self)
		}
		return ""
	}
	if ref, ok := chatRefFromPeer(n.accountID, peer); ok {
		return ContactID(n.accountID, ref.Kind, ref.ID)
	}
	return ""
}

func direction(out bool) connectorv1.Direction {
	if out {
		return connectorv1.Direction_DIRECTION_OUTGOING
	}
	return connectorv1.Direction_DIRECTION_INCOMING
}

func platformMessageID(opaqueID string) int {
	for i := len(opaqueID) - 1; i >= 0; i-- {
		if opaqueID[i] == '#' {
			var id int
			for _, char := range opaqueID[i+1:] {
				if char < '0' || char > '9' {
					return 0
				}
				id = id*10 + int(char-'0')
			}
			return id
		}
	}
	return 0
}

func messageKind(media tg.MessageMediaClass) connectorv1.MessageKind {
	switch value := media.(type) {
	case nil, *tg.MessageMediaEmpty, *tg.MessageMediaWebPage:
		return connectorv1.MessageKind_MESSAGE_KIND_TEXT
	case *tg.MessageMediaPhoto:
		return connectorv1.MessageKind_MESSAGE_KIND_IMAGE
	case *tg.MessageMediaDocument:
		document, ok := value.Document.AsNotEmpty()
		if !ok {
			return connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT
		}
		for _, attribute := range document.Attributes {
			switch attribute.(type) {
			case *tg.DocumentAttributeSticker:
				return connectorv1.MessageKind_MESSAGE_KIND_STICKER
			case *tg.DocumentAttributeVideo:
				return connectorv1.MessageKind_MESSAGE_KIND_VIDEO
			case *tg.DocumentAttributeAudio:
				return connectorv1.MessageKind_MESSAGE_KIND_AUDIO
			}
		}
		return connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive, *tg.MessageMediaVenue:
		return connectorv1.MessageKind_MESSAGE_KIND_LOCATION
	case *tg.MessageMediaContact:
		return connectorv1.MessageKind_MESSAGE_KIND_CONTACT
	case *tg.MessageMediaPoll:
		return connectorv1.MessageKind_MESSAGE_KIND_POLL
	default:
		return connectorv1.MessageKind_MESSAGE_KIND_UNSPECIFIED
	}
}

func mediaRef(chat ChatRef, messageID int, media tg.MessageMediaClass) *connectorv1.MediaRef {
	document, ok := media.(*tg.MessageMediaDocument)
	if !ok {
		if _, isPhoto := media.(*tg.MessageMediaPhoto); !isPhoto {
			return nil
		}
		return &connectorv1.MediaRef{
			MediaId:   MessageID(chat, messageID) + "#media",
			ChatId:    chat.String(),
			MessageId: MessageID(chat, messageID),
			MimeType:  "image/jpeg",
		}
	}
	raw, ok := document.Document.AsNotEmpty()
	if !ok {
		return nil
	}
	ref := &connectorv1.MediaRef{
		MediaId:   MessageID(chat, messageID) + "#media",
		ChatId:    chat.String(),
		MessageId: MessageID(chat, messageID),
		MimeType:  raw.MimeType,
		SizeBytes: uint64(max(raw.Size, 0)), //nolint:gosec // negativity clamped
	}
	for _, attribute := range raw.Attributes {
		if filename, ok := attribute.(*tg.DocumentAttributeFilename); ok {
			ref.FileName = filename.FileName
			break
		}
	}
	return ref
}

type rawMessageMeta struct {
	Chat     string `json:"chat"`
	Message  int    `json:"message"`
	Date     int    `json:"date"`
	Kind     string `json:"kind"`
	HasMedia bool   `json:"has_media"`
}

func rawMetadata(chat ChatRef, messageID, date int, media tg.MessageMediaClass) []byte {
	encoded, err := json.Marshal(rawMessageMeta{
		Chat:     chat.String(),
		Message:  messageID,
		Date:     date,
		Kind:     messageKind(media).String(),
		HasMedia: media != nil,
	})
	if err != nil {
		return nil
	}
	return encoded
}
