package whatsapp

import (
	"regexp"
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// maxTextBytes is the WhatsApp text limit.
const maxTextBytes = 65536

var (
	boldMarkdownPattern   = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	boldUnderscorePattern = regexp.MustCompile(`__([^_\n]+)__`)
	italicMarkdownPattern = regexp.MustCompile(`\*([^*\n]+)\*`)
	strikePattern         = regexp.MustCompile(`~~([^~\n]+)~~`)
	inlineCodePattern     = regexp.MustCompile("`([^`\\n]+)`")
	linkPattern           = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)
	headingPattern        = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	listPattern           = regexp.MustCompile(`(?m)^(\s*)[-*]\s+`)
	boldPlaceholder       = regexp.MustCompile("\x00b(\\d+)\x00")
	codePlaceholder       = regexp.MustCompile("\x00c(\\d+)\x00")
)

// markdownToWhatsApp converts the Markdown subset an agent usually emits into
// the WhatsApp markup syntax. Unsupported constructs are left untouched.
func markdownToWhatsApp(body string) string {
	var bold, code []string
	protectBold := func(match string) string {
		inner := strings.Trim(match, "*_")
		bold = append(bold, "*"+inner+"*")
		return "\x00b" + strconv.Itoa(len(bold)-1) + "\x00"
	}
	stashCode := func(match string) string {
		code = append(code, match)
		return "\x00c" + strconv.Itoa(len(code)-1) + "\x00"
	}

	// Code spans are protected first: their content must not be formatted.
	body = inlineCodePattern.ReplaceAllStringFunc(body, func(match string) string {
		inner := strings.Trim(match, "`")
		return stashCode("```" + inner + "```")
	})
	body = linkPattern.ReplaceAllString(body, "$1 ($2)")
	body = listPattern.ReplaceAllString(body, "$1• ")
	body = strikePattern.ReplaceAllString(body, "~$1~")
	body = boldMarkdownPattern.ReplaceAllStringFunc(body, protectBold)
	body = boldUnderscorePattern.ReplaceAllStringFunc(body, protectBold)
	body = italicMarkdownPattern.ReplaceAllString(body, "_${1}_")
	body = headingPattern.ReplaceAllStringFunc(body, func(match string) string {
		title := strings.TrimSpace(strings.TrimLeft(match, "#"))
		return protectBold("*" + title + "*")
	})
	body = boldPlaceholder.ReplaceAllStringFunc(body, func(match string) string {
		index, err := strconv.Atoi(match[2 : len(match)-1])
		if err != nil || index < 0 || index >= len(bold) {
			return match
		}
		return bold[index]
	})
	body = codePlaceholder.ReplaceAllStringFunc(body, func(match string) string {
		index, err := strconv.Atoi(match[2 : len(match)-1])
		if err != nil || index < 0 || index >= len(code) {
			return match
		}
		return code[index]
	})
	return body
}

// normalizeOutgoingText validates and converts the body according to the
// requested formatting.
func normalizeOutgoingText(body string, formatting connectorv1.Formatting) (string, error) {
	switch formatting {
	case connectorv1.Formatting_FORMATTING_UNSPECIFIED, connectorv1.Formatting_FORMATTING_WHATSAPP:
	case connectorv1.Formatting_FORMATTING_MARKDOWN:
		body = markdownToWhatsApp(body)
	default:
		return "", capabilityUnsupported("requested formatting is not supported")
	}
	if strings.TrimSpace(body) == "" {
		return "", invalidArgument("text must not be empty")
	}
	if len(body) > maxTextBytes {
		return "", invalidArgument("text is too long")
	}
	return body, nil
}

// resolveMentions validates mention ids and returns their WhatsApp JIDs. The
// body must contain the literal @<user> token for every mention.
func resolveMentions(accountID, body string, rawIDs []string) ([]types.JID, error) {
	if len(rawIDs) == 0 {
		return nil, nil
	}
	mentions := make([]types.JID, 0, len(rawIDs))
	seen := make(map[types.JID]struct{}, len(rawIDs))
	for _, raw := range rawIDs {
		jid, err := ParseContactID(accountID, strings.TrimSpace(raw))
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
		if _, exists := seen[jid]; exists {
			continue
		}
		if !strings.Contains(body, "@"+jid.User) {
			return nil, invalidArgument("mention " + jid.User + " is not present in the message body")
		}
		seen[jid] = struct{}{}
		mentions = append(mentions, jid)
	}
	return mentions, nil
}

// replyInfo carries the quoted message of a reply.
type replyInfo struct {
	StanzaID    string
	Participant string
}

// buildTextMessage builds the outgoing WhatsApp message. A plain message uses
// Conversation; replies and mentions need ExtendedTextMessage with ContextInfo.
func buildTextMessage(body string, mentions []types.JID, reply replyInfo) *waE2E.Message {
	if len(mentions) == 0 && reply.StanzaID == "" {
		return &waE2E.Message{Conversation: proto.String(body)}
	}
	contextInfo := &waE2E.ContextInfo{}
	if reply.StanzaID != "" {
		contextInfo.StanzaID = proto.String(reply.StanzaID)
		if reply.Participant != "" {
			contextInfo.Participant = proto.String(reply.Participant)
		}
	}
	for _, jid := range mentions {
		contextInfo.MentionedJID = append(contextInfo.MentionedJID, jid.String())
	}
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(body),
			ContextInfo: contextInfo,
		},
	}
}
