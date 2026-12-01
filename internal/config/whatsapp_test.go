package config

import (
	"net/url"
	"strings"
	"testing"
)

func whatsappEnv(t *testing.T) {
	t.Helper()
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp?sslmode=disable")
}

func TestValidateWhatsAppDefaults(t *testing.T) {
	whatsappEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateWhatsApp(); err != nil {
		t.Fatalf("ValidateWhatsApp: %v", err)
	}
	if cfg.WhatsApp.AccountID != "wa:main" {
		t.Fatalf("account id = %q", cfg.WhatsApp.AccountID)
	}
	if cfg.WhatsApp.GRPCListen != "127.0.0.1:9091" {
		t.Fatalf("grpc listen = %q", cfg.WhatsApp.GRPCListen)
	}
	if cfg.WhatsApp.StoreSchema != "wa_store" {
		t.Fatalf("store schema = %q", cfg.WhatsApp.StoreSchema)
	}
	if cfg.WhatsApp.PairSyncTimeoutDuration <= 0 {
		t.Fatal("pair sync timeout was not parsed")
	}
	if len(cfg.WhatsApp.SendAllowlist) != 0 {
		t.Fatalf("default allowlist = %v", cfg.WhatsApp.SendAllowlist)
	}
	parsed, err := url.Parse(cfg.WhatsApp.StoreURL)
	if err != nil {
		t.Fatalf("store url: %v", err)
	}
	if parsed.Query().Get("search_path") != "wa_store" {
		t.Fatalf("store url search_path = %q", parsed.Query().Get("search_path"))
	}
}

func TestValidateWhatsAppForcesSearchPath(t *testing.T) {
	whatsappEnv(t)
	t.Setenv("MSGMCP_WHATSAPP_STORE_SCHEMA", "wa_custom")
	t.Setenv("MSGMCP_WHATSAPP_STORE_DSN", "postgres://wa:secret@db:5432/msgmcp?sslmode=require&search_path=public")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateWhatsApp(); err != nil {
		t.Fatalf("ValidateWhatsApp: %v", err)
	}
	parsed, err := url.Parse(cfg.WhatsApp.StoreURL)
	if err != nil {
		t.Fatalf("store url: %v", err)
	}
	if parsed.Query().Get("search_path") != "wa_custom" {
		t.Fatalf("search_path = %q", parsed.Query().Get("search_path"))
	}
	if parsed.User.Username() != "wa" {
		t.Fatalf("store dsn user = %q", parsed.User.Username())
	}
	if !strings.Contains(cfg.WhatsApp.StoreURL, "sslmode=require") {
		t.Fatalf("store dsn lost sslmode: %s", cfg.WhatsApp.StoreURL)
	}
}

func TestValidateWhatsAppAllowlist(t *testing.T) {
	whatsappEnv(t)
	t.Setenv("MSGMCP_WHATSAPP_SEND_ALLOWLIST", " wa:main:393331234567@s.whatsapp.net , ,")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.ValidateWhatsApp(); err != nil {
		t.Fatalf("ValidateWhatsApp: %v", err)
	}
	if len(cfg.WhatsApp.SendAllowlist) != 1 || cfg.WhatsApp.SendAllowlist[0] != "wa:main:393331234567@s.whatsapp.net" {
		t.Fatalf("allowlist = %v", cfg.WhatsApp.SendAllowlist)
	}
}

func TestValidateWhatsAppErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "bad account",
			env:  map[string]string{"MSGMCP_WHATSAPP_ACCOUNT_ID": "tg:main"},
			want: "whatsapp.account_id",
		},
		{
			name: "bad schema",
			env:  map[string]string{"MSGMCP_WHATSAPP_STORE_SCHEMA": "Public;DROP"},
			want: "whatsapp.store_schema",
		},
		{
			name: "bad timeout",
			env:  map[string]string{"MSGMCP_WHATSAPP_PAIR_SYNC_TIMEOUT": "-1s"},
			want: "whatsapp.pair_sync_timeout",
		},
		{
			name: "allowlist other account",
			env:  map[string]string{"MSGMCP_WHATSAPP_SEND_ALLOWLIST": "tg:personal:user:1"},
			want: "whatsapp.send_allowlist",
		},
		{
			name: "bad store dsn",
			env:  map[string]string{"MSGMCP_WHATSAPP_STORE_DSN": "mysql://x"},
			want: "whatsapp.store_dsn",
		},
		{
			name: "value and file",
			env: map[string]string{
				"MSGMCP_WHATSAPP_STORE_DSN":      "postgres://wa@db:5432/msgmcp",
				"MSGMCP_WHATSAPP_STORE_DSN_FILE": "/run/secrets/wa_store_dsn",
			},
			want: "whatsapp.store_dsn",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			whatsappEnv(t)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			cfg, err := Load("")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			err = cfg.ValidateWhatsApp()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateWhatsApp error = %v, want contains %q", err, test.want)
			}
		})
	}
}
