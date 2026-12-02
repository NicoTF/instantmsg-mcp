package connector

import "strings"

// ChatKindFromChatID derives a normalized chat kind from an opaque id without a
// connector round trip.
//
// WhatsApp JIDs encode the kind in the server suffix. Telegram user and basic
// group ids are unambiguous, but a Telegram channel id may be either a
// broadcast channel or a supergroup; for those the second return value is false
// and the caller must resolve the kind through GetChat.
func ChatKindFromChatID(chatID string) (string, bool) {
	parts := strings.SplitN(chatID, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	switch parts[0] {
	case "wa":
		switch {
		case strings.HasSuffix(parts[2], "@g.us"):
			return "group", true
		case strings.HasSuffix(parts[2], "@newsletter"):
			return "channel", true
		case strings.Contains(parts[2], "@"):
			return "direct", true
		default:
			return "", false
		}
	case "tg":
		kind, _, ok := strings.Cut(parts[2], ":")
		if !ok {
			return "", false
		}
		switch kind {
		case "user":
			return "direct", true
		case "chat":
			return "group", true
		case "channel":
			return "", false
		default:
			return "", false
		}
	default:
		return "", false
	}
}
