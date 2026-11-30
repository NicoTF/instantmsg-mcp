package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSessionKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" // 32 zero bytes, base64

func telegramEnv(t *testing.T) {
	t.Helper()
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	t.Setenv("MSGMCP_TELEGRAM_API_ID", "12345")
	t.Setenv("MSGMCP_TELEGRAM_API_HASH", "api-hash")
	t.Setenv("MSGMCP_TELEGRAM_SESSION_KEY", testSessionKey)
}

func TestValidateTelegramDefaults(t *testing.T) {
	telegramEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateTelegram(); err != nil {
		t.Fatalf("ValidateTelegram: %v", err)
	}
	if cfg.Telegram.AccountID != "tg:personal" || cfg.Telegram.Mode != "user" {
		t.Fatalf("telegram defaults = %+v", cfg.Telegram)
	}
	if len(cfg.Telegram.SessionKeyBytes) != 32 {
		t.Fatalf("session key length = %d", len(cfg.Telegram.SessionKeyBytes))
	}
	if cfg.Telegram.MaxFloodWaitDuration <= 0 {
		t.Fatal("max flood wait was not parsed")
	}
	if cfg.Telegram.RateLimitPerSecond != 20 || cfg.Telegram.RateLimitBurst != 20 {
		t.Fatalf("rate limit defaults = %d/%d", cfg.Telegram.RateLimitPerSecond, cfg.Telegram.RateLimitBurst)
	}
	if len(cfg.Telegram.SendAllowlist) != 0 {
		t.Fatalf("default send allowlist = %v, want empty", cfg.Telegram.SendAllowlist)
	}
}

func TestTelegramBlankAllowlistTreatedAsUnset(t *testing.T) {
	telegramEnv(t)
	t.Setenv("MSGMCP_TELEGRAM_SEND_ALLOWLIST", " , ")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateTelegram(); err != nil {
		t.Fatalf("ValidateTelegram: %v", err)
	}
	if len(cfg.Telegram.SendAllowlist) != 0 {
		t.Fatalf("send allowlist = %v, want empty", cfg.Telegram.SendAllowlist)
	}
}

func TestValidateTelegramBotAndFiles(t *testing.T) {
	telegramEnv(t)
	t.Setenv("MSGMCP_TELEGRAM_API_HASH", "")
	dir := t.TempDir()
	apiHash := filepath.Join(dir, "api-hash")
	keyFile := filepath.Join(dir, "session-key")
	if err := os.WriteFile(apiHash, []byte("  from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte(testSessionKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MSGMCP_TELEGRAM_API_HASH_FILE", apiHash)
	t.Setenv("MSGMCP_TELEGRAM_SESSION_KEY", "")
	t.Setenv("MSGMCP_TELEGRAM_SESSION_KEY_FILE", keyFile)
	t.Setenv("MSGMCP_TELEGRAM_MODE", "bot")
	t.Setenv("MSGMCP_TELEGRAM_BOT_TOKEN", "123:token")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateTelegram(); err != nil {
		t.Fatalf("ValidateTelegram: %v", err)
	}
	if cfg.Telegram.APIHashValue != "from-file" {
		t.Fatalf("api hash = %q", cfg.Telegram.APIHashValue)
	}
	if cfg.Telegram.BotTokenValue != "123:token" {
		t.Fatalf("bot token = %q", cfg.Telegram.BotTokenValue)
	}
}

func TestValidateTelegramErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "bad account", env: map[string]string{"MSGMCP_TELEGRAM_ACCOUNT_ID": "wa:main"}, wantErr: "telegram.account_id"},
		{name: "bad mode", env: map[string]string{"MSGMCP_TELEGRAM_MODE": "nope"}, wantErr: "telegram.mode"},
		{name: "missing api id", env: map[string]string{"MSGMCP_TELEGRAM_API_ID": "0"}, wantErr: "telegram.api_id"},
		{name: "missing hash", env: map[string]string{"MSGMCP_TELEGRAM_API_HASH": ""}, wantErr: "telegram.api_hash"},
		{name: "both hash sources", env: map[string]string{"MSGMCP_TELEGRAM_API_HASH_FILE": "x"}, wantErr: "either"},
		{name: "bad session key", env: map[string]string{"MSGMCP_TELEGRAM_SESSION_KEY": "short"}, wantErr: "32 bytes"},
		{name: "missing bot token", env: map[string]string{"MSGMCP_TELEGRAM_MODE": "bot"}, wantErr: "telegram.bot_token"},
		{name: "bad grpc listen", env: map[string]string{"MSGMCP_TELEGRAM_GRPC_LISTEN": "bad"}, wantErr: "telegram.grpc_listen"},
		{name: "bad flood wait", env: map[string]string{"MSGMCP_TELEGRAM_MAX_FLOOD_WAIT": "soon"}, wantErr: "telegram.max_flood_wait"},
		{name: "allowlist other account", env: map[string]string{"MSGMCP_TELEGRAM_SEND_ALLOWLIST": "tg:other:user:1"}, wantErr: "send_allowlist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			telegramEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			cfg, err := Load("")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			err = cfg.ValidateTelegram()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), testSessionKey) {
				t.Fatalf("error leaked the session key: %v", err)
			}
		})
	}
}

func TestGatewayConnectorsFromEnvAndYAML(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	t.Setenv("MSGMCP_GATEWAY_CONNECTORS", "tg:personal=connector-telegram:9090,wa:main=connector-wa:9091")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Gateway.Connectors) != 2 || cfg.Gateway.Connectors[0].AccountID != "tg:personal" {
		t.Fatalf("connectors = %+v", cfg.Gateway.Connectors)
	}

	path := writeConfig(t, `
database:
  url: postgres://msgmcp:secret@localhost:5432/msgmcp
gateway:
  connectors:
    - account_id: tg:yaml
      address: connector:9090
`)
	t.Setenv("MSGMCP_GATEWAY_CONNECTORS", "")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load YAML: %v", err)
	}
	if len(cfg.Gateway.Connectors) != 1 || cfg.Gateway.Connectors[0].AccountID != "tg:yaml" {
		t.Fatalf("YAML connectors = %+v", cfg.Gateway.Connectors)
	}
}
