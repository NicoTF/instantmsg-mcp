package gateway

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func accountStatusFromProto(value connectorv1.AccountStatus) AccountStatus {
	switch value {
	case connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED:
		return accountStatusConnected
	case connectorv1.AccountStatus_ACCOUNT_STATUS_PAIRING:
		return accountStatusPairing
	case connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT:
		return accountStatusLoggedOut
	case connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED:
		return accountStatusBanned
	case connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE:
		return accountStatusOffline
	default:
		return accountStatusUnknown
	}
}

func chatKindFromProto(value connectorv1.ChatKind) ChatKind {
	switch value {
	case connectorv1.ChatKind_CHAT_KIND_DIRECT:
		return chatKindDirect
	case connectorv1.ChatKind_CHAT_KIND_GROUP:
		return chatKindGroup
	case connectorv1.ChatKind_CHAT_KIND_CHANNEL:
		return chatKindChannel
	default:
		return chatKindUnknown
	}
}

func directionFromProto(value connectorv1.Direction) Direction {
	switch value {
	case connectorv1.Direction_DIRECTION_INCOMING:
		return directionIncoming
	case connectorv1.Direction_DIRECTION_OUTGOING:
		return directionOutgoing
	default:
		return directionUnknown
	}
}

func messageKindFromProto(value connectorv1.MessageKind) MessageKind {
	switch value {
	case connectorv1.MessageKind_MESSAGE_KIND_TEXT:
		return messageKindText
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		return messageKindImage
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		return messageKindAudio
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		return messageKindVideo
	case connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT:
		return messageKindDocument
	case connectorv1.MessageKind_MESSAGE_KIND_STICKER:
		return messageKindSticker
	case connectorv1.MessageKind_MESSAGE_KIND_LOCATION:
		return messageKindLocation
	case connectorv1.MessageKind_MESSAGE_KIND_CONTACT:
		return messageKindContact
	case connectorv1.MessageKind_MESSAGE_KIND_REACTION:
		return messageKindReaction
	case connectorv1.MessageKind_MESSAGE_KIND_POLL:
		return messageKindPoll
	case connectorv1.MessageKind_MESSAGE_KIND_SYSTEM:
		return messageKindSystem
	default:
		return messageKindUnknown
	}
}

func formattingFromProto(value connectorv1.Formatting) Formatting {
	switch value {
	case connectorv1.Formatting_FORMATTING_MARKDOWN:
		return formattingMarkdown
	case connectorv1.Formatting_FORMATTING_WHATSAPP:
		return formattingWhatsApp
	case connectorv1.Formatting_FORMATTING_HTML:
		return formattingHTML
	default:
		return formattingUnknown
	}
}

func capabilitiesViewFromProto(capabilities *connectorv1.Capabilities) capabilitiesView {
	if capabilities == nil {
		return capabilitiesView{}
	}
	formatting := make([]Formatting, 0, len(capabilities.GetFormatting()))
	for _, value := range capabilities.GetFormatting() {
		formatting = append(formatting, formattingFromProto(value))
	}
	return capabilitiesView{
		HistoryFetch: capabilities.GetHistoryFetch(),
		Edit:         capabilities.GetEdit(),
		DeleteForAll: capabilities.GetDeleteForAll(),
		Reactions:    capabilities.GetReactions(),
		ReadReceipts: capabilities.GetReadReceipts(),
		Typing:       capabilities.GetTyping(),
		MaxUploadMB:  capabilities.GetMaxUploadMb(),
		Formatting:   formatting,
	}
}

func accountViewFromInfo(info *connectorv1.AccountInfo) accountView {
	if info == nil {
		return accountView{Status: accountStatusOffline}
	}
	return accountView{
		AccountID:    info.GetAccountId(),
		Connector:    info.GetConnector(),
		DisplayName:  info.GetDisplayName(),
		Status:       accountStatusFromProto(info.GetStatus()),
		Capabilities: capabilitiesViewFromProto(info.GetCapabilities()),
	}
}

func chatViewFromProto(chat *connectorv1.Chat) chatView {
	if chat == nil {
		return chatView{Kind: chatKindUnknown}
	}
	return chatView{
		ID:            chat.GetId(),
		AccountID:     chat.GetAccountId(),
		Kind:          chatKindFromProto(chat.GetKind()),
		Title:         chat.GetTitle(),
		Unread:        chat.GetUnread(),
		LastMessageAt: optionalTime(chat.GetLastMessageAt()),
		Muted:         chat.GetMuted(),
		Archived:      chat.GetArchived(),
	}
}

func contactViewFromProto(contact *connectorv1.Contact) contactView {
	if contact == nil {
		return contactView{}
	}
	return contactView{
		ID:          contact.GetId(),
		AccountID:   contact.GetAccountId(),
		DisplayName: contact.GetDisplayName(),
		Phone:       contact.GetPhone(),
		Username:    contact.GetUsername(),
		IsSaved:     contact.GetIsSaved(),
	}
}

func messageViewFromProto(message *connectorv1.Message) messageView {
	if message == nil {
		return messageView{}
	}
	return messageView{
		ID:        message.GetId(),
		ChatID:    message.GetChatId(),
		SenderID:  message.GetSenderId(),
		Timestamp: requiredTime(message.GetTimestamp()),
		Direction: directionFromProto(message.GetDirection()),
		Kind:      messageKindFromProto(message.GetKind()),
		Text:      message.GetText(),
		ReplyToID: message.GetReplyToId(),
		MediaRef:  mediaRefViewFromProto(message.GetMediaRef()),
		EditedAt:  optionalTime(message.GetEditedAt()),
		Deleted:   message.GetDeleted(),
	}
}

func mediaRefViewFromProto(ref *connectorv1.MediaRef) *mediaRefView {
	if ref == nil {
		return nil
	}
	return &mediaRefView{
		MediaID:   ref.GetMediaId(),
		URI:       MediaResourceURI(ref.GetMediaId()),
		MimeType:  ref.GetMimeType(),
		FileName:  ref.GetFileName(),
		SizeBytes: ref.GetSizeBytes(),
	}
}

func optionalTime(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	value := ts.AsTime()
	return &value
}

func requiredTime(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}
