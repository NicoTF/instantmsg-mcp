package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func testMessage(t *testing.T, message *waE2E.Message) *events.Message {
	t.Helper()
	jid := testJID(t, "393331234567@s.whatsapp.net")
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: jid, Sender: jid},
			ID:            "MSG1",
			Timestamp:     time.Unix(1700000000, 0).UTC(),
		},
		Message: message,
	}
}

func TestParseContentText(t *testing.T) {
	evt := testMessage(t, &waE2E.Message{Conversation: proto.String("hello")})
	content, ok := parseContent(evt)
	if !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_TEXT || content.Text != "hello" {
		t.Fatalf("content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("reply body"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("QUOTED")},
	}})
	content, ok = parseContent(evt)
	if !ok || content.Text != "reply body" || content.ReplyToNative != "QUOTED" {
		t.Fatalf("extended content = %+v, ok = %v", content, ok)
	}
}

func TestParseContentMedia(t *testing.T) {
	evt := testMessage(t, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("photo"),
		Mimetype:   proto.String("image/jpeg"),
		FileLength: proto.Uint64(1234),
	}})
	content, ok := parseContent(evt)
	if !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_IMAGE || content.Text != "photo" {
		t.Fatalf("image content = %+v, ok = %v", content, ok)
	}
	if content.Media == nil || content.Media.MimeType != "image/jpeg" || content.Media.SizeBytes != 1234 {
		t.Fatalf("image media = %+v", content.Media)
	}

	evt = testMessage(t, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		Mimetype:   proto.String("audio/ogg"),
		FileLength: proto.Uint64(99),
		PTT:        proto.Bool(true),
	}})
	content, ok = parseContent(evt)
	if !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_AUDIO || content.Media == nil || !content.Media.Voice {
		t.Fatalf("audio content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Caption:    proto.String("doc"),
		Mimetype:   proto.String("application/pdf"),
		FileName:   proto.String("report.pdf"),
		FileLength: proto.Uint64(555),
	}})
	content, ok = parseContent(evt)
	if !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT ||
		content.Media == nil || content.Media.FileName != "report.pdf" {
		t.Fatalf("document content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp")}})
	if content, ok := parseContent(evt); !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_STICKER {
		t.Fatalf("sticker content = %+v, ok = %v", content, ok)
	}
}

func TestParseContentSpecial(t *testing.T) {
	evt := testMessage(t, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:  &waCommon.MessageKey{ID: proto.String("TARGET")},
		Text: proto.String("👍"),
	}})
	content, ok := parseContent(evt)
	if !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_REACTION ||
		content.Text != "👍" || content.ReactionTarget != "TARGET" {
		t.Fatalf("reaction content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:  &waCommon.MessageKey{ID: proto.String("TARGET")},
		Text: proto.String(""),
	}})
	if _, ok := parseContent(evt); ok {
		t.Fatal("empty reaction was parsed as content")
	}

	evt = testMessage(t, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  &waCommon.MessageKey{ID: proto.String("REVOKED")},
	}})
	content, ok = parseContent(evt)
	if !ok || content.RevokeTarget != "REVOKED" {
		t.Fatalf("revoke content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_APP_STATE_SYNC_KEY_SHARE.Enum(),
	}})
	if _, ok := parseContent(evt); ok {
		t.Fatal("app state protocol message was parsed as content")
	}

	evt = testMessage(t, &waE2E.Message{Conversation: proto.String("edited")})
	evt.IsEdit = true
	content, ok = parseContent(evt)
	if !ok || !content.IsEdit {
		t.Fatalf("edit content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{
		Name: proto.String("Lunch?"),
	}})
	if content, ok := parseContent(evt); !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_POLL || content.Text != "Lunch?" {
		t.Fatalf("poll content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{LocationMessage: &waE2E.LocationMessage{Name: proto.String("Office")}})
	if content, ok := parseContent(evt); !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_LOCATION {
		t.Fatalf("location content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{ContactMessage: &waE2E.ContactMessage{DisplayName: proto.String("Bob")}})
	if content, ok := parseContent(evt); !ok || content.Kind != connectorv1.MessageKind_MESSAGE_KIND_CONTACT {
		t.Fatalf("contact content = %+v, ok = %v", content, ok)
	}

	evt = testMessage(t, &waE2E.Message{})
	if _, ok := parseContent(evt); ok {
		t.Fatal("empty message was parsed as content")
	}
	if _, ok := parseContent(nil); ok {
		t.Fatal("nil event was parsed as content")
	}
}
