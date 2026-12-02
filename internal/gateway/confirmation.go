package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	confirmationVersion  = 1
	confirmationAAD      = "msgmcp-confirm-v1"
	confirmationTool     = "send_message"
	confirmationMedia    = "send_media"
	confirmationResponse = "confirm_send"
	maxConfirmationState = 4096
)

// ErrConfirmationState marks a malformed or tampered confirmation state.
var ErrConfirmationState = errors.New("confirmation state is invalid")

// ErrConfirmationExpired marks a confirmation state past its TTL.
var ErrConfirmationExpired = errors.New("confirmation state has expired")

// pendingSend is the signed, stateless description of the action a human has
// been asked to confirm. It never contains the message text, only its hash.
type pendingSend struct {
	Version        int    `json:"v"`
	Tool           string `json:"tool"`
	TokenID        string `json:"token_id"`
	AccountID      string `json:"account_id"`
	ChatID         string `json:"chat_id"`
	TextHash       string `json:"text_hash,omitempty"`
	Format         string `json:"format,omitempty"`
	ReplyToID      string `json:"reply_to_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key"`
	ExpiresAt      int64  `json:"expires_at"`

	// Media fields are set by send_media confirmations. TextHash stays empty.
	MediaHash     string `json:"media_hash,omitempty"`
	MediaSize     int64  `json:"media_size,omitempty"`
	MediaKind     string `json:"media_kind,omitempty"`
	MediaMIME     string `json:"media_mime,omitempty"`
	MediaFileName string `json:"media_file_name,omitempty"`
	CaptionHash   string `json:"caption_hash,omitempty"`
}

// Confirmation signs and verifies the stateless MRTR request state.
type Confirmation struct {
	key []byte
	ttl time.Duration
	now func() time.Time
}

// NewConfirmation builds a confirmation signer. key must be 32 bytes.
func NewConfirmation(key []byte, ttl time.Duration, now func() time.Time) (*Confirmation, error) {
	if len(key) != 32 {
		return nil, errors.New("gateway: confirmation key must be 32 bytes")
	}
	if ttl <= 0 {
		return nil, errors.New("gateway: confirmation ttl must be positive")
	}
	if now == nil {
		now = time.Now
	}
	return &Confirmation{key: append([]byte(nil), key...), ttl: ttl, now: now}, nil
}

// sign serializes and authenticates a pending send.
func (c *Confirmation) sign(pending pendingSend) (string, error) {
	if c == nil {
		return "", errors.New("gateway: confirmation signer is not configured")
	}
	pending.Version = confirmationVersion
	if pending.Tool == "" {
		pending.Tool = confirmationTool
	}
	if pending.ExpiresAt == 0 {
		pending.ExpiresAt = c.now().Add(c.ttl).Unix()
	}
	encoded, err := json.Marshal(pending)
	if err != nil {
		return "", fmt.Errorf("encode confirmation state: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(encoded)
	mac := c.mac(payload)
	return payload + "." + mac, nil
}

// verify authenticates a state string and rejects expired ones.
func (c *Confirmation) verify(state string) (pendingSend, error) {
	if c == nil {
		return pendingSend{}, errors.New("gateway: confirmation signer is not configured")
	}
	if state == "" || len(state) > maxConfirmationState {
		return pendingSend{}, ErrConfirmationState
	}
	payload, signature, ok := strings.Cut(state, ".")
	if !ok || payload == "" || signature == "" {
		return pendingSend{}, ErrConfirmationState
	}
	expected := c.mac(payload)
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return pendingSend{}, ErrConfirmationState
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return pendingSend{}, ErrConfirmationState
	}
	var pending pendingSend
	if err := json.Unmarshal(decoded, &pending); err != nil {
		return pendingSend{}, ErrConfirmationState
	}
	if pending.Version != confirmationVersion ||
		(pending.Tool != confirmationTool && pending.Tool != confirmationMedia) {
		return pendingSend{}, ErrConfirmationState
	}
	if pending.ExpiresAt <= c.now().Unix() {
		return pendingSend{}, ErrConfirmationExpired
	}
	return pending, nil
}

func (c *Confirmation) mac(payload string) string {
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write([]byte(confirmationAAD + "." + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// hashText returns the hex SHA-256 of a message body.
func hashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
