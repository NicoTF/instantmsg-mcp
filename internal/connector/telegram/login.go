package telegram

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/awnumar/memguard"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/srpguard"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"golang.org/x/term"

	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram/store"
)

// Prompter reads interactive login input. Tests provide a fake implementation.
type Prompter interface {
	Line(prompt string) (string, error)
	Secret(prompt string) ([]byte, error)
}

// TerminalPrompter prompts on a terminal. Secret input is hidden when in is an
// *os.File.
type TerminalPrompter struct {
	reader *bufio.Reader
	out    io.Writer
	file   *os.File
}

// NewTerminalPrompter creates a Prompter reading from in and writing prompts
// to out.
func NewTerminalPrompter(in io.Reader, out io.Writer) *TerminalPrompter {
	prompter := &TerminalPrompter{reader: bufio.NewReader(in), out: out}
	if file, ok := in.(*os.File); ok {
		prompter.file = file
	}
	return prompter
}

// Line asks for a plain input line.
func (p *TerminalPrompter) Line(prompt string) (string, error) {
	if _, err := fmt.Fprint(p.out, prompt); err != nil {
		return "", err
	}
	line, err := p.reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// Secret asks for input that is hidden from the terminal and returns it as a
// byte slice.
func (p *TerminalPrompter) Secret(prompt string) ([]byte, error) {
	if p.file == nil || !term.IsTerminal(int(p.file.Fd())) {
		value, err := p.Line(prompt)
		if err != nil {
			return nil, err
		}
		return []byte(value), nil
	}
	if _, err := fmt.Fprint(p.out, prompt); err != nil {
		return nil, err
	}
	value, err := term.ReadPassword(int(p.file.Fd()))
	if _, writeErr := fmt.Fprintln(p.out); writeErr != nil && err == nil {
		err = writeErr
	}
	if err != nil {
		return nil, err
	}
	return value, nil
}

type promptAuthenticator struct {
	phone    string
	prompter Prompter
}

func (a *promptAuthenticator) Phone(context.Context) (string, error) {
	if strings.TrimSpace(a.phone) != "" {
		return a.phone, nil
	}
	phone, err := a.prompter.Line("Telegram phone (international format): ")
	if err != nil {
		return "", err
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return "", errors.New("phone is required")
	}
	return phone, nil
}

func (a *promptAuthenticator) Code(_ context.Context, sentCode *tg.AuthSentCode) (string, error) {
	hint := "login code"
	if sentCode != nil {
		switch sentCode.Type.(type) {
		case *tg.AuthSentCodeTypeApp:
			hint = "login code from the Telegram app"
		case *tg.AuthSentCodeTypeSMS:
			hint = "login code from SMS"
		case *tg.AuthSentCodeTypeCall:
			hint = "login code from the phone call"
		}
	}
	code, err := a.prompter.Line("Telegram " + hint + ": ")
	if err != nil {
		return "", err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return "", errors.New("login code is required")
	}
	return code, nil
}

// Password implements auth.UserAuthenticator. The 2FA flow uses PasswordHash,
// which keeps the plaintext out of a Go string.
func (a *promptAuthenticator) Password(context.Context) (string, error) {
	return "", auth.ErrPasswordNotProvided
}

// PasswordHash implements auth.PasswordHashProvider.
func (a *promptAuthenticator) PasswordHash(ctx context.Context, password *tg.AccountPassword) (*tg.InputCheckPasswordSRP, error) {
	secret, err := a.prompter.Secret("Telegram 2FA password: ")
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, errors.New("2FA password is required")
	}
	buffer := memguard.NewBufferFromBytes(secret)
	return srpguard.LockedBuffer(buffer)(ctx, password)
}

func (a *promptAuthenticator) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return errors.New("account sign-up is not supported")
}

func (a *promptAuthenticator) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("account sign-up is not supported")
}

// LoginResult describes a successful login.
type LoginResult struct {
	UserID      int64
	DisplayName string
}

// Login authenticates the configured account and stores the encrypted session.
// It works in both user and bot mode.
func Login(ctx context.Context, cfg Config, st *store.Store, prompter Prompter, logger *slog.Logger) (LoginResult, error) {
	if prompter == nil {
		return LoginResult{}, errors.New("login prompter is required")
	}
	runtime, err := NewRuntime(cfg, st, logger, nil)
	if err != nil {
		return LoginResult{}, err
	}
	var authenticator user.Authenticator
	if cfg.Mode == "user" {
		authenticator = user.Phone(&promptAuthenticator{
			phone:    cfg.Phone,
			prompter: prompter,
		}, auth.SendCodeOptions{})
	}
	if err := runtime.Start(ctx, authenticator); err != nil {
		return LoginResult{}, err
	}
	result := LoginResult{UserID: runtime.SelfID(), DisplayName: runtime.DisplayName()}
	if err := runtime.Close(); err != nil {
		return LoginResult{}, err
	}
	return result, nil
}
