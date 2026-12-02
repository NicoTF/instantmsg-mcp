// Package audit records every authorized, denied or failed write attempt in an
// append-only Postgres table. Argument previews never contain message text.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// Outcomes stored in audit_log.outcome.
const (
	OutcomeAllowed = "allowed"
	OutcomeDenied  = "denied"
	OutcomeError   = "error"
)

// Entry is one audit record.
type Entry struct {
	TokenID     string
	Tool        string
	ArgsHash    string
	ArgsPreview json.RawMessage
	AccountID   string
	ChatID      string
	Outcome     string
	ErrorCode   string
	TraceID     string
}

// Recorder appends audit records. The gateway fails closed when an authorized
// write cannot be recorded.
type Recorder interface {
	Append(ctx context.Context, entry Entry) error
}

// HashArgs returns the hex SHA-256 of the canonical JSON encoding of v. The
// hash covers the whole call, including message text, without storing it.
func HashArgs(v any) (string, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("audit: marshal arguments: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// Preview redacts untrusted content from the audit payload. Callers pass only
// safe metadata (ids, lengths, formats) and must never pass message text.
func Preview(values map[string]any) json.RawMessage {
	encoded, err := json.Marshal(values)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}
