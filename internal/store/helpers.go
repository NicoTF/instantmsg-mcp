package store

import (
	"encoding/json"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func eventTypeName(value connectorv1.EventType) string {
	switch value {
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW:
		return "message.new"
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_EDITED:
		return "message.edited"
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_DELETED:
		return "message.deleted"
	case connectorv1.EventType_EVENT_TYPE_RECEIPT:
		return "receipt"
	case connectorv1.EventType_EVENT_TYPE_CHAT_UPDATED:
		return "chat.updated"
	case connectorv1.EventType_EVENT_TYPE_ACCOUNT_STATUS:
		return "account.status"
	default:
		return ""
	}
}

func eventPayloadJSON(event *connectorv1.Event) ([]byte, error) {
	clone := proto.Clone(event).(*connectorv1.Event) //nolint:forcetypeassert // proto.Clone preserves the concrete type
	if message := clone.GetMessageNew(); message != nil {
		message.Raw = nil
	}
	if message := clone.GetMessageEdited(); message != nil {
		message.Raw = nil
	}
	return protojson.MarshalOptions{UseProtoNames: true}.Marshal(clone)
}

func capabilitiesJSON(capabilities any) any {
	if capabilities == nil {
		return nil
	}
	encoded, err := json.Marshal(capabilities)
	if err != nil {
		return nil
	}
	return string(encoded)
}

func normalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "group":
		return "group"
	case "channel":
		return "channel"
	default:
		return "direct"
	}
}

func chatKindName(value connectorv1.ChatKind) string {
	switch value {
	case connectorv1.ChatKind_CHAT_KIND_GROUP:
		return "group"
	case connectorv1.ChatKind_CHAT_KIND_CHANNEL:
		return "channel"
	default:
		return "direct"
	}
}

func directionName(value connectorv1.Direction) string {
	if value == connectorv1.Direction_DIRECTION_OUTGOING {
		return "outgoing"
	}
	return "incoming"
}

func messageKindName(value connectorv1.MessageKind) string {
	switch value {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		return "image"
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		return "audio"
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		return "video"
	case connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT:
		return "document"
	case connectorv1.MessageKind_MESSAGE_KIND_STICKER:
		return "sticker"
	case connectorv1.MessageKind_MESSAGE_KIND_LOCATION:
		return "location"
	case connectorv1.MessageKind_MESSAGE_KIND_CONTACT:
		return "contact"
	case connectorv1.MessageKind_MESSAGE_KIND_REACTION:
		return "reaction"
	case connectorv1.MessageKind_MESSAGE_KIND_POLL:
		return "poll"
	case connectorv1.MessageKind_MESSAGE_KIND_SYSTEM:
		return "system"
	default:
		return "text"
	}
}

func nativeID(message *connectorv1.Message) string {
	messageID := message.GetId()
	chatID := message.GetChatId()
	if rest, ok := strings.CutPrefix(messageID, chatID+"#"); ok && rest != "" {
		return rest
	}
	if index := strings.LastIndex(messageID, "#"); index >= 0 && index+1 < len(messageID) {
		return messageID[index+1:]
	}
	return messageID
}

func timestampValue(ts *timestamppb.Timestamp) any {
	if ts == nil || !ts.IsValid() {
		return nil
	}
	return ts.AsTime().UTC()
}

func nullableTimestamp(ts *timestamppb.Timestamp) any {
	return timestampValue(ts)
}

func timestampPtr(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil || !ts.IsValid() {
		return nil
	}
	value := ts.AsTime().UTC()
	return &value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func rawValue(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

func maxInt32(value, floor int32) int32 {
	if value < floor {
		return floor
	}
	return value
}

type mediaRefJSON struct {
	MediaID   string `json:"media_id"`
	ChatID    string `json:"chat_id"`
	MessageID string `json:"message_id"`
	MimeType  string `json:"mime_type,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	SizeBytes uint64 `json:"size_bytes,omitempty"`
}

func mediaRefValue(ref *connectorv1.MediaRef) any {
	if ref == nil {
		return nil
	}
	encoded, err := json.Marshal(mediaRefJSON{
		MediaID:   ref.GetMediaId(),
		ChatID:    ref.GetChatId(),
		MessageID: ref.GetMessageId(),
		MimeType:  ref.GetMimeType(),
		FileName:  ref.GetFileName(),
		SizeBytes: ref.GetSizeBytes(),
	})
	if err != nil {
		return nil
	}
	return string(encoded)
}

func decodeMediaRef(raw []byte) *connectorv1.MediaRef {
	if len(raw) == 0 {
		return nil
	}
	var decoded mediaRefJSON
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.MediaID == "" {
		return nil
	}
	return &connectorv1.MediaRef{
		MediaId:   decoded.MediaID,
		ChatId:    decoded.ChatID,
		MessageId: decoded.MessageID,
		MimeType:  decoded.MimeType,
		FileName:  decoded.FileName,
		SizeBytes: decoded.SizeBytes,
	}
}
