package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/audit"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/media"
	"github.com/NicoTF/instantmsg-mcp/internal/policy"
)

const (
	mediaTimeout       = 2 * time.Minute
	mediaChunkBytes    = 256 << 10
	maxMediaIDLength   = 1024
	maxMediaCaptionLen = 4096
)

// getMediaInput identifies one media object. The metadata fields are optional
// hints copied from a media_ref; they let the gateway decide whether to inline
// the image without downloading it first.
type getMediaInput struct {
	MediaID   string `json:"media_id" jsonschema:"opaque media id from a message media_ref"`
	MIMEType  string `json:"mime_type,omitempty" jsonschema:"optional MIME type hint from media_ref"`
	FileName  string `json:"file_name,omitempty" jsonschema:"optional file name hint from media_ref"`
	SizeBytes uint64 `json:"size_bytes,omitempty" jsonschema:"optional size hint from media_ref"`
}

// getMediaView is the structured result of get_media.
type getMediaView struct {
	MediaID   string `json:"media_id"`
	URI       string `json:"uri"`
	MIMEType  string `json:"mime_type,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	SizeBytes uint64 `json:"size_bytes,omitempty"`
	Inline    bool   `json:"inline"`
}

type getMediaOutput struct {
	Media *getMediaView `json:"media,omitempty"`
	Error *ToolError    `json:"error,omitempty"`
}

// sendMediaInput sends one media object. Data is base64 encoded because MCP
// tool arguments are JSON.
type sendMediaInput struct {
	ChatID         string `json:"chat_id"`
	Kind           string `json:"kind" jsonschema:"one of image, audio, video or document"`
	Data           string `json:"data" jsonschema:"base64-encoded media bytes"`
	MIMEType       string `json:"mime_type,omitempty"`
	FileName       string `json:"file_name,omitempty"`
	Caption        string `json:"caption,omitempty"`
	Voice          bool   `json:"voice,omitempty" jsonschema:"send an audio message as a voice note"`
	ReplyToID      string `json:"reply_to_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type sendMediaOutput struct {
	MessageID string     `json:"message_id,omitempty"`
	Timestamp *time.Time `json:"timestamp,omitempty"`
	Kind      string     `json:"kind,omitempty"`
	SizeBytes int        `json:"size_bytes,omitempty"`
	Error     *ToolError `json:"error,omitempty"`
}

// sendMediaArgs is the canonical, auditable form of a media send. It never
// carries the media bytes.
type sendMediaArgs struct {
	ChatID         string `json:"chat_id"`
	Kind           string `json:"kind"`
	MIMEType       string `json:"mime_type,omitempty"`
	FileName       string `json:"file_name,omitempty"`
	Voice          bool   `json:"voice,omitempty"`
	ReplyToID      string `json:"reply_to_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key"`
	MediaHash      string `json:"media_hash"`
	SizeBytes      int    `json:"size_bytes"`
	CaptionLength  int    `json:"caption_length,omitempty"`
}

func (a sendMediaArgs) preview() map[string]any {
	return map[string]any{
		"chat_id":         a.ChatID,
		"kind":            a.Kind,
		"mime_type":       a.MIMEType,
		"file_name":       a.FileName,
		"voice":           a.Voice,
		"reply_to_id":     a.ReplyToID,
		"media_hash":      a.MediaHash,
		"size_bytes":      a.SizeBytes,
		"caption_length":  a.CaptionLength,
		"idempotency_key": a.IdempotencyKey,
	}
}

func (t *tools) getMedia(ctx context.Context, req *mcp.CallToolRequest, in getMediaInput) (*mcp.CallToolResult, getMediaOutput, error) {
	if err := t.requireMediaRead(ctx, req); err != nil {
		return nil, getMediaOutput{}, err
	}
	mediaID := strings.TrimSpace(in.MediaID)
	if mediaID == "" || len(mediaID) > maxMediaIDLength {
		return nil, getMediaOutput{}, invalidArgument("media_id is required and must be at most 1024 characters")
	}
	mimeHint := strings.ToLower(strings.TrimSpace(in.MIMEType))
	if mimeHint != "" {
		if parsed, _, parseErr := mime.ParseMediaType(mimeHint); parseErr == nil {
			mimeHint = parsed
		}
	}
	maxInline := t.mediaConfig.InlineMaxBytes
	inlineEligible := (mimeHint == "" || isInlineImage(mimeHint)) &&
		(in.SizeBytes == 0 ||
			(maxInline > 0 && in.SizeBytes <= uint64(maxInline))) //nolint:gosec // limit checked positive

	view := &getMediaView{
		MediaID:   mediaID,
		URI:       MediaResourceURI(mediaID),
		MIMEType:  mimeHint,
		FileName:  in.FileName,
		SizeBytes: in.SizeBytes,
	}

	if data, meta, found := t.cachedMedia(mediaID); found {
		view.MIMEType = firstNonEmpty(meta.MIMEType, view.MIMEType)
		view.FileName = firstNonEmpty(meta.FileName, view.FileName)
		view.SizeBytes = uint64(len(data)) //nolint:gosec // buffer length is non-negative
		if isInlineImage(view.MIMEType) && int64(len(data)) <= t.mediaConfig.InlineMaxBytes {
			view.Inline = true
			return inlineMediaResult(data, view)
		}
		return linkMediaResult(view)
	}

	client, err := t.clientForMedia(mediaID)
	if err != nil {
		return nil, getMediaOutput{}, err
	}
	if !inlineEligible {
		return linkMediaResult(view)
	}

	data, meta, err := t.downloadMedia(ctx, client, mediaID)
	if err != nil {
		return nil, getMediaOutput{}, err
	}
	view.MIMEType = firstNonEmpty(meta.MIMEType, view.MIMEType)
	view.FileName = firstNonEmpty(meta.FileName, view.FileName)
	view.SizeBytes = uint64(len(data)) //nolint:gosec // bounded by download limit
	if isInlineImage(view.MIMEType) && int64(len(data)) <= t.mediaConfig.InlineMaxBytes {
		view.Inline = true
		return inlineMediaResult(data, view)
	}
	return linkMediaResult(view)
}

func inlineMediaResult(data []byte, view *getMediaView) (*mcp.CallToolResult, getMediaOutput, error) {
	result := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.ImageContent{Data: data, MIMEType: view.MIMEType},
			&mcp.TextContent{Text: fmt.Sprintf("inline image %s (%d bytes)", view.MediaID, len(data))},
		},
	}
	return result, getMediaOutput{Media: view}, nil
}

func linkMediaResult(view *getMediaView) (*mcp.CallToolResult, getMediaOutput, error) {
	link := &mcp.ResourceLink{
		URI:      view.URI,
		Name:     firstNonEmpty(view.FileName, view.MediaID),
		MIMEType: view.MIMEType,
	}
	if view.SizeBytes > 0 {
		size := int64(view.SizeBytes) //nolint:gosec // bounded by download limit
		link.Size = &size
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{link}}
	return result, getMediaOutput{Media: view}, nil
}

func (t *tools) cachedMedia(mediaID string) ([]byte, media.Metadata, bool) {
	if t.media == nil {
		return nil, media.Metadata{}, false
	}
	data, meta, found, err := t.media.Get(mediaID)
	if err != nil {
		t.logger.Warn("media cache read failed", "error", err)
		return nil, media.Metadata{}, false
	}
	return data, meta, found
}

func (t *tools) downloadMedia(ctx context.Context, client connectorv1.ConnectorServiceClient, mediaID string) ([]byte, media.Metadata, error) {
	limit := t.mediaConfig.DownloadMaxBytes
	if limit <= 0 {
		limit = 25 << 20
	}
	callCtx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()
	stream, err := client.DownloadMedia(callCtx, &connectorv1.DownloadMediaRequest{
		MediaRef: &connectorv1.MediaRef{MediaId: mediaID},
	})
	if err != nil {
		return nil, media.Metadata{}, toolErrorFromGRPC(err)
	}
	var buffer bytes.Buffer
	meta := media.Metadata{MediaID: mediaID}
	first := true
	for {
		response, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, media.Metadata{}, toolErrorFromGRPC(err)
		}
		if first {
			meta.MIMEType = strings.ToLower(response.GetMimeType())
			meta.FileName = response.GetFileName()
			meta.SizeBytes = int64(response.GetSizeBytes()) //nolint:gosec // connector metadata is bounded
			first = false
		}
		chunk := response.GetData()
		if int64(buffer.Len()+len(chunk)) > limit {
			return nil, media.Metadata{}, invalidArgumentReason("download_too_large",
				fmt.Sprintf("media exceeds the %d byte download limit", limit))
		}
		_, _ = buffer.Write(chunk)
	}
	if buffer.Len() == 0 {
		return nil, media.Metadata{}, newToolError(codeNotFound, "media is empty or unavailable")
	}
	meta.SizeBytes = int64(buffer.Len())
	if t.media != nil {
		if err := t.media.Put(mediaID, meta, buffer.Bytes()); err != nil {
			t.logger.Warn("media cache write failed", "error", err)
		}
	}
	return buffer.Bytes(), meta, nil
}

func (t *tools) clientForMedia(mediaID string) (connectorv1.ConnectorServiceClient, error) {
	chatID, _, ok := strings.Cut(mediaID, "#")
	if !ok || chatID == "" {
		return nil, invalidArgument("media_id is malformed")
	}
	return t.clientForChat(chatID)
}

func (t *tools) requireMediaRead(ctx context.Context, req *mcp.CallToolRequest) error {
	if err := auth.CheckScope(ctx, req, auth.ScopeMedia); err != nil {
		return newToolError(codePermissionDenied, "token lacks required scope "+auth.ScopeMedia)
	}
	if decision := t.snapshot().AllowRead(); decision.Action == policy.ActionDeny {
		return policyDenied(decision.Reason, "reads are denied by the gateway policy")
	}
	return nil
}

func isInlineImage(mimeType string) bool {
	switch strings.ToLower(mimeType) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func mediaKindFromString(value string) (connectorv1.MessageKind, string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "image":
		return connectorv1.MessageKind_MESSAGE_KIND_IMAGE, "image", nil
	case "audio":
		return connectorv1.MessageKind_MESSAGE_KIND_AUDIO, "audio", nil
	case "video":
		return connectorv1.MessageKind_MESSAGE_KIND_VIDEO, "video", nil
	case "document":
		return connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT, "document", nil
	default:
		return connectorv1.MessageKind_MESSAGE_KIND_UNSPECIFIED, "", invalidArgument("kind must be one of image, audio, video or document")
	}
}

func decodeMediaBase64(raw string, maxBytes int64) ([]byte, error) {
	if raw == "" {
		return nil, invalidArgument("data is required")
	}
	if int64(len(raw)) > maxBytes*4/3+8 {
		return nil, invalidArgumentReason("upload_too_large", "media data exceeds the configured upload limit")
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(raw)
	}
	if err != nil {
		return nil, invalidArgumentReason("invalid_base64", "data must be base64 encoded")
	}
	if int64(len(decoded)) == 0 {
		return nil, invalidArgument("media data is empty")
	}
	if int64(len(decoded)) > maxBytes {
		return nil, invalidArgumentReason("upload_too_large", "media data exceeds the configured upload limit")
	}
	return decoded, nil
}

func normalizeMediaMIME(kind, mimeType, fileName string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(mimeType))
	if value == "" && fileName != "" {
		value = mime.TypeByExtension(strings.ToLower(fileExt(fileName)))
	}
	if parsed, _, err := mime.ParseMediaType(value); err == nil {
		value = parsed
	}
	if value == "" {
		value = "application/octet-stream"
	}
	switch kind {
	case "image":
		if !strings.HasPrefix(value, "image/") {
			return "", invalidArgument("an image send requires an image MIME type")
		}
	case "audio":
		if !strings.HasPrefix(value, "audio/") {
			return "", invalidArgument("an audio send requires an audio MIME type")
		}
	case "video":
		if !strings.HasPrefix(value, "video/") {
			return "", invalidArgument("a video send requires a video MIME type")
		}
	}
	return value, nil
}

func fileExt(name string) string {
	if index := strings.LastIndex(name, "."); index >= 0 {
		return name[index:]
	}
	return ""
}

func (t *tools) sendMedia(ctx context.Context, req *mcp.CallToolRequest, in sendMediaInput) (*mcp.CallToolResult, sendMediaOutput, error) {
	kindValue, kindName, err := mediaKindFromString(in.Kind)
	if err != nil {
		return nil, sendMediaOutput{}, err
	}
	mimeType, err := normalizeMediaMIME(kindName, in.MIMEType, in.FileName)
	if err != nil {
		return nil, sendMediaOutput{}, err
	}
	if in.Voice && kindName != "audio" {
		return nil, sendMediaOutput{}, invalidArgument("voice is only valid for audio sends")
	}
	if len(in.Caption) > maxMediaCaptionLen {
		return nil, sendMediaOutput{}, invalidArgument("caption is too long")
	}
	accountID, _ := connector.AccountIDFromChatID(strings.TrimSpace(in.ChatID))
	args := sendMediaArgs{
		ChatID:         strings.TrimSpace(in.ChatID),
		Kind:           kindName,
		MIMEType:       mimeType,
		FileName:       in.FileName,
		Voice:          in.Voice,
		ReplyToID:      in.ReplyToID,
		IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
		CaptionLength:  len([]rune(in.Caption)),
	}
	if err := requireSend(ctx, req); err != nil {
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, args.preview(), asToolError(err))
		return nil, sendMediaOutput{}, asToolError(err)
	}
	if args.ChatID == "" {
		return nil, sendMediaOutput{}, invalidArgument("chat_id is required")
	}
	if args.IdempotencyKey != "" {
		if toolErr := validateIdempotencyKey(args.IdempotencyKey); toolErr != nil {
			return nil, sendMediaOutput{}, toolErr
		}
	}

	uploadLimit := t.mediaConfig.UploadMaxBytes
	if uploadLimit <= 0 {
		uploadLimit = 25 << 20
	}
	entry, ok := t.connectors.Lookup(accountID)
	if !ok {
		return nil, sendMediaOutput{}, newToolError(codeNotFound, "account is not configured")
	}
	info, err := t.describe(ctx, entry)
	if err != nil {
		return nil, sendMediaOutput{}, toolErrorFromGRPC(err)
	}
	capabilityLimit := int64(info.GetCapabilities().GetMaxUploadMb()) << 20
	if capabilityLimit <= 0 {
		return nil, sendMediaOutput{}, newToolError(codeCapability, "account does not support media upload")
	}
	if uploadLimit > capabilityLimit {
		uploadLimit = capabilityLimit
	}
	data, toolErr := decodeMediaBase64(in.Data, uploadLimit)
	if toolErr != nil {
		return nil, sendMediaOutput{}, toolErr
	}
	args.MediaHash = hashBytes(data)
	args.SizeBytes = len(data)

	client, err := t.clientForAccount(accountID)
	if err != nil {
		return nil, sendMediaOutput{}, err
	}
	snapshot := t.snapshot()
	kind, err := t.chatKind(ctx, client, args.ChatID, snapshot)
	if err != nil {
		return nil, sendMediaOutput{}, err
	}
	decision := snapshot.DecideSend(policy.SendRequest{
		AccountID: accountID,
		ChatID:    args.ChatID,
		Kind:      kind,
		Now:       t.now(),
	})
	preview := args.preview()

	switch decision.Action {
	case policy.ActionDeny:
		toolErr := policyDenied(decision.Reason, "sending is denied by the gateway policy")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, sendMediaOutput{}, toolErr
	case policy.ActionConfirm:
		result, resolvedKey, toolErr := t.confirmMediaSend(ctx, req, args, in, accountID)
		if toolErr != nil {
			return nil, sendMediaOutput{}, toolErr
		}
		if result != nil {
			return result, sendMediaOutput{}, nil
		}
		args.IdempotencyKey = resolvedKey
	}

	if args.IdempotencyKey == "" {
		args.IdempotencyKey, err = newIdempotencyKey()
		if err != nil {
			return nil, sendMediaOutput{}, newToolError(codeInternal, "could not generate idempotency key")
		}
	}
	if t.limits != nil {
		if err := t.limits.Reserve(ctx, snapshot.Limits, accountID, args.ChatID, args.IdempotencyKey); err != nil {
			toolErr := limitToolError(err)
			t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
			return nil, sendMediaOutput{}, toolErr
		}
	}
	if err := t.recordAudit(ctx, req, "send_media", accountID, args.ChatID, audit.OutcomeAllowed, "", args, preview); err != nil {
		t.logger.Error("audit log unavailable; refusing media send", "error", err)
		return nil, sendMediaOutput{}, newToolError(codeInternal, "audit log is unavailable; send refused")
	}

	callCtx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()
	response, err := client.Send(callCtx, &connectorv1.SendRequest{
		AccountId:      accountID,
		ChatId:         args.ChatID,
		IdempotencyKey: args.IdempotencyKey,
		ReplyToId:      args.ReplyToID,
		Content: &connectorv1.SendRequest_Media{Media: &connectorv1.MediaContent{
			Kind:     kindValue,
			Data:     data,
			MimeType: mimeType,
			FileName: args.FileName,
			Caption:  in.Caption,
			Voice:    in.Voice,
		}},
	})
	if err != nil {
		toolErr := toolErrorFromGRPC(err)
		if recordErr := t.recordAudit(ctx, req, "send_media", accountID, args.ChatID, audit.OutcomeError, toolErr.Code, args, preview); recordErr != nil {
			t.logger.Error("audit log unavailable after connector error", "error", recordErr)
		}
		return nil, sendMediaOutput{}, toolErr
	}
	result := response.GetResult()
	if result == nil {
		return nil, sendMediaOutput{}, newToolError(codeInternal, "connector returned no send result")
	}
	output := sendMediaOutput{
		MessageID: result.GetMessageId(),
		Timestamp: optionalTime(result.GetTimestamp()),
		Kind:      kindName,
		SizeBytes: len(data),
	}
	summary := fmt.Sprintf("sent %s to %s (%d bytes)", kindName, args.ChatID, len(data))
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}}, output, nil
}

func (t *tools) confirmMediaSend(ctx context.Context, req *mcp.CallToolRequest, args sendMediaArgs, in sendMediaInput, accountID string) (*mcp.CallToolResult, string, *ToolError) {
	var responses mcp.InputResponseMap
	var state string
	if req.Params != nil {
		responses = req.Params.InputResponses
		state = req.Params.RequestState
	}
	pending := pendingSend{
		Tool:           confirmationMedia,
		TokenID:        auditTokenID(ctx, req),
		AccountID:      accountID,
		ChatID:         args.ChatID,
		MediaHash:      args.MediaHash,
		MediaSize:      int64(args.SizeBytes),
		MediaKind:      args.Kind,
		MediaMIME:      args.MIMEType,
		MediaFileName:  args.FileName,
		CaptionHash:    hashText(in.Caption),
		ReplyToID:      args.ReplyToID,
		IdempotencyKey: args.IdempotencyKey,
	}
	preview := args.preview()

	if len(responses) == 0 {
		if state != "" {
			toolErr := invalidArgumentReason("confirmation_state", "request_state was provided without input responses")
			t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
			return nil, "", toolErr
		}
		if t.confirmations == nil {
			toolErr := policyDenied("confirmation_unavailable", "human confirmation is required but not configured")
			t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
			return nil, "", toolErr
		}
		if pending.IdempotencyKey == "" {
			key, err := newIdempotencyKey()
			if err != nil {
				return nil, "", newToolError(codeInternal, "could not generate idempotency key")
			}
			pending.IdempotencyKey = key
			args.IdempotencyKey = key
		}
		signed, err := t.confirmations.sign(pending)
		if err != nil {
			return nil, "", newToolError(codeInternal, "could not sign confirmation state")
		}
		preview["confirmation_required"] = true
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview,
			&ToolError{Code: "confirmation_required", Message: "human confirmation is required"})
		return &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{
				confirmationResponse: &mcp.ElicitParams{
					Message:         mediaConfirmationMessage(args, in.Caption),
					RequestedSchema: confirmationSchema(),
				},
			},
			RequestState: signed,
		}, "", nil
	}

	if t.confirmations == nil {
		toolErr := policyDenied("confirmation_unavailable", "human confirmation is required but not configured")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	}
	verified, err := t.confirmations.verify(state)
	if err != nil {
		toolErr := invalidArgumentReason("confirmation_state", "confirmation state is invalid or expired")
		if errors.Is(err, ErrConfirmationExpired) {
			toolErr = invalidArgumentReason("confirmation_expired", "confirmation has expired; call the tool again")
		}
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	}
	if args.IdempotencyKey == "" {
		args.IdempotencyKey = verified.IdempotencyKey
	}
	pending.IdempotencyKey = args.IdempotencyKey
	if verified.Tool != confirmationMedia ||
		verified.TokenID != pending.TokenID ||
		verified.AccountID != pending.AccountID ||
		verified.ChatID != pending.ChatID ||
		verified.MediaHash != pending.MediaHash ||
		verified.MediaSize != pending.MediaSize ||
		verified.MediaKind != pending.MediaKind ||
		verified.MediaMIME != pending.MediaMIME ||
		verified.MediaFileName != pending.MediaFileName ||
		verified.CaptionHash != pending.CaptionHash ||
		verified.ReplyToID != pending.ReplyToID ||
		verified.IdempotencyKey != pending.IdempotencyKey {
		toolErr := invalidArgumentReason("confirmation_mismatch", "the confirmed action does not match this request")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	}
	response, ok := responses[confirmationResponse].(*mcp.ElicitResult)
	if !ok {
		toolErr := invalidArgumentReason("confirmation_response", "the confirmation response is malformed")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	}
	switch response.Action {
	case "accept":
		confirmed, _ := response.Content["confirm"].(bool)
		if !confirmed {
			toolErr := policyDenied("confirmation_declined", "the user declined the send")
			t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
			return nil, "", toolErr
		}
		return nil, args.IdempotencyKey, nil
	case "decline":
		toolErr := policyDenied("confirmation_declined", "the user declined the send")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	case "cancel":
		toolErr := newToolError(codeCanceled, "the user canceled the confirmation")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	default:
		toolErr := invalidArgumentReason("confirmation_response", "the confirmation response has an unknown action")
		t.recordDenied(ctx, req, "send_media", accountID, args.ChatID, args, preview, toolErr)
		return nil, "", toolErr
	}
}

func mediaConfirmationMessage(args sendMediaArgs, caption string) string {
	preview := []rune(caption)
	if len(preview) > 500 {
		preview = append(preview[:500], '\u2026')
	}
	message := fmt.Sprintf("The agent wants to send a %s (%d bytes, %s) to %s.",
		args.Kind, args.SizeBytes, args.MIMEType, args.ChatID)
	if args.FileName != "" {
		message += fmt.Sprintf("\nFile: %s", args.FileName)
	}
	if len(preview) > 0 {
		message += fmt.Sprintf("\n\n--- caption ---\n%s\n--- end caption ---", string(preview))
	}
	return message + "\n\nAllow this send?"
}

func hashBytes(data []byte) string {
	return hashText(string(data))
}

func parseMediaURI(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "messaging" || parsed.Host != "media" {
		return "", false
	}
	value := strings.TrimPrefix(parsed.Path, "/")
	if decoded, err := url.PathUnescape(value); err == nil {
		value = decoded
	}
	if value == "" || len(value) > maxMediaIDLength {
		return "", false
	}
	return value, true
}
