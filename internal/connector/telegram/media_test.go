package telegram

import (
	"testing"

	"github.com/gotd/td/tg"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestSplitMediaID(t *testing.T) {
	chatID, messageID := splitMediaID("tg:personal:user:123#456#media")
	if chatID != "tg:personal:user:123" {
		t.Fatalf("chat id = %q", chatID)
	}
	if messageID != "tg:personal:user:123#456" {
		t.Fatalf("message id = %q", messageID)
	}
	if chatID, messageID := splitMediaID("bad"); chatID != "" || messageID != "" {
		t.Fatalf("bad media id = %q %q", chatID, messageID)
	}
}

func TestBuildInputMedia(t *testing.T) {
	file := &tg.InputFile{ID: 1, Parts: 1, Name: "x"}
	image := buildInputMedia(connectorv1.MessageKind_MESSAGE_KIND_IMAGE,
		&connectorv1.MediaContent{MimeType: "image/jpeg"}, "x.jpg", file)
	if _, ok := image.(*tg.InputMediaUploadedPhoto); !ok {
		t.Fatalf("image media = %T", image)
	}
	document := buildInputMedia(connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT,
		&connectorv1.MediaContent{MimeType: "application/pdf"}, "x.pdf", file)
	uploaded, ok := document.(*tg.InputMediaUploadedDocument)
	if !ok || !uploaded.ForceFile || uploaded.MimeType != "application/pdf" {
		t.Fatalf("document media = %+v", document)
	}
	audio := buildInputMedia(connectorv1.MessageKind_MESSAGE_KIND_AUDIO,
		&connectorv1.MediaContent{MimeType: "audio/ogg", Voice: true}, "x.ogg", file)
	uploadedAudio, ok := audio.(*tg.InputMediaUploadedDocument)
	if !ok || len(uploadedAudio.Attributes) != 2 {
		t.Fatalf("audio media = %+v", audio)
	}
	attribute, ok := uploadedAudio.Attributes[0].(*tg.DocumentAttributeAudio)
	if !ok || !attribute.Voice {
		t.Fatalf("audio attribute = %+v", uploadedAudio.Attributes[0])
	}
}

func TestContactPageBounds(t *testing.T) {
	start, end, err := contactPageBounds(10, "", 25)
	if err != nil || start != 0 || end != 10 {
		t.Fatalf("bounds = %d %d %v", start, end, err)
	}
	if token := contactNextToken(10, 25); token != "o:10" {
		t.Fatalf("token = %q", token)
	}
	start, end, err = contactPageBounds(10, "o:20", 25)
	if err != nil || start != 20 || end != 25 {
		t.Fatalf("second bounds = %d %d %v", start, end, err)
	}
}
