package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"time"
)

const (
	cursorVersion   = 1
	maxCursorLength = 4096
)

type chatCursor struct {
	Version    int    `json:"v"`
	Tool       string `json:"tool"`
	AccountID  string `json:"account_id"`
	Query      string `json:"query,omitempty"`
	Kind       string `json:"kind,omitempty"`
	UnreadOnly bool   `json:"unread_only,omitempty"`
	Token      string `json:"token"`
}

type messageCursor struct {
	Version int    `json:"v"`
	Tool    string `json:"tool"`
	ChatID  string `json:"chat_id"`
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
	Token   string `json:"token"`
}

type messageSearchCursor struct {
	Version   int       `json:"v"`
	Tool      string    `json:"tool"`
	Query     string    `json:"query"`
	Language  string    `json:"language"`
	AccountID string    `json:"account_id,omitempty"`
	ChatID    string    `json:"chat_id,omitempty"`
	SenderID  string    `json:"sender_id,omitempty"`
	Before    string    `json:"before,omitempty"`
	After     string    `json:"after,omitempty"`
	Score     float64   `json:"score"`
	TS        time.Time `json:"ts"`
	ID        string    `json:"id"`
}

type contactSearchCursor struct {
	Version   int     `json:"v"`
	Tool      string  `json:"tool"`
	Query     string  `json:"query"`
	AccountID string  `json:"account_id,omitempty"`
	Score     float64 `json:"score"`
	ID        string  `json:"id"`
}

type eventCursor struct {
	Version   int      `json:"v"`
	Tool      string   `json:"tool"`
	AfterSeq  uint64   `json:"after_seq"`
	AccountID string   `json:"account_id,omitempty"`
	Types     []string `json:"types,omitempty"`
}

func encodeCursor(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeChatCursor(raw string) (chatCursor, error) {
	var cursor chatCursor
	if err := decodeCursor(raw, &cursor); err != nil {
		return chatCursor{}, err
	}
	if cursor.Version != cursorVersion || cursor.Tool != "list_chats" || cursor.AccountID == "" || cursor.Token == "" {
		return chatCursor{}, fmt.Errorf("invalid chat cursor")
	}
	return cursor, nil
}

func decodeMessageCursor(raw string) (messageCursor, error) {
	var cursor messageCursor
	if err := decodeCursor(raw, &cursor); err != nil {
		return messageCursor{}, err
	}
	if cursor.Version != cursorVersion || cursor.Tool != "get_messages" || cursor.ChatID == "" || cursor.Token == "" {
		return messageCursor{}, fmt.Errorf("invalid message cursor")
	}
	return cursor, nil
}

func decodeMessageSearchCursor(raw string) (messageSearchCursor, error) {
	var cursor messageSearchCursor
	if err := decodeCursor(raw, &cursor); err != nil {
		return messageSearchCursor{}, err
	}
	if cursor.Version != cursorVersion || cursor.Tool != "search_messages" ||
		cursor.Query == "" || cursor.ID == "" || cursor.TS.IsZero() {
		return messageSearchCursor{}, fmt.Errorf("invalid message search cursor")
	}
	return cursor, nil
}

func decodeContactSearchCursor(raw string) (contactSearchCursor, error) {
	var cursor contactSearchCursor
	if err := decodeCursor(raw, &cursor); err != nil {
		return contactSearchCursor{}, err
	}
	if cursor.Version != cursorVersion || cursor.Tool != "search_contacts" ||
		cursor.Query == "" || cursor.ID == "" {
		return contactSearchCursor{}, fmt.Errorf("invalid contact search cursor")
	}
	return cursor, nil
}

func decodeEventCursor(raw string) (eventCursor, error) {
	var cursor eventCursor
	if err := decodeCursor(raw, &cursor); err != nil {
		return eventCursor{}, err
	}
	if cursor.Version != cursorVersion || cursor.Tool != "wait_for_events" || cursor.AfterSeq > math.MaxInt64 {
		return eventCursor{}, fmt.Errorf("invalid event cursor")
	}
	return cursor, nil
}

func decodeCursor(raw string, target any) error {
	if raw == "" || len(raw) > maxCursorLength {
		return fmt.Errorf("invalid cursor length")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return fmt.Errorf("invalid cursor encoding: %w", err)
	}
	if err := json.Unmarshal(decoded, target); err != nil {
		return fmt.Errorf("invalid cursor payload: %w", err)
	}
	return nil
}
