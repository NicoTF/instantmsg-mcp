package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for key := range envKeys {
		t.Setenv(key, "")
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp?sslmode=disable")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "json" {
		t.Errorf("unexpected log defaults: %+v", cfg.Log)
	}
	if cfg.Database.MaxConns != 10 {
		t.Errorf("max conns = %d, want 10", cfg.Database.MaxConns)
	}
	if cfg.Gateway.Listen != "127.0.0.1:8080" {
		t.Errorf("listen = %q", cfg.Gateway.Listen)
	}
	if cfg.Gateway.PublicURL != "http://127.0.0.1:8080" {
		t.Errorf("public url = %q", cfg.Gateway.PublicURL)
	}
	if cfg.Gateway.Shutdown != 10*time.Second {
		t.Errorf("shutdown = %s, want 10s", cfg.Gateway.Shutdown)
	}
	if cfg.Gateway.FakeConnector {
		t.Error("fake connector enabled by default")
	}
}

func TestLoadFakeConnector(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	path := writeConfig(t, "gateway:\n  fake_connector: true\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Gateway.FakeConnector {
		t.Fatal("YAML fake_connector was not applied")
	}

	t.Setenv("MSGMCP_GATEWAY_FAKE_CONNECTOR", "false")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load with env override: %v", err)
	}
	if cfg.Gateway.FakeConnector {
		t.Fatal("environment override was not applied")
	}
}

func TestLoadYAMLAndEnvPrecedence(t *testing.T) {
	clearEnv(t)
	path := writeConfig(t, `
log:
  level: debug
  format: text
database:
  url: postgres://yaml:yaml@db:5432/yaml
  max_conns: 7
gateway:
  listen: 0.0.0.0:9090
  public_url: https://msgmcp.example.com
  shutdown_timeout: 20s
`)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://env:env@db:5432/env")
	t.Setenv("MSGMCP_LOG_LEVEL", "warn")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Database.URL != "postgres://env:env@db:5432/env" { //nolint:gosec // test fixture
		t.Errorf("database url = %q, want env override", cfg.Database.URL)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("log level = %q, want env override", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" {
		t.Errorf("log format = %q, want YAML value", cfg.Log.Format)
	}
	if cfg.Database.MaxConns != 7 {
		t.Errorf("max conns = %d, want 7", cfg.Database.MaxConns)
	}
	if cfg.Gateway.Shutdown != 20*time.Second {
		t.Errorf("shutdown = %s, want 20s", cfg.Gateway.Shutdown)
	}
}

func TestLoadUnknownKey(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	path := writeConfig(t, "bogus: true\n")

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("Load error = %v, want unknown key error mentioning bogus", err)
	}
}

func TestLoadValidation(t *testing.T) {
	base := "postgres://msgmcp:secret@localhost:5432/msgmcp" //nolint:gosec // test fixture
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "missing database url", env: map[string]string{"MSGMCP_DATABASE_URL": ""}, wantErr: "database.url is required"},
		{name: "bad database scheme", env: map[string]string{"MSGMCP_DATABASE_URL": "mysql://localhost/db"}, wantErr: "postgres://"},
		{name: "database without host", env: map[string]string{"MSGMCP_DATABASE_URL": "postgres:///db"}, wantErr: "include a host"},
		{name: "bad listen", env: map[string]string{"MSGMCP_GATEWAY_LISTEN": "127.0.0.1"}, wantErr: "gateway.listen"},
		{name: "bad port", env: map[string]string{"MSGMCP_GATEWAY_LISTEN": "127.0.0.1:99999"}, wantErr: "invalid port"},
		{name: "bad public url", env: map[string]string{"MSGMCP_GATEWAY_PUBLIC_URL": "ftp://example.com"}, wantErr: "scheme must be http or https"},
		{name: "public url without host", env: map[string]string{"MSGMCP_GATEWAY_PUBLIC_URL": "http://"}, wantErr: "include a host"},
		{name: "bad log level", env: map[string]string{"MSGMCP_LOG_LEVEL": "verbose"}, wantErr: "log.level"},
		{name: "bad log format", env: map[string]string{"MSGMCP_LOG_FORMAT": "xml"}, wantErr: "log.format"},
		{name: "zero max conns", env: map[string]string{"MSGMCP_DATABASE_MAX_CONNS": "0"}, wantErr: "database.max_conns"},
		{name: "huge max conns", env: map[string]string{"MSGMCP_DATABASE_MAX_CONNS": "1001"}, wantErr: "database.max_conns"},
		{name: "bad shutdown timeout", env: map[string]string{"MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT": "soon"}, wantErr: "gateway.shutdown_timeout"},
		{name: "negative shutdown timeout", env: map[string]string{"MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT": "-1s"}, wantErr: "must be positive"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("MSGMCP_DATABASE_URL", base)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			_, err := Load("")
			if err == nil {
				t.Fatalf("Load succeeded, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load error = %v, want substring %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaked a password: %v", err)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")

	_, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml"))
	if err == nil || !strings.Contains(err.Error(), "load config file") {
		t.Fatalf("Load error = %v, want config file error", err)
	}
}

func TestLoadSecurityDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp?sslmode=disable")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Gateway.PolicyFile != "" {
		t.Errorf("policy file = %q, want empty", cfg.Gateway.PolicyFile)
	}
	if cfg.Gateway.ConfirmationDuration != 5*time.Minute {
		t.Errorf("confirmation ttl = %s, want 5m", cfg.Gateway.ConfirmationDuration)
	}
	if len(cfg.Gateway.ConfirmationKeyBytes) != 0 {
		t.Errorf("confirmation key = %d bytes, want none", len(cfg.Gateway.ConfirmationKeyBytes))
	}
	if cfg.OAuth.Issuer != "" {
		t.Errorf("oauth issuer = %q, want empty", cfg.OAuth.Issuer)
	}
	if !cfg.OAuth.AllowStaticTokens {
		t.Error("static tokens should be allowed by default")
	}
	if len(cfg.OAuth.Algorithms) == 0 {
		t.Error("oauth algorithms default is empty")
	}
}

func TestLoadDatabaseURLFile(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "database_url")
	if err := os.WriteFile(path, []byte("postgres://file:file@db:5432/msgmcp\n"), 0o600); err != nil {
		t.Fatalf("write database url: %v", err)
	}
	t.Setenv("MSGMCP_DATABASE_URL_FILE", path)

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Database.URL != "postgres://file:file@db:5432/msgmcp" { //nolint:gosec // test fixture
		t.Fatalf("database url = %q", cfg.Database.URL)
	}

	t.Setenv("MSGMCP_DATABASE_URL", "postgres://both:both@db:5432/both")
	if _, err := Load(""); err == nil {
		t.Fatal("Load with both database.url and database.url_file should fail")
	}
}

func TestLoadOAuth(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	t.Setenv("MSGMCP_GATEWAY_PUBLIC_URL", "https://msgmcp.example.com")
	t.Setenv("MSGMCP_OAUTH_ISSUER", "https://auth.example.com/realms/msgmcp/")
	t.Setenv("MSGMCP_OAUTH_ALGORITHMS", "RS256, ES256")
	t.Setenv("MSGMCP_OAUTH_ALLOW_STATIC_TOKENS", "false")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OAuth.Issuer != "https://auth.example.com/realms/msgmcp" {
		t.Errorf("issuer = %q", cfg.OAuth.Issuer)
	}
	if cfg.OAuth.Audience != "https://msgmcp.example.com" {
		t.Errorf("audience = %q", cfg.OAuth.Audience)
	}
	if strings.Join(cfg.OAuth.Algorithms, ",") != "RS256,ES256" {
		t.Errorf("algorithms = %v", cfg.OAuth.Algorithms)
	}
	if cfg.OAuth.AllowStaticTokens {
		t.Error("allow_static_tokens should be false")
	}
	if cfg.OAuth.ClockSkewDuration != 30*time.Second {
		t.Errorf("clock skew = %s", cfg.OAuth.ClockSkewDuration)
	}
}

func TestLoadOAuthValidation(t *testing.T) {
	cases := map[string]string{
		"plain http issuer": `oauth:
  issuer: http://auth.example.com
`,
		"unsupported algorithm": `oauth:
  issuer: https://auth.example.com
  algorithms: [HS256]
`,
		"audience without issuer": `oauth:
  audience: https://msgmcp.example.com
`,
		"negative clock skew": `oauth:
  issuer: https://auth.example.com
  clock_skew: -1s
`,
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
			if _, err := Load(writeConfig(t, yaml)); err == nil {
				t.Fatal("Load should fail")
			}
		})
	}
}

func TestLoadConfirmationKey(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	t.Setenv("MSGMCP_GATEWAY_CONFIRMATION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Gateway.ConfirmationKeyBytes) != 32 {
		t.Fatalf("confirmation key = %d bytes", len(cfg.Gateway.ConfirmationKeyBytes))
	}

	t.Setenv("MSGMCP_GATEWAY_CONFIRMATION_KEY", "short")
	if _, err := Load(""); err == nil {
		t.Fatal("Load with an invalid confirmation key should fail")
	}
}

func TestLoadObservabilityDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Observability.MetricsListen != "127.0.0.1:8081" {
		t.Errorf("metrics listen = %q", cfg.Observability.MetricsListen)
	}
	if cfg.Observability.OTLPEndpoint != "" {
		t.Errorf("otlp endpoint = %q", cfg.Observability.OTLPEndpoint)
	}
	if cfg.Observability.TraceSampleRatio != 1 {
		t.Errorf("trace sample ratio = %v", cfg.Observability.TraceSampleRatio)
	}
	if cfg.Observability.ServiceName != "msgmcp" || cfg.Observability.Environment != "development" {
		t.Errorf("unexpected observability defaults: %+v", cfg.Observability)
	}
}

func TestLoadObservabilityEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
	t.Setenv("MSGMCP_OBSERVABILITY_OTLP_ENDPOINT", "http://otel-collector:4318/v1/traces")
	t.Setenv("MSGMCP_OBSERVABILITY_TRACE_SAMPLE_RATIO", "0.25")
	t.Setenv("MSGMCP_OBSERVABILITY_SERVICE_NAME", "msgmcp-gateway")
	t.Setenv("MSGMCP_OBSERVABILITY_ENVIRONMENT", "production")

	cfg, err := Load(writeConfig(t, "observability:\n  metrics_listen: \"\"\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Observability.MetricsListen != "" {
		t.Errorf("metrics listen = %q, want disabled", cfg.Observability.MetricsListen)
	}
	if cfg.Observability.OTLPEndpoint != "http://otel-collector:4318/v1/traces" {
		t.Errorf("otlp endpoint = %q", cfg.Observability.OTLPEndpoint)
	}
	if cfg.Observability.TraceSampleRatio != 0.25 {
		t.Errorf("trace sample ratio = %v", cfg.Observability.TraceSampleRatio)
	}
	if cfg.Observability.ServiceName != "msgmcp-gateway" || cfg.Observability.Environment != "production" {
		t.Errorf("unexpected observability config: %+v", cfg.Observability)
	}
}

func TestLoadObservabilityValidation(t *testing.T) {
	cases := map[string]string{
		"invalid listen": `observability:
  metrics_listen: "not-an-address"
`,
		"invalid endpoint": `observability:
  otlp_endpoint: "collector:4318"
`,
		"invalid ratio": `observability:
  trace_sample_ratio: 1.5
`,
		"empty service name": `observability:
  service_name: ""
`,
		"empty environment": `observability:
  environment: ""
`,
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("MSGMCP_DATABASE_URL", "postgres://msgmcp:secret@localhost:5432/msgmcp")
			if _, err := Load(writeConfig(t, yaml)); err == nil {
				t.Fatal("Load should fail")
			}
		})
	}
}
