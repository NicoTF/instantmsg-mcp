package whatsapp

import (
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// mediaMeta is the extractable metadata of a media message. Bytes are
// downloaded lazily in M4 from the stored payload.
type mediaMeta struct {
	Kind      connectorv1.MessageKind
	MimeType  string
	FileName  string
	SizeBytes uint64
	Caption   string
	Voice     bool
}

// parsedContent is the user-visible content of one WhatsApp message.
type parsedContent struct {
	Kind           connectorv1.MessageKind
	Text           string
	ReplyToNative  string
	ReactionTarget string
	RevokeTarget   string
	IsEdit         bool
	Media          *mediaMeta
}

// parseContent extracts the normalized content of an incoming message. It
// returns false for messages that must not surface (wrappers, protocol
// chatter, empty reactions, undecryptable stubs).
func parseContent(evt *events.Message) (parsedContent, bool) {
	if evt == nil || evt.Message == nil {
		return parsedContent{}, false
	}
	message := evt.Message

	if protocol := message.GetProtocolMessage(); protocol != nil {
		if protocol.GetType() == waE2E.ProtocolMessage_REVOKE {
			target := protocol.GetKey().GetID()
			if target == "" {
				target = evt.Info.ID
			}
			if target == "" {
				return parsedContent{}, false
			}
			return parsedContent{Kind: connectorv1.MessageKind_MESSAGE_KIND_SYSTEM, RevokeTarget: target}, true
		}
		// History-sync notifications, app-state key shares and the other
		// protocol messages are transport details, not user content.
		return parsedContent{}, false
	}

	isEdit := evt.IsEdit || evt.Info.Edit == types.EditAttributeMessageEdit ||
		evt.Info.Edit == types.EditAttributeAdminEdit

	if reaction := message.GetReactionMessage(); reaction != nil {
		emoji := reaction.GetText()
		target := reaction.GetKey().GetID()
		if emoji == "" || target == "" {
			// Reactions removed by the sender are ignored in v1.
			return parsedContent{}, false
		}
		return parsedContent{
			Kind:           connectorv1.MessageKind_MESSAGE_KIND_REACTION,
			Text:           emoji,
			ReactionTarget: target,
			IsEdit:         isEdit,
		}, true
	}

	if text := message.GetConversation(); text != "" {
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_TEXT,
			Text:          text,
			ReplyToNative: replyTarget(messageContextInfo(message)),
			IsEdit:        isEdit,
		}, true
	}
	if extended := message.GetExtendedTextMessage(); extended != nil {
		if extended.GetText() == "" {
			return parsedContent{}, false
		}
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_TEXT,
			Text:          extended.GetText(),
			ReplyToNative: replyTarget(extended.GetContextInfo()),
			IsEdit:        isEdit,
		}, true
	}

	if image := message.GetImageMessage(); image != nil {
		return mediaContent(connectorv1.MessageKind_MESSAGE_KIND_IMAGE, image.GetCaption(),
			image.GetMimetype(), "", image.GetFileLength(), false, image.GetContextInfo(), isEdit), true
	}
	if video := message.GetVideoMessage(); video != nil {
		return mediaContent(connectorv1.MessageKind_MESSAGE_KIND_VIDEO, video.GetCaption(),
			video.GetMimetype(), "", video.GetFileLength(), false, video.GetContextInfo(), isEdit), true
	}
	if audio := message.GetAudioMessage(); audio != nil {
		return mediaContent(connectorv1.MessageKind_MESSAGE_KIND_AUDIO, "",
			audio.GetMimetype(), "", audio.GetFileLength(), audio.GetPTT(), audio.GetContextInfo(), isEdit), true
	}
	if document := message.GetDocumentMessage(); document != nil {
		return mediaContent(connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT, document.GetCaption(),
			document.GetMimetype(), document.GetFileName(), document.GetFileLength(), false,
			document.GetContextInfo(), isEdit), true
	}
	if sticker := message.GetStickerMessage(); sticker != nil {
		return mediaContent(connectorv1.MessageKind_MESSAGE_KIND_STICKER, "",
			sticker.GetMimetype(), "", sticker.GetFileLength(), false, sticker.GetContextInfo(), isEdit), true
	}

	contextInfo := messageContextInfo(message)
	if location := message.GetLocationMessage(); location != nil {
		text := location.GetName()
		if text == "" {
			text = location.GetAddress()
		}
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_LOCATION,
			Text:          text,
			ReplyToNative: replyTarget(contextInfo),
			IsEdit:        isEdit,
		}, true
	}
	if contact := message.GetContactMessage(); contact != nil {
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_CONTACT,
			Text:          contact.GetDisplayName(),
			ReplyToNative: replyTarget(contextInfo),
			IsEdit:        isEdit,
		}, true
	}
	if contacts := message.GetContactsArrayMessage(); contacts != nil {
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_CONTACT,
			Text:          contacts.GetDisplayName(),
			ReplyToNative: replyTarget(contacts.GetContextInfo()),
			IsEdit:        isEdit,
		}, true
	}
	if poll := firstPoll(message); poll != nil {
		return parsedContent{
			Kind:          connectorv1.MessageKind_MESSAGE_KIND_POLL,
			Text:          poll.GetName(),
			ReplyToNative: replyTarget(poll.GetContextInfo()),
			IsEdit:        isEdit,
		}, true
	}
	return parsedContent{}, false
}

func mediaContent(kind connectorv1.MessageKind, caption, mimeType, fileName string, size uint64, voice bool, contextInfo *waE2E.ContextInfo, isEdit bool) parsedContent {
	return parsedContent{
		Kind:          kind,
		Text:          caption,
		ReplyToNative: replyTarget(contextInfo),
		IsEdit:        isEdit,
		Media: &mediaMeta{
			Kind:      kind,
			MimeType:  mimeType,
			FileName:  fileName,
			SizeBytes: size,
			Caption:   caption,
			Voice:     voice,
		},
	}
}

func messageContextInfo(message *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case message.GetExtendedTextMessage() != nil:
		return message.GetExtendedTextMessage().GetContextInfo()
	case message.GetImageMessage() != nil:
		return message.GetImageMessage().GetContextInfo()
	case message.GetVideoMessage() != nil:
		return message.GetVideoMessage().GetContextInfo()
	case message.GetAudioMessage() != nil:
		return message.GetAudioMessage().GetContextInfo()
	case message.GetDocumentMessage() != nil:
		return message.GetDocumentMessage().GetContextInfo()
	case message.GetStickerMessage() != nil:
		return message.GetStickerMessage().GetContextInfo()
	case message.GetLocationMessage() != nil:
		return message.GetLocationMessage().GetContextInfo()
	case message.GetContactMessage() != nil:
		return message.GetContactMessage().GetContextInfo()
	default:
		return nil
	}
}

func replyTarget(contextInfo *waE2E.ContextInfo) string {
	if contextInfo == nil {
		return ""
	}
	return contextInfo.GetStanzaID()
}

func firstPoll(message *waE2E.Message) *waE2E.PollCreationMessage {
	for _, poll := range []*waE2E.PollCreationMessage{
		message.GetPollCreationMessage(),
		message.GetPollCreationMessageV2(),
		message.GetPollCreationMessageV3(),
	} {
		if poll != nil {
			return poll
		}
	}
	return nil
}
