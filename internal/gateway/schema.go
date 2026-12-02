package gateway

import (
	"fmt"
	"reflect"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// AccountStatus is the exposed account lifecycle state.
type AccountStatus string

const (
	accountStatusConnected AccountStatus = "connected"
	accountStatusPairing   AccountStatus = "pairing"
	accountStatusLoggedOut AccountStatus = "logged_out"
	accountStatusBanned    AccountStatus = "banned"
	accountStatusOffline   AccountStatus = "offline"
	accountStatusUnknown   AccountStatus = "unknown"
)

// ChatKind is the exposed chat kind.
type ChatKind string

const (
	chatKindDirect  ChatKind = "direct"
	chatKindGroup   ChatKind = "group"
	chatKindChannel ChatKind = "channel"
	chatKindUnknown ChatKind = "unknown"
)

// Direction is the exposed message direction.
type Direction string

const (
	directionIncoming Direction = "incoming"
	directionOutgoing Direction = "outgoing"
	directionUnknown  Direction = "unknown"
)

// MessageKind is the exposed normalized message type.
type MessageKind string

const (
	messageKindText     MessageKind = "text"
	messageKindImage    MessageKind = "image"
	messageKindAudio    MessageKind = "audio"
	messageKindVideo    MessageKind = "video"
	messageKindDocument MessageKind = "document"
	messageKindSticker  MessageKind = "sticker"
	messageKindLocation MessageKind = "location"
	messageKindContact  MessageKind = "contact"
	messageKindReaction MessageKind = "reaction"
	messageKindPoll     MessageKind = "poll"
	messageKindSystem   MessageKind = "system"
	messageKindUnknown  MessageKind = "unknown"
)

// SearchLanguage selects the full-text search configuration.
type SearchLanguage string

const (
	searchLanguageAuto    SearchLanguage = "auto"
	searchLanguageItalian SearchLanguage = "italian"
	searchLanguageSimple  SearchLanguage = "simple"
)

// EventType is the exposed normalized event category.
type EventType string

const (
	eventTypeMessageNew     EventType = "message.new"
	eventTypeMessageEdited  EventType = "message.edited"
	eventTypeMessageDeleted EventType = "message.deleted"
	eventTypeReceipt        EventType = "receipt"
	eventTypeChatUpdated    EventType = "chat.updated"
	eventTypeAccountStatus  EventType = "account.status"
)

// Formatting is an input markup syntax supported by a connector account.
type Formatting string

const (
	formattingMarkdown Formatting = "markdown"
	formattingWhatsApp Formatting = "whatsapp"
	formattingHTML     Formatting = "html"
	formattingUnknown  Formatting = "unknown"
)

func typeSchemas() map[reflect.Type]*jsonschema.Schema {
	return map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[time.Time](): {Type: "string", Format: "date-time"},
		reflect.TypeFor[AccountStatus](): {Type: "string", Enum: []any{
			accountStatusConnected, accountStatusPairing, accountStatusLoggedOut,
			accountStatusBanned, accountStatusOffline, accountStatusUnknown,
		}},
		reflect.TypeFor[ChatKind](): {Type: "string", Enum: []any{
			chatKindDirect, chatKindGroup, chatKindChannel, chatKindUnknown,
		}},
		reflect.TypeFor[Direction](): {Type: "string", Enum: []any{
			directionIncoming, directionOutgoing, directionUnknown,
		}},
		reflect.TypeFor[MessageKind](): {Type: "string", Enum: []any{
			messageKindText, messageKindImage, messageKindAudio, messageKindVideo,
			messageKindDocument, messageKindSticker, messageKindLocation, messageKindContact,
			messageKindReaction, messageKindPoll, messageKindSystem, messageKindUnknown,
		}},
		reflect.TypeFor[Formatting](): {Type: "string", Enum: []any{
			formattingMarkdown, formattingWhatsApp, formattingHTML, formattingUnknown,
		}},
		reflect.TypeFor[SearchLanguage](): {Type: "string", Enum: []any{
			searchLanguageAuto, searchLanguageItalian, searchLanguageSimple,
		}},
		reflect.TypeFor[EventType](): {Type: "string", Enum: []any{
			eventTypeMessageNew, eventTypeMessageEdited, eventTypeMessageDeleted,
			eventTypeReceipt, eventTypeChatUpdated, eventTypeAccountStatus,
		}},
	}
}

func inputSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: typeSchemas()})
	if err != nil {
		panic(fmt.Sprintf("gateway: input schema: %v", err))
	}
	return schema
}

func outputSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: typeSchemas()})
	if err != nil {
		panic(fmt.Sprintf("gateway: output schema: %v", err))
	}
	return schema
}
