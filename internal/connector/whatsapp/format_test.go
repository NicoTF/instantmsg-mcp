package whatsapp

import (
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestMarkdownToWhatsApp(t *testing.T) {
	tests := map[string]string{
		"**bold**":                    "*bold*",
		"__bold__":                    "*bold*",
		"*italic*":                    "_italic_",
		"~~strike~~":                  "~strike~",
		"`code`":                      "```code```",
		"[docs](https://example.com)": "docs (https://example.com)",
		"# Title":                     "*Title*",
		"- item":                      "• item",
		"+ keep":                      "+ keep",
		"**bold** and *italic*":       "*bold* and _italic_",
		"plain text":                  "plain text",
		"keep [x] brackets":           "keep [x] brackets",
		"already *whatsapp* bold?":    "already _whatsapp_ bold?",
		"* not a list":                "• not a list",
	}
	for input, want := range tests {
		if got := markdownToWhatsApp(input); got != want {
			t.Fatalf("markdownToWhatsApp(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNormalizeOutgoingText(t *testing.T) {
	body, err := normalizeOutgoingText("**hi**", connectorv1.Formatting_FORMATTING_MARKDOWN)
	if err != nil || body != "*hi*" {
		t.Fatalf("markdown body = %q, %v", body, err)
	}
	body, err = normalizeOutgoingText("**hi**", connectorv1.Formatting_FORMATTING_WHATSAPP)
	if err != nil || body != "**hi**" {
		t.Fatalf("whatsapp body = %q, %v", body, err)
	}
	body, err = normalizeOutgoingText("*hi*", connectorv1.Formatting_FORMATTING_UNSPECIFIED)
	if err != nil || body != "*hi*" {
		t.Fatalf("plain body = %q, %v", body, err)
	}
	if _, err := normalizeOutgoingText("   ", connectorv1.Formatting_FORMATTING_UNSPECIFIED); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty body error = %v", err)
	}
	if _, err := normalizeOutgoingText(strings.Repeat("a", maxTextBytes+1), connectorv1.Formatting_FORMATTING_UNSPECIFIED); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("oversized body error = %v", err)
	}
	if _, err := normalizeOutgoingText("hi", connectorv1.Formatting_FORMATTING_HTML); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("html error = %v", err)
	}
}

func TestResolveMentions(t *testing.T) {
	accountID := "wa:main"
	user := testJID(t, "393331234567@s.whatsapp.net")
	body := "hello @" + user.User

	mentions, err := resolveMentions(accountID, body, []string{ContactID(accountID, user)})
	if err != nil || len(mentions) != 1 || mentions[0] != user {
		t.Fatalf("mentions = %v, %v", mentions, err)
	}
	if _, err := resolveMentions(accountID, "no mention", []string{ContactID(accountID, user)}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing mention error = %v", err)
	}
	if _, err := resolveMentions(accountID, body, []string{"wa:main:not-a-jid"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid mention error = %v", err)
	}
	if _, err := resolveMentions(accountID, body, []string{"tg:main:user:1"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("foreign mention error = %v", err)
	}
	group := testJID(t, "120363000000000000@g.us")
	if _, err := resolveMentions(accountID, "@120363000000000000", []string{ContactID(accountID, group)}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("group mention error = %v", err)
	}
}

func TestBuildTextMessage(t *testing.T) {
	plain := buildTextMessage("hello", nil, replyInfo{})
	if plain.GetConversation() != "hello" || plain.GetExtendedTextMessage() != nil {
		t.Fatalf("plain message = %v", plain)
	}

	user := testJID(t, "393331234567@s.whatsapp.net")
	message := buildTextMessage("hi @393331234567", []types.JID{user}, replyInfo{
		StanzaID:    "QUOTED",
		Participant: "393339999999@s.whatsapp.net",
	})
	extended := message.GetExtendedTextMessage()
	if extended == nil || extended.GetText() != "hi @393331234567" {
		t.Fatalf("extended message = %v", message)
	}
	if extended.GetContextInfo().GetStanzaID() != "QUOTED" ||
		extended.GetContextInfo().GetParticipant() != "393339999999@s.whatsapp.net" {
		t.Fatalf("context info = %v", extended.GetContextInfo())
	}
	if len(extended.GetContextInfo().GetMentionedJID()) != 1 ||
		extended.GetContextInfo().GetMentionedJID()[0] != user.String() {
		t.Fatalf("mentions = %v", extended.GetContextInfo().GetMentionedJID())
	}
}
