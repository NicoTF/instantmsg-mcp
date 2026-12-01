package whatsapp

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

type fakeLIDs map[string]types.JID

func (f fakeLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	if phone, ok := f[lid.String()]; ok {
		return phone, nil
	}
	return types.EmptyJID, nil
}

func testNormalizer(t *testing.T, lids lidResolver) *normalizer {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := newNormalizer("wa:main", nil, logger)
	if lids != nil {
		n.setLIDResolver(lids)
	}
	return n
}

func TestChatCandidatesLID(t *testing.T) {
	lid := testJID(t, "123456789@lid")
	phone := testJID(t, "393331234567@s.whatsapp.net")
	n := testNormalizer(t, fakeLIDs{lid.String(): phone})

	candidates, preferred := n.chatCandidates(context.Background(), lid, types.EmptyJID)
	if preferred != phone {
		t.Fatalf("preferred = %v, want %v", preferred, phone)
	}
	if len(candidates) != 2 || candidates[0] != lid.String() || candidates[1] != phone.String() {
		t.Fatalf("candidates = %v", candidates)
	}

	unresolved := testNormalizer(t, fakeLIDs{})
	candidates, preferred = unresolved.chatCandidates(context.Background(), lid, types.EmptyJID)
	if preferred != lid || len(candidates) != 1 {
		t.Fatalf("unresolved = %v, %v", preferred, candidates)
	}

	// An alternate address avoids the LID store entirely.
	candidates, preferred = unresolved.chatCandidates(context.Background(), lid, phone)
	if preferred != phone || len(candidates) != 2 {
		t.Fatalf("alt candidates = %v, %v", candidates, preferred)
	}

	// A LID alternate on a phone chat is kept as an alias.
	candidates, preferred = n.chatCandidates(context.Background(), phone, lid)
	if preferred != phone || len(candidates) != 2 {
		t.Fatalf("phone candidates = %v, %v", candidates, preferred)
	}
}

func TestCanonicalSender(t *testing.T) {
	lid := testJID(t, "123456789@lid")
	phone := testJID(t, "393331234567@s.whatsapp.net")
	n := testNormalizer(t, fakeLIDs{lid.String(): phone})

	if got := n.canonicalSender(context.Background(), lid, types.EmptyJID); got != phone {
		t.Fatalf("canonicalSender(lid) = %v", got)
	}
	if got := n.canonicalSender(context.Background(), lid, phone); got != phone {
		t.Fatalf("canonicalSender(lid, alt) = %v", got)
	}
	if got := n.canonicalSender(context.Background(), phone, types.EmptyJID); got != phone {
		t.Fatalf("canonicalSender(phone) = %v", got)
	}
	if got := n.canonicalSender(context.Background(), types.EmptyJID, types.EmptyJID); !got.IsEmpty() {
		t.Fatalf("canonicalSender(empty) = %v", got)
	}
}

func TestHistoryTimestamp(t *testing.T) {
	if !historyTimestamp(0).IsZero() {
		t.Fatal("zero history timestamp is not zero")
	}
	if got := historyTimestamp(1700000000); got.Unix() != 1700000000 {
		t.Fatalf("seconds = %v", got)
	}
	if got := historyTimestamp(1700000000000); got.Unix() != 1700000000 {
		t.Fatalf("milliseconds = %v", got)
	}
}

func TestDedupeStrings(t *testing.T) {
	got := dedupeStrings([]string{"a", "", "b", "a", "c", "b"})
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("dedupeStrings = %v", got)
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := firstNonEmpty("", "  ", "name"); got != "name" {
		t.Fatalf("firstNonEmpty = %q", got)
	}
	if got := firstNonEmpty("", ""); got != "" {
		t.Fatalf("firstNonEmpty(empty) = %q", got)
	}
}

func TestDirectionFor(t *testing.T) {
	if directionFor(true) == directionFor(false) {
		t.Fatal("directionFor returns the same direction for both values")
	}
}
