package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHashArgsIsStable(t *testing.T) {
	args := map[string]any{"chat_id": "wa:main:alice", "text": "hello"}
	first, err := HashArgs(args)
	if err != nil {
		t.Fatalf("HashArgs: %v", err)
	}
	second, err := HashArgs(map[string]any{"text": "hello", "chat_id": "wa:main:alice"})
	if err != nil {
		t.Fatalf("HashArgs: %v", err)
	}
	if first != second {
		t.Fatalf("hash is not deterministic: %s != %s", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("hash = %q", first)
	}
	other, err := HashArgs(map[string]any{"chat_id": "wa:main:alice", "text": "bye"})
	if err != nil {
		t.Fatalf("HashArgs: %v", err)
	}
	if first == other {
		t.Fatal("hash ignores the message text")
	}
}

func TestPreviewRedactsText(t *testing.T) {
	preview := Preview(map[string]any{"chat_id": "wa:main:alice", "text_length": 5})
	var decoded map[string]any
	if err := json.Unmarshal(preview, &decoded); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if _, exists := decoded["text"]; exists {
		t.Fatal("preview must not contain message text")
	}
	if strings.Contains(string(preview), "secret") {
		t.Fatal("unexpected content in preview")
	}
}
