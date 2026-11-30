package telegram

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/gotd/td/tg"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func normalizerForTest() *normalizer {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return newNormalizer("tg:personal", nil, logger)
}

func TestNormalizeDirectMessage(t *testing.T) {
	n := normalizerForTest()
	n.setSelfID(7)
	msg := &tg.Message{
		ID:      10,
		PeerID:  &tg.PeerUser{UserID: 42},
		FromID:  &tg.PeerUser{UserID: 42},
		Date:    100,
		Message: "hello",
	}
	got, err := n.normalizeMessage(msg)
	if err != nil || got == nil {
		t.Fatalf("normalize: %v, %v", got, err)
	}
	if got.GetId() != "tg:personal:user:42#10" || got.GetChatId() != "tg:personal:user:42" {
		t.Fatalf("message = %+v", got)
	}
	if got.GetSenderId() != "tg:personal:user:42" || got.GetDirection() != connectorv1.Direction_DIRECTION_INCOMING {
		t.Fatalf("sender/direction = %q, %v", got.GetSenderId(), got.GetDirection())
	}
	if got.GetKind() != connectorv1.MessageKind_MESSAGE_KIND_TEXT || got.GetText() != "hello" {
		t.Fatalf("kind/text = %v, %q", got.GetKind(), got.GetText())
	}
	var raw map[string]any
	if err := json.Unmarshal(got.GetRaw(), &raw); err != nil {
		t.Fatalf("raw json: %v", err)
	}
	if _, exists := raw["text"]; exists {
		t.Fatalf("raw metadata leaked text: %s", got.GetRaw())
	}
}

func TestNormalizeOutgoingReplyEdit(t *testing.T) {
	n := normalizerForTest()
	n.setSelfID(7)
	reply := &tg.MessageReplyHeader{}
	reply.SetReplyToMsgID(10)
	msg := &tg.Message{
		ID:       11,
		Out:      true,
		PeerID:   &tg.PeerChannel{ChannelID: 9},
		Date:     100,
		EditDate: 200,
		Message:  "edited",
		Media:    &tg.MessageMediaDocument{Document: &tg.Document{ID: 5, MimeType: "video/mp4", Size: 10, Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{}}}},
	}
	msg.SetReplyTo(reply)
	got, err := n.normalizeMessage(msg)
	if err != nil || got == nil {
		t.Fatalf("normalize: %v", err)
	}
	if got.GetDirection() != connectorv1.Direction_DIRECTION_OUTGOING {
		t.Fatalf("direction = %v", got.GetDirection())
	}
	if got.GetSenderId() != "tg:personal:user:7" {
		t.Fatalf("sender = %q", got.GetSenderId())
	}
	if got.GetReplyToId() != "tg:personal:channel:9#10" {
		t.Fatalf("reply = %q", got.GetReplyToId())
	}
	if got.GetEditedAt() == nil {
		t.Fatal("edited timestamp missing")
	}
	if got.GetKind() != connectorv1.MessageKind_MESSAGE_KIND_VIDEO {
		t.Fatalf("kind = %v", got.GetKind())
	}
	if got.GetMediaRef() == nil || got.GetMediaRef().GetMimeType() != "video/mp4" {
		t.Fatalf("media = %+v", got.GetMediaRef())
	}
}

func TestNormalizeServiceAndEmpty(t *testing.T) {
	n := normalizerForTest()
	service := &tg.MessageService{ID: 1, PeerID: &tg.PeerUser{UserID: 42}, Date: 100}
	got, err := n.normalizeMessage(service)
	if err != nil || got == nil || got.GetKind() != connectorv1.MessageKind_MESSAGE_KIND_SYSTEM {
		t.Fatalf("service = %+v, %v", got, err)
	}
	empty, err := n.normalizeMessage(&tg.MessageEmpty{})
	if err != nil || empty != nil {
		t.Fatalf("empty = %+v, %v", empty, err)
	}
}

func TestMessageKindMapping(t *testing.T) {
	cases := []struct {
		media tg.MessageMediaClass
		want  connectorv1.MessageKind
	}{
		{nil, connectorv1.MessageKind_MESSAGE_KIND_TEXT},
		{&tg.MessageMediaPhoto{}, connectorv1.MessageKind_MESSAGE_KIND_IMAGE},
		{&tg.MessageMediaGeo{}, connectorv1.MessageKind_MESSAGE_KIND_LOCATION},
		{&tg.MessageMediaContact{}, connectorv1.MessageKind_MESSAGE_KIND_CONTACT},
		{&tg.MessageMediaPoll{}, connectorv1.MessageKind_MESSAGE_KIND_POLL},
		{&tg.MessageMediaDocument{Document: &tg.Document{Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeSticker{}}}}, connectorv1.MessageKind_MESSAGE_KIND_STICKER},
		{&tg.MessageMediaDocument{Document: &tg.Document{Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{}}}}, connectorv1.MessageKind_MESSAGE_KIND_AUDIO},
		{&tg.MessageMediaDocument{Document: &tg.Document{}}, connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT},
	}
	for _, tc := range cases {
		if got := messageKind(tc.media); got != tc.want {
			t.Errorf("messageKind(%T) = %v, want %v", tc.media, got, tc.want)
		}
	}
}

func TestDeleteChatResolution(t *testing.T) {
	n := normalizerForTest()
	chat := ChatRef{AccountID: "tg:personal", Kind: peerKindUser, ID: 42}
	n.remember(chat, 100)
	if got, ok := n.resolveDeletedChat(0, 100); !ok || got != chat {
		t.Fatalf("resolve = %+v, %v", got, ok)
	}
	if got, ok := n.resolveDeletedChat(9, 100); !ok || got.Kind != peerKindChannel || got.ID != 9 {
		t.Fatalf("channel resolve = %+v, %v", got, ok)
	}
	if _, ok := n.resolveDeletedChat(0, 999); ok {
		t.Fatal("unknown private delete resolved")
	}
}
