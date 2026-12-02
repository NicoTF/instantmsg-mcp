package gateway

import (
	"errors"
	"testing"
	"time"
)

func newTestConfirmation(t *testing.T, now time.Time) *Confirmation {
	t.Helper()
	confirmation, err := NewConfirmation(make([]byte, 32), time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewConfirmation: %v", err)
	}
	return confirmation
}

func TestConfirmationSignVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	confirmation := newTestConfirmation(t, now)
	pending := pendingSend{
		TokenID: "token", AccountID: "wa:main", ChatID: demoAlice,
		TextHash: hashText("hello"), Format: "plain", IdempotencyKey: "key-1",
	}
	state, err := confirmation.sign(pending)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	verified, err := confirmation.verify(state)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if verified.ChatID != pending.ChatID || verified.TextHash != pending.TextHash || verified.IdempotencyKey != "key-1" {
		t.Fatalf("verified = %+v", verified)
	}
	if verified.ExpiresAt != now.Add(time.Minute).Unix() {
		t.Fatalf("expires at = %d", verified.ExpiresAt)
	}
}

func TestConfirmationExpired(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	confirmation := newTestConfirmation(t, now)
	state, err := confirmation.sign(pendingSend{TokenID: "t", ChatID: demoAlice, IdempotencyKey: "k"})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	later := newTestConfirmation(t, now.Add(2*time.Minute))
	if _, err := later.verify(state); !errors.Is(err, ErrConfirmationExpired) {
		t.Fatalf("Verify error = %v, want ErrConfirmationExpired", err)
	}
}

func TestConfirmationTampered(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	confirmation := newTestConfirmation(t, now)
	state, err := confirmation.sign(pendingSend{TokenID: "t", ChatID: demoAlice, IdempotencyKey: "k"})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	tampered := state[:len(state)-1] + "A"
	if _, err := confirmation.verify(tampered); !errors.Is(err, ErrConfirmationState) {
		t.Fatalf("Verify error = %v, want ErrConfirmationState", err)
	}
}

func TestConfirmationWrongKey(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	confirmation := newTestConfirmation(t, now)
	state, err := confirmation.sign(pendingSend{TokenID: "t", ChatID: demoAlice, IdempotencyKey: "k"})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	otherKey := make([]byte, 32)
	otherKey[0] = 1
	other, err := NewConfirmation(otherKey, time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewConfirmation: %v", err)
	}
	if _, err := other.verify(state); !errors.Is(err, ErrConfirmationState) {
		t.Fatalf("Verify error = %v, want ErrConfirmationState", err)
	}
}

func TestParseTraceparent(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	if got := parseTraceparent("00-" + traceID + "-00f067aa0ba902b7-01"); got != traceID {
		t.Fatalf("trace id = %q", got)
	}
	for _, invalid := range []string{
		"", "00", "ff-" + traceID + "-00f067aa0ba902b7-01",
		"00-" + traceID + "-short-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
	} {
		if got := parseTraceparent(invalid); got != "" {
			t.Errorf("parseTraceparent(%q) = %q, want empty", invalid, got)
		}
	}
}
