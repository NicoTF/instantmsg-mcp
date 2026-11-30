package telegram

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
)

type fakePrompter struct {
	lines   []string
	secrets [][]byte
	asked   []string
}

func (p *fakePrompter) Line(prompt string) (string, error) {
	p.asked = append(p.asked, prompt)
	value := p.lines[0]
	p.lines = p.lines[1:]
	return value, nil
}

func (p *fakePrompter) Secret(prompt string) ([]byte, error) {
	p.asked = append(p.asked, prompt)
	value := p.secrets[0]
	p.secrets = p.secrets[1:]
	return value, nil
}

func TestPromptAuthenticator(t *testing.T) {
	prompter := &fakePrompter{
		lines:   []string{"+391234", "12345"},
		secrets: [][]byte{[]byte("password")},
	}
	authenticator := &promptAuthenticator{prompter: prompter}
	phone, err := authenticator.Phone(context.Background())
	if err != nil || phone != "+391234" {
		t.Fatalf("Phone = %q, %v", phone, err)
	}
	code, err := authenticator.Code(context.Background(), &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSMS{}})
	if err != nil || code != "12345" {
		t.Fatalf("Code = %q, %v", code, err)
	}
	if _, err := authenticator.Password(context.Background()); err == nil {
		t.Fatal("Password unexpectedly succeeded")
	}
	if len(prompter.asked) != 2 {
		t.Fatalf("prompts = %v", prompter.asked)
	}
}

func TestTerminalPrompterFallback(t *testing.T) {
	var out bytes.Buffer
	prompter := NewTerminalPrompter(strings.NewReader("hello\nworld\n"), &out)
	line, err := prompter.Line("line: ")
	if err != nil || line != "hello" {
		t.Fatalf("Line = %q, %v", line, err)
	}
	secret, err := prompter.Secret("secret: ")
	if err != nil || string(secret) != "world" {
		t.Fatalf("Secret = %q, %v", secret, err)
	}
	if !strings.Contains(out.String(), "line: ") || !strings.Contains(out.String(), "secret: ") {
		t.Fatalf("prompts = %q", out.String())
	}
}

var _ Prompter = (*fakePrompter)(nil)
var _ auth.UserAuthenticator = (*promptAuthenticator)(nil)
