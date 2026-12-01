package store

import (
	"encoding/base64"
	"encoding/json"
	"time"
)

// pageCursor is a keyset pagination cursor: the timestamp/sequence position of
// the last returned row plus its opaque id.
type pageCursor struct {
	T int64  `json:"t"`
	I string `json:"i"`
}

func encodeCursor(t time.Time, id string) string {
	encoded, err := json.Marshal(pageCursor{T: t.UnixMicro(), I: id})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeCursor(raw string) (*pageCursor, error) {
	if raw == "" {
		return nil, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, ErrInvalidCursor
	}
	var cursor pageCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil {
		return nil, ErrInvalidCursor
	}
	if cursor.T < 0 {
		return nil, ErrInvalidCursor
	}
	return &cursor, nil
}

// time returns the cursor timestamp.
func (c *pageCursor) time() time.Time {
	return time.UnixMicro(c.T).UTC()
}

// uniqueStrings removes empty and duplicate values while preserving order.
func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func validatePageSize(size int) int {
	if size <= 0 {
		return 50
	}
	if size > 100 {
		return 100
	}
	return size
}
