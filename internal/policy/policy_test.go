package policy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mustParse(t *testing.T, document string) *Snapshot {
	t.Helper()
	snapshot, err := Parse([]byte(document))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return snapshot
}

func TestParseDefaults(t *testing.T) {
	snapshot := mustParse(t, "{}")
	if snapshot.Defaults.Read != ActionAllow {
		t.Errorf("read default = %q", snapshot.Defaults.Read)
	}
	if snapshot.Defaults.Send != ActionDeny {
		t.Errorf("send default = %q", snapshot.Defaults.Send)
	}
	if snapshot.ReadOnly {
		t.Error("read_only should be false by default")
	}
	if snapshot.Limits.Enabled() {
		t.Error("limits should be disabled by default")
	}
}

func TestParseFull(t *testing.T) {
	snapshot := mustParse(t, `
defaults:
  read: allow
  send: confirm
rules:
  - match: { account: "wa:main", kind: group }
    send: allow
  - match: { chat: "tg:personal:user:123" }
    send: deny
limits:
  per_chat: 10/min
  global: 60/hour
  new_recipients_per_day: 0
quiet_hours: "23:00-07:00 Europe/Rome"
read_only: false
`)
	if snapshot.Defaults.Send != ActionConfirm {
		t.Errorf("send default = %q", snapshot.Defaults.Send)
	}
	if len(snapshot.Rules) != 2 {
		t.Fatalf("rules = %d", len(snapshot.Rules))
	}
	if !snapshot.NeedsKind() || !snapshot.HasConfirm() {
		t.Errorf("needs kind=%t has confirm=%t", snapshot.NeedsKind(), snapshot.HasConfirm())
	}
	if snapshot.Limits.PerChat.Count != 10 || snapshot.Limits.PerChat.Every != time.Minute {
		t.Errorf("per chat = %+v", snapshot.Limits.PerChat)
	}
	if snapshot.Limits.Global.Count != 60 || snapshot.Limits.Global.Every != time.Hour {
		t.Errorf("global = %+v", snapshot.Limits.Global)
	}
	if snapshot.Limits.NewRecipientsPerDay == nil || *snapshot.Limits.NewRecipientsPerDay != 0 {
		t.Errorf("new recipients = %v", snapshot.Limits.NewRecipientsPerDay)
	}
	if snapshot.QuietHours == nil || snapshot.QuietHours.loc == nil {
		t.Fatal("quiet hours not parsed")
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]string{
		"empty":               "",
		"unknown key":         "unknown_key: {}\n",
		"unknown action":      "defaults:\n  send: maybe\n",
		"empty rule match":    "rules:\n  - send: allow\n",
		"invalid chat":        "rules:\n  - match: { chat: nope }\n    send: allow\n",
		"invalid kind":        "rules:\n  - match: { kind: thread }\n    send: allow\n",
		"missing rule action": "rules:\n  - match: { account: wa:main }\n",
		"confirm on read":     "defaults:\n  read: confirm\n",
		"bad window":          "limits:\n  per_chat: a lot\n",
		"negative recipients": "limits:\n  new_recipients_per_day: -1\n",
		"bad quiet hours":     "quiet_hours: \"25:00-07:00\"\n",
		"unknown zone":        "quiet_hours: \"23:00-07:00 Mars/Olympus\"\n",
		"same quiet edge":     "quiet_hours: \"23:00-23:00\"\n",
		"multiple documents":  "defaults: {}\n---\ndefaults: {}\n",
	}
	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(document)); err == nil {
				t.Fatalf("Parse(%q) should fail", document)
			}
		})
	}
}

func TestDecideSendFirstMatchWins(t *testing.T) {
	snapshot := mustParse(t, `
defaults:
  send: deny
rules:
  - match: { account: "wa:main", kind: group }
    send: deny
  - match: { account: "wa:main" }
    send: allow
  - match: { chat: "wa:main:alice@s.whatsapp.net" }
    send: confirm
`)
	base := SendRequest{AccountID: "wa:main", ChatID: "wa:main:alice@s.whatsapp.net", Kind: "group"}
	if decision := snapshot.DecideSend(base); decision.Action != ActionDeny || decision.Rule != 0 {
		t.Fatalf("group decision = %+v", decision)
	}
	if decision := snapshot.DecideSend(SendRequest{AccountID: "wa:main", ChatID: "x", Kind: "direct"}); decision.Action != ActionAllow {
		t.Fatalf("account decision = %+v", decision)
	}
	other := mustParse(t, `
rules:
  - match: { chat: "wa:main:alice@s.whatsapp.net" }
    send: confirm
`)
	if decision := other.DecideSend(base); decision.Action != ActionConfirm || decision.Rule != 0 {
		t.Fatalf("chat decision = %+v", decision)
	}
}

func TestDecideSendGuards(t *testing.T) {
	readOnly := mustParse(t, "read_only: true\ndefaults:\n  send: allow\n")
	if decision := readOnly.DecideSend(SendRequest{Now: time.Now()}); decision.Reason != ReasonReadOnly {
		t.Fatalf("read only decision = %+v", decision)
	}

	quiet := mustParse(t, `quiet_hours: "23:00-07:00 UTC"`+"\ndefaults:\n  send: allow\n")
	inside := time.Date(2026, time.January, 2, 2, 30, 0, 0, time.UTC)
	if decision := quiet.DecideSend(SendRequest{Now: inside}); decision.Reason != ReasonQuietHours {
		t.Fatalf("quiet decision = %+v", decision)
	}
	outside := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	if decision := quiet.DecideSend(SendRequest{Now: outside}); decision.Action != ActionAllow {
		t.Fatalf("outside decision = %+v", decision)
	}
}

func TestQuietHoursAcrossMidnight(t *testing.T) {
	quiet, err := parseQuietHours("22:30-06:15 Europe/Rome")
	if err != nil {
		t.Fatalf("parseQuietHours: %v", err)
	}
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"before", time.Date(2026, time.January, 2, 21, 0, 0, 0, time.UTC), false},
		{"start", time.Date(2026, time.January, 2, 21, 30, 0, 0, time.UTC), true},
		{"middle", time.Date(2026, time.January, 3, 3, 0, 0, 0, time.UTC), true},
		{"end", time.Date(2026, time.January, 3, 5, 15, 0, 0, time.UTC), false},
	}
	for _, tc := range cases {
		if got := quiet.Active(tc.at); got != tc.want {
			t.Errorf("%s: Active = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestReadPolicy(t *testing.T) {
	if decision := Default().AllowRead(); decision.Action != ActionAllow {
		t.Fatalf("default read = %+v", decision)
	}
	denied := mustParse(t, "defaults:\n  read: deny\n")
	if decision := denied.AllowRead(); decision.Action != ActionDeny || decision.Reason != ReasonReadDenied {
		t.Fatalf("denied read = %+v", decision)
	}
}

func TestShippedPolicyIsValid(t *testing.T) {
	path := filepath.Join("..", "..", "policy", "policy.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("shipped policy not found: %v", err)
	}
	snapshot, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile shipped policy: %v", err)
	}
	if snapshot.Defaults.Send != ActionDeny {
		t.Fatalf("shipped policy should deny sends by default, got %q", snapshot.Defaults.Send)
	}
}
