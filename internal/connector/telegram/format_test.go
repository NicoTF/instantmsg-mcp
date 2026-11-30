package telegram

import (
	"context"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestFormatOutgoingPlain(t *testing.T) {
	text, entities, err := formatOutgoing(context.Background(), nil, "*not bold*", connectorv1.Formatting_FORMATTING_UNSPECIFIED, nil)
	if err != nil {
		t.Fatalf("format: %v", err)
	}
	if text != "*not bold*" || len(entities) != 0 {
		t.Fatalf("plain = %q, %+v", text, entities)
	}
}

func TestFormatOutgoingMarkdown(t *testing.T) {
	text, entities, err := formatOutgoing(context.Background(), nil, "**bold** and *italic*", connectorv1.Formatting_FORMATTING_MARKDOWN, nil)
	if err != nil {
		t.Fatalf("format: %v", err)
	}
	if text != "bold and italic" || len(entities) < 2 {
		t.Fatalf("markdown = %q, %+v", text, entities)
	}
	if _, ok := entities[0].(*tg.MessageEntityBold); !ok {
		t.Fatalf("first entity = %T", entities[0])
	}
}

func TestFormatOutgoingErrors(t *testing.T) {
	if _, _, err := formatOutgoing(context.Background(), nil, "", connectorv1.Formatting_FORMATTING_UNSPECIFIED, nil); err == nil {
		t.Fatal("empty text succeeded")
	}
	if _, _, err := formatOutgoing(context.Background(), nil, "hello", connectorv1.Formatting_FORMATTING_UNSPECIFIED, []string{"1"}); err == nil {
		t.Fatal("mention ids succeeded")
	}
	if _, _, err := formatOutgoing(context.Background(), nil, strings.Repeat("a", maxMessageUTF16Units+1), connectorv1.Formatting_FORMATTING_UNSPECIFIED, nil); err == nil {
		t.Fatal("oversized text succeeded")
	}
}
