package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestParseTTL(t *testing.T) {
	tests := []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{raw: "", ok: false},
		{raw: "0d", ok: false},
		{raw: "-1d", ok: false},
		{raw: "1.5d", ok: false},
		{raw: "tomorrow", ok: false},
		{raw: "90d", want: 90 * 24 * time.Hour, ok: true},
		{raw: "1d", want: 24 * time.Hour, ok: true},
		{raw: "2160h", want: 2160 * time.Hour, ok: true},
		{raw: "30m", want: 30 * time.Minute, ok: true},
	}
	for _, tc := range tests {
		got, err := parseTTL(tc.raw)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("parseTTL(%q) = %s, %v; want %s", tc.raw, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("parseTTL(%q) succeeded, want error", tc.raw)
		}
	}
}

func TestTokenCommandUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runToken(context.Background(), nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "token create") {
		t.Fatalf("usage = %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runToken(context.Background(), []string{"bogus"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "unknown subcommand") {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
}
