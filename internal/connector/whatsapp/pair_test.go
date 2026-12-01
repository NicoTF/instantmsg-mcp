package whatsapp

import (
	"strings"
	"testing"
)

func TestFormatPairCode(t *testing.T) {
	if got := formatPairCode("ABCD1234"); got != "ABCD-1234" {
		t.Fatalf("formatPairCode = %q", got)
	}
	if got := formatPairCode("short"); got != "short" {
		t.Fatalf("formatPairCode(short) = %q", got)
	}
}

func TestRenderQR(t *testing.T) {
	var builder strings.Builder
	if err := renderQR(&builder, "2@abcdefghijklmnopqrstuvwxyz,ABCDE,123456789"); err != nil {
		t.Fatalf("renderQR: %v", err)
	}
	output := builder.String()
	if output == "" || !strings.Contains(output, "\n") {
		t.Fatalf("renderQR output = %q", output)
	}
	if !strings.ContainsAny(output, "█▀▄") {
		t.Fatalf("renderQR produced no blocks: %q", output)
	}
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	width := len([]rune(lines[0]))
	for _, line := range lines {
		if len([]rune(line)) != width {
			t.Fatalf("renderQR lines have different widths: %d vs %d", width, len([]rune(line)))
		}
	}
	if err := renderQR(&strings.Builder{}, "ok"); err != nil {
		t.Fatalf("renderQR(ok): %v", err)
	}
}
