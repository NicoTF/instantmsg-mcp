package telegram

import (
	"context"
	"mime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/message/unpack"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
)

const (
	maxUserUploadBytes = int64(2000) << 20
	maxBotUploadBytes  = int64(50) << 20
)

// sendMediaMessage uploads and sends one media message, then emits an outgoing
// message.new event so the gateway ingester sees the send.
func (s *Service) sendMediaMessage(ctx context.Context, req *connectorv1.SendRequest, chat ChatRef, peer peers.Peer, replyID int) (*connectorv1.SendResponse, error) {
	content := req.GetMedia()
	if content == nil {
		return nil, capabilityUnsupported("media content is required")
	}
	if len(content.GetData()) == 0 {
		return nil, invalidArgument("media data is required")
	}
	limit := maxUserUploadBytes
	if s.mode == "bot" {
		limit = maxBotUploadBytes
	}
	if int64(len(content.GetData())) > limit {
		return nil, invalidArgument("media exceeds the Telegram upload limit")
	}
	kind := content.GetKind()
	if kind == connectorv1.MessageKind_MESSAGE_KIND_UNSPECIFIED {
		kind = connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT
	}
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE,
		connectorv1.MessageKind_MESSAGE_KIND_AUDIO,
		connectorv1.MessageKind_MESSAGE_KIND_VIDEO,
		connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT:
	default:
		return nil, capabilityUnsupported("unsupported media kind")
	}

	name := strings.TrimSpace(content.GetFileName())
	if name == "" {
		name = defaultMediaName(kind, content.GetMimeType())
	}
	upload := uploader.NewUploader(s.runtime.API())
	file, err := upload.FromBytes(ctx, name, content.GetData())
	if err != nil {
		return nil, s.rpcError(err)
	}

	media := buildInputMedia(kind, content, name, file)
	request := &tg.MessagesSendMediaRequest{
		Peer:     peer.InputPeer(),
		Media:    media,
		Message:  content.GetCaption(),
		RandomID: randomInt64(),
	}
	if replyID > 0 {
		request.ReplyTo = &tg.InputReplyToMessage{ReplyToMsgID: replyID}
	}
	updates, sendErr := s.runtime.API().MessagesSendMedia(ctx, request)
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
		MessageId: MessageID(chat, nativeID),
		NativeId:  strconv.Itoa(nativeID),
		Timestamp: timestamppb.New(sentDate(sent, s.now)),
	}
	if err := s.runtime.Idempotency().Store(ctx, req.GetIdempotencyKey(), persistence.SendRecord{
		MessageID: result.GetMessageId(),
		NativeID:  result.GetNativeId(),
		SentAt:    result.GetTimestamp().AsTime(),
	}, idempotencyTTL); err != nil {
		s.logger.Error("store telegram media send result", "error", err)
	}
	return &connectorv1.SendResponse{Result: result}, nil
}

func buildInputMedia(kind connectorv1.MessageKind, content *connectorv1.MediaContent, name string, file tg.InputFileClass) tg.InputMediaClass {
	if kind == connectorv1.MessageKind_MESSAGE_KIND_IMAGE {
		return &tg.InputMediaUploadedPhoto{File: file}
	}
	attributes := make([]tg.DocumentAttributeClass, 0, 2)
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		attributes = append(attributes, &tg.DocumentAttributeVideo{SupportsStreaming: true})
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		attributes = append(attributes, &tg.DocumentAttributeAudio{Voice: content.GetVoice()})
	}
	attributes = append(attributes, &tg.DocumentAttributeFilename{FileName: name})
	mimeType := content.GetMimeType()
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return &tg.InputMediaUploadedDocument{
		File:       file,
		MimeType:   mimeType,
		Attributes: attributes,
		ForceFile:  kind == connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT,
	}
}

func defaultMediaName(kind connectorv1.MessageKind, mimeType string) string {
	extensions, _ := mime.ExtensionsByType(mimeType)
	extension := ".bin"
	if len(extensions) > 0 {
		extension = extensions[0]
	}
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		if extension == ".bin" {
			extension = ".jpg"
		}
		return "image" + extension
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		if extension == ".bin" {
			extension = ".ogg"
		}
		return "audio" + extension
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		if extension == ".bin" {
			extension = ".mp4"
		}
		return "video" + extension
	default:
		return "document" + extension
	}
}

func sentDate(sent *tg.Message, fallback func() time.Time) time.Time {
	if sent != nil && sent.Date > 0 {
		return time.Unix(int64(sent.Date), 0).UTC()
	}
	return fallback().UTC()
}

// DownloadMedia streams the bytes of a normalized media reference.
func (s *Service) DownloadMedia(req *connectorv1.DownloadMediaRequest, stream connectorv1.ConnectorService_DownloadMediaServer) error {
	ref := req.GetMediaRef()
	if ref == nil || ref.GetMediaId() == "" {
		return invalidArgument("media_ref is required")
	}
	chatID := ref.GetChatId()
	messageOpaqueID := ref.GetMessageId()
	if chatID == "" || messageOpaqueID == "" {
		chatID, messageOpaqueID = splitMediaID(ref.GetMediaId())
	}
	chatRef, err := ParseChatID(s.accountID, chatID)
	if err != nil {
		return invalidArgument(err.Error())
	}
	messageID, err := ParseMessageID(chatRef, messageOpaqueID)
	if err != nil {
		return invalidArgument(err.Error())
	}
	peer, err := s.resolvePeer(stream.Context(), chatRef)
	if err != nil {
		return err
	}
	raw, err := s.fetchMessage(stream.Context(), peer, messageID)
	if err != nil {
		return err
	}
	if raw == nil {
		return notFound("message not found")
	}
	location, mimeType, fileName, size, err := mediaFileLocation(raw.Media)
	if err != nil {
		return err
	}
	writer := &mediaStreamWriter{
		stream:   stream,
		mimeType: mimeType,
		fileName: fileName,
		size:     size,
	}
	if _, err := downloader.NewDownloader().Download(s.runtime.API(), location).Stream(stream.Context(), writer); err != nil {
		return s.rpcError(err)
	}
	if writer.offset == 0 {
		if err := writer.sendHeader(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) fetchMessage(ctx context.Context, peer peers.Peer, messageID int) (*tg.Message, error) {
	var (
		response tg.MessagesMessagesClass
		err      error
	)
	switch value := peer.(type) {
	case peers.Channel:
		response, err = s.runtime.API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: value.InputChannel(),
			ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: messageID}},
		})
	default:
		response, err = s.runtime.API().MessagesGetMessages(ctx, []tg.InputMessageClass{
			&tg.InputMessageID{ID: messageID},
		})
	}
	if err != nil {
		return nil, s.rpcError(err)
	}
	for _, message := range unwrapMessages(response) {
		value, ok := message.(*tg.Message)
		if ok && value.ID == messageID {
			return value, nil
		}
	}
	return nil, nil
}

func mediaFileLocation(media tg.MessageMediaClass) (tg.InputFileLocationClass, string, string, uint64, error) {
	switch value := media.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := value.Photo.AsNotEmpty()
		if !ok {
			return nil, "", "", 0, notFound("photo is no longer available")
		}
		sizes := photo.GetSizes()
		thumbType := "y"
		bestArea := 0
		for _, size := range sizes {
			width, height := photoSizeDimensions(size)
			if area := width * height; area >= bestArea {
				bestArea = area
				thumbType = size.GetType()
			}
		}
		return photo.AsInputPhotoFileLocation(thumbType), "image/jpeg", "", 0, nil
	case *tg.MessageMediaDocument:
		document, ok := value.Document.AsNotEmpty()
		if !ok {
			return nil, "", "", 0, notFound("document is no longer available")
		}
		fileName := ""
		for _, attribute := range document.Attributes {
			if filename, ok := attribute.(*tg.DocumentAttributeFilename); ok {
				fileName = filename.FileName
				break
			}
		}
		return document.AsInputDocumentFileLocation(""), document.MimeType, fileName,
			uint64(max(document.Size, 0)), nil //nolint:gosec // negativity clamped
	default:
		return nil, "", "", 0, capabilityUnsupported("media type cannot be downloaded")
	}
}

func photoSizeDimensions(size tg.PhotoSizeClass) (int, int) {
	switch value := size.(type) {
	case *tg.PhotoSize:
		return value.W, value.H
	case *tg.PhotoSizeProgressive:
		return value.W, value.H
	default:
		return 0, 0
	}
}

// mediaStreamWriter forwards downloader writes to the gRPC stream.
type mediaStreamWriter struct {
	stream   connectorv1.ConnectorService_DownloadMediaServer
	mimeType string
	fileName string
	size     uint64
	offset   uint64
	header   bool
}

func (w *mediaStreamWriter) Write(data []byte) (int, error) {
	header := connectorv1.DownloadMediaResponse{Data: data, Offset: w.offset}
	if !w.header {
		header.MimeType = w.mimeType
		header.FileName = w.fileName
		header.SizeBytes = w.size
		w.header = true
	}
	if err := w.stream.Send(&header); err != nil {
		return 0, err
	}
	w.offset += uint64(len(data)) //nolint:gosec // Write length is non-negative
	return len(data), nil
}

func (w *mediaStreamWriter) sendHeader() error {
	w.header = true
	return w.stream.Send(&connectorv1.DownloadMediaResponse{
		Offset:    0,
		MimeType:  w.mimeType,
		FileName:  w.fileName,
		SizeBytes: w.size,
	})
}

func splitMediaID(mediaID string) (string, string) {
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

// ListContacts pages over the account contact list.
func (s *Service) ListContacts(ctx context.Context, req *connectorv1.ListContactsRequest) (*connectorv1.ListContactsResponse, error) {
	if err := s.checkAccount(req.GetAccountId()); err != nil {
		return nil, err
	}
	if s.mode != "user" {
		return &connectorv1.ListContactsResponse{}, nil
	}
	response, err := s.runtime.API().ContactsGetContacts(ctx, 0)
	if err != nil {
		return nil, s.rpcError(err)
	}
	data, ok := response.(*tg.ContactsContacts)
	if !ok {
		return &connectorv1.ListContactsResponse{}, nil
	}
	contacts := contactsFromUsers(s.accountID, data.Users)
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].GetId() < contacts[j].GetId() })
	for _, contact := range contacts {
		contact.IsSaved = true
	}
	start, end, err := contactPageBounds(req.GetPageSize(), req.GetPageToken(), len(contacts))
	if err != nil {
		return nil, err
	}
	return &connectorv1.ListContactsResponse{
		Contacts:      contacts[start:end],
		NextPageToken: contactNextToken(end, len(contacts)),
	}, nil
}

func contactPageBounds(pageSize int32, token string, total int) (int, int, error) {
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

func contactNextToken(offset, total int) string {
	if offset >= total {
		return ""
	}
	return "o:" + strconv.Itoa(offset)
}
