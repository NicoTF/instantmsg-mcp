package whatsapp

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	wastore "github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
)

const (
	maxWhatsAppUploadBytes = int64(100) << 20
	mediaChunkBytes        = 256 << 10
)

// sendMediaMessage uploads and sends one media message, mirrors it locally and
// emits message.new through the store outbox.
func (s *Service) sendMediaMessage(ctx context.Context, req *connectorv1.SendRequest, chatRef ChatRef, details *connectorv1.Chat, reply replyInfo) (*connectorv1.SendResponse, error) {
	content := req.GetMedia()
	if content == nil || len(content.GetData()) == 0 {
		return nil, invalidArgument("media data is required")
	}
	if int64(len(content.GetData())) > maxWhatsAppUploadBytes {
		return nil, invalidArgument("media exceeds the WhatsApp upload limit")
	}
	kind := content.GetKind()
	mediaType, ok := whatsAppMediaType(kind)
	if !ok {
		return nil, capabilityUnsupported("unsupported media kind")
	}
	mimeType := strings.TrimSpace(content.GetMimeType())
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	fileName := strings.TrimSpace(content.GetFileName())

	uploaded, err := s.runtime.Upload(ctx, content.GetData(), mediaType)
	if err != nil {
		s.logger.Warn("whatsapp media upload failed", "account_id", s.accountID, "error", err)
		return nil, rpcError(err)
	}
	message := buildMediaMessage(kind, uploaded, mimeType, content.GetCaption(), fileName, content.GetVoice(), reply)
	sent, err := s.runtime.SendMessage(ctx, chatRef.JID, message)
	if err != nil {
		s.logger.Warn("whatsapp media send failed", "account_id", s.accountID, "error", err)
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
	mediaRef := &connectorv1.MediaRef{
		MediaId:   messageID + "#media",
		ChatId:    chatRef.String(),
		MessageId: messageID,
		MimeType:  mimeType,
		FileName:  fileName,
		SizeBytes: uint64(len(content.GetData())), //nolint:gosec // bounded by the upload limit
	}
	record := wastore.MessageRecord{
		Chat: wastore.ChatSeed{
			NativeJID: chatRef.JID.String(),
			Kind:      ChatKindFor(chatRef.JID),
			Title:     details.GetTitle(),
		},
		NativeID:  sent.ID,
		SenderID:  senderID,
		Timestamp: timestamp,
		Direction: connectorv1.Direction_DIRECTION_OUTGOING,
		Kind:      kind,
		Text:      content.GetCaption(),
		ReplyToID: req.GetReplyToId(),
		MediaRef:  mediaRef,
		Payload:   marshalPayload(message),
	}
	if _, err := s.runtime.Store().IngestMessage(ctx, record); err != nil {
		s.logger.Warn("mirror sent whatsapp media failed", "account_id", s.accountID, "error", err)
	}
	if err := s.runtime.Store().Idempotency().Store(ctx, req.GetIdempotencyKey(), persistence.SendRecord{
		MessageID: result.GetMessageId(),
		NativeID:  result.GetNativeId(),
		SentAt:    result.GetTimestamp().AsTime(),
	}, idempotencyTTL); err != nil {
		s.logger.Warn("store whatsapp media send result failed", "account_id", s.accountID, "error", err)
	}
	return &connectorv1.SendResponse{Result: result}, nil
}

func whatsAppMediaType(kind connectorv1.MessageKind) (whatsmeow.MediaType, bool) {
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		return whatsmeow.MediaImage, true
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		return whatsmeow.MediaAudio, true
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		return whatsmeow.MediaVideo, true
	case connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT:
		return whatsmeow.MediaDocument, true
	default:
		return "", false
	}
}

func buildMediaMessage(kind connectorv1.MessageKind, uploaded whatsmeow.UploadResponse, mimeType, caption, fileName string, voice bool, reply replyInfo) *waE2E.Message {
	contextInfo := replyContextInfo(reply)
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Mimetype:      proto.String(mimeType),
			Caption:       proto.String(caption),
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uploaded.FileLength),
			ContextInfo:   contextInfo,
		}}
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Mimetype:      proto.String(mimeType),
			Caption:       proto.String(caption),
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uploaded.FileLength),
			ContextInfo:   contextInfo,
		}}
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			Mimetype:      proto.String(mimeType),
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uploaded.FileLength),
			PTT:           proto.Bool(voice),
			ContextInfo:   contextInfo,
		}}
	default:
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			Mimetype:      proto.String(mimeType),
			Caption:       proto.String(caption),
			FileName:      proto.String(fileName),
			Title:         proto.String(fileName),
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uploaded.FileLength),
			ContextInfo:   contextInfo,
		}}
	}
}

func replyContextInfo(reply replyInfo) *waE2E.ContextInfo {
	if reply.StanzaID == "" {
		return nil
	}
	contextInfo := &waE2E.ContextInfo{StanzaID: proto.String(reply.StanzaID)}
	if reply.Participant != "" {
		contextInfo.Participant = proto.String(reply.Participant)
	}
	return contextInfo
}

// DownloadMedia streams the bytes of a stored WhatsApp message attachment.
func (s *Service) DownloadMedia(req *connectorv1.DownloadMediaRequest, stream connectorv1.ConnectorService_DownloadMediaServer) error {
	ref := req.GetMediaRef()
	if ref == nil || ref.GetMediaId() == "" {
		return invalidArgument("media_ref is required")
	}
	chatID := ref.GetChatId()
	messageOpaqueID := ref.GetMessageId()
	if chatID == "" || messageOpaqueID == "" {
		chatID, messageOpaqueID = splitWhatsAppMediaID(ref.GetMediaId())
	}
	chatRef, err := ParseChatID(s.accountID, chatID)
	if err != nil {
		return invalidArgument(err.Error())
	}
	nativeID, err := ParseMessageID(chatRef, messageOpaqueID)
	if err != nil {
		return invalidArgument(err.Error())
	}
	payload, found, err := s.runtime.Store().MessagePayload(stream.Context(), chatRef.String(), nativeID)
	if err != nil {
		return statusInternal(err)
	}
	if !found {
		return notFound("media is not available")
	}
	message := &waE2E.Message{}
	if err := proto.Unmarshal(payload, message); err != nil {
		return statusInternal(err)
	}
	data, err := s.runtime.DownloadAny(stream.Context(), message)
	if err != nil {
		s.logger.Warn("whatsapp media download failed", "account_id", s.accountID, "error", err)
		if errors.Is(err, whatsmeow.ErrNoURLPresent) {
			return notFound("media is no longer available")
		}
		return unavailable("media is temporarily unavailable")
	}
	mimeType := ref.GetMimeType()
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	fileName := ref.GetFileName()
	first := true
	for offset := 0; offset < len(data); offset += mediaChunkBytes {
		end := offset + mediaChunkBytes
		if end > len(data) {
			end = len(data)
		}
		response := &connectorv1.DownloadMediaResponse{Data: data[offset:end], Offset: uint64(offset)} //nolint:gosec // offset is non-negative
		if first {
			response.MimeType = mimeType
			response.FileName = fileName
			response.SizeBytes = uint64(len(data)) //nolint:gosec // data is bounded by the platform limit
			first = false
		}
		if err := stream.Send(response); err != nil {
			return err
		}
	}
	if first {
		return stream.Send(&connectorv1.DownloadMediaResponse{
			MimeType:  mimeType,
			FileName:  fileName,
			SizeBytes: 0,
		})
	}
	return nil
}

// ListContacts pages over the device contact book.
func (s *Service) ListContacts(ctx context.Context, req *connectorv1.ListContactsRequest) (*connectorv1.ListContactsResponse, error) {
	if err := s.checkAccount(req.GetAccountId()); err != nil {
		return nil, err
	}
	book, err := s.runtime.AllContacts(ctx)
	if err != nil {
		return nil, statusInternal(err)
	}
	contacts := make([]*connectorv1.Contact, 0, len(book))
	for jid, info := range book {
		if !IsUserJID(jid) || jid.IsEmpty() {
			continue
		}
		displayName := firstNonEmpty(info.FullName, info.FirstName, info.PushName, info.BusinessName)
		contacts = append(contacts, &connectorv1.Contact{
			Id:          ContactID(s.accountID, jid),
			AccountId:   s.accountID,
			DisplayName: displayName,
			Phone:       phoneFor(jid),
			IsSaved:     info.Found,
		})
	}
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].GetId() < contacts[j].GetId() })
	start, end, err := whatsAppContactBounds(req.GetPageSize(), req.GetPageToken(), len(contacts))
	if err != nil {
		return nil, err
	}
	return &connectorv1.ListContactsResponse{
		Contacts:      contacts[start:end],
		NextPageToken: whatsAppContactNext(end, len(contacts)),
	}, nil
}

func whatsAppContactBounds(pageSize int32, token string, total int) (int, int, error) {
	size := int(pageSize)
	if size <= 0 {
		size = 500
	}
	if size > 1000 {
		size = 1000
	}
	start := 0
	if token != "" {
		value, ok := strings.CutPrefix(token, "o:")
		if !ok {
			return 0, 0, invalidArgument("page token is invalid")
		}
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 0 {
			return 0, 0, invalidArgument("page token is invalid")
		}
		start = parsed
	}
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	return start, end, nil
}

func whatsAppContactNext(offset, total int) string {
	if offset >= total {
		return ""
	}
	return "o:" + strconv.Itoa(offset)
}

func splitWhatsAppMediaID(mediaID string) (string, string) {
	index := strings.LastIndex(mediaID, "#")
	if index <= 0 {
		return "", ""
	}
	messageID := mediaID[:index]
	chatIndex := strings.LastIndex(messageID, "#")
	if chatIndex <= 0 {
		return "", ""
	}
	return messageID[:chatIndex], messageID
}
