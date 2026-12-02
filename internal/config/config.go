// Package config loads msgmcp configuration from defaults, an optional YAML
// file and environment variables, in increasing order of precedence.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/logging"
	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// Config is the full msgmcp configuration.
type Config struct {
	Log           Log           `koanf:"log"`
	Database      Database      `koanf:"database"`
	Gateway       Gateway       `koanf:"gateway"`
	OAuth         OAuth         `koanf:"oauth"`
	Observability Observability `koanf:"observability"`
	Telegram      Telegram      `koanf:"telegram"`
	WhatsApp      WhatsApp      `koanf:"whatsapp"`
}

// Log configures logging.
type Log struct {
	Level  string `koanf:"level"`
	Format string `koanf:"format"`
}

// Database configures the Postgres connection pool.
type Database struct {
	URL string `koanf:"url"`
	// URLFile reads the database URL from a file, for Docker secrets. Set
	// either URL or URLFile, never both.
	URLFile  string `koanf:"url_file"`
	MaxConns int32  `koanf:"max_conns"`
}

// ConnectorEndpoint is a remote connector address the gateway dials.
type ConnectorEndpoint struct {
	AccountID string `koanf:"account_id"`
	Address   string `koanf:"address"`
}

// Gateway configures the HTTP gateway.
type Gateway struct {
	Listen          string `koanf:"listen"`
	PublicURL       string `koanf:"public_url"`
	ShutdownTimeout string `koanf:"shutdown_timeout"`
	// FakeConnector enables the deterministic in-process demo connector. It is
	// for development only and must stay false in production.
	FakeConnector bool `koanf:"fake_connector"`
	// Connectors lists remote connector gRPC addresses. They are dialed
	// lazily, so a connector that is still starting does not stop the gateway.
	Connectors []ConnectorEndpoint `koanf:"connectors"`
	// PolicyFile is the reloadable send policy. When empty the built-in policy
	// applies: reads allowed, sends denied.
	PolicyFile string `koanf:"policy_file"`
	// ConfirmationKey signs the stateless MRTR confirmation state. It must
	// decode to 32 bytes. ConfirmationKeyFile reads it from a Docker secret.
	ConfirmationKey     string `koanf:"confirmation_key"`
	ConfirmationKeyFile string `koanf:"confirmation_key_file"`
	// ConfirmationTTL bounds how long a signed confirmation can be replayed.
	ConfirmationTTL string `koanf:"confirmation_ttl"`

	// MediaCacheDir is the writable directory holding the LRU media cache.
	// The directory is created at gateway startup.
	MediaCacheDir string `koanf:"media_cache_dir"`
	// MediaCacheMaxMB bounds the cache size on disk.
	MediaCacheMaxMB int64 `koanf:"media_cache_max_mb"`
	// MediaInlineMaxKB is the largest image returned inline by get_media.
	MediaInlineMaxKB int64 `koanf:"media_inline_max_kb"`
	// MediaUploadMaxMB caps send_media payloads at the gateway.
	MediaUploadMaxMB int64 `koanf:"media_upload_max_mb"`
	// MediaDownloadMaxMB caps media fetched from a connector.
	MediaDownloadMaxMB int64 `koanf:"media_download_max_mb"`
	// MediaResourceMaxMB caps a media resource read.
	MediaResourceMaxMB int64 `koanf:"media_resource_max_mb"`
	// MaxRequestMB is the MCP HTTP request body limit. It must be large enough
	// to carry a base64 media upload.
	MaxRequestMB int64 `koanf:"max_request_mb"`
	// IngestEnabled runs the gateway event ingester and contact sync.
	IngestEnabled bool `koanf:"ingest_enabled"`
	// ContactSyncInterval controls how often account contacts are resynced.
	// Zero disables contact sync.
	ContactSyncInterval string `koanf:"contact_sync_interval"`

	// Shutdown is the parsed ShutdownTimeout. It is derived during validation
	// and cannot be set directly.
	Shutdown time.Duration `koanf:"-"`
	// ConfirmationKeyBytes and ConfirmationDuration are derived during
	// validation and cannot be set directly.
	ConfirmationKeyBytes []byte        `koanf:"-"`
	ConfirmationDuration time.Duration `koanf:"-"`
	// Media and request limits are derived during validation.
	MediaCacheBytes     int64         `koanf:"-"`
	MediaInlineBytes    int64         `koanf:"-"`
	MediaUploadBytes    int64         `koanf:"-"`
	MediaDownloadBytes  int64         `koanf:"-"`
	MediaResourceBytes  int64         `koanf:"-"`
	MaxRequestBodyBytes int64         `koanf:"-"`
	ContactSyncDuration time.Duration `koanf:"-"`
}

// OAuth configures the OAuth 2.1 resource server. When Issuer is empty OAuth is
// disabled and only static API tokens are accepted.
type OAuth struct {
	Issuer string `koanf:"issuer"`
	// Audience is the expected RFC 8707 resource indicator. It defaults to
	// gateway.public_url.
	Audience string `koanf:"audience"`
	// JWKSURL overrides authorization-server discovery when set.
	JWKSURL    string   `koanf:"jwks_url"`
	Algorithms []string `koanf:"algorithms"`
	ClockSkew  string   `koanf:"clock_skew"`
	// AllowStaticTokens keeps the M1 bearer tokens working alongside OAuth.
	AllowStaticTokens bool `koanf:"allow_static_tokens"`

	// ClockSkewDuration is derived during validation.
	ClockSkewDuration time.Duration `koanf:"-"`
}

// Observability configures Prometheus metrics and OpenTelemetry traces. An
// empty MetricsListen disables the metrics endpoint; an empty OTLPEndpoint
// disables trace export (spans are still created and propagated).
type Observability struct {
	// MetricsListen is the host:port serving /metrics. It is unauthenticated:
	// keep it on loopback or an internal network.
	MetricsListen string `koanf:"metrics_listen"`
	// OTLPEndpoint is the full OTLP/HTTP traces endpoint, for example
	// http://otel-collector:4318/v1/traces. Empty disables the exporter.
	OTLPEndpoint string `koanf:"otlp_endpoint"`
	// TraceSampleRatio is the root span sampling ratio between 0 and 1.
	TraceSampleRatio float64 `koanf:"trace_sample_ratio"`
	// ServiceName overrides the OpenTelemetry service.name resource attribute.
	ServiceName string `koanf:"service_name"`
	// Environment is the deployment environment resource attribute.
	Environment string `koanf:"environment"`
}

// Telegram configures the Telegram connector and login commands. The gateway
// does not require these fields, so they are validated by ValidateTelegram.
type Telegram struct {
	AccountID string `koanf:"account_id"`
	// Mode is "user" or "bot".
	Mode string `koanf:"mode"`

	APIID       int    `koanf:"api_id"`
	APIHash     string `koanf:"api_hash"`
	APIHashFile string `koanf:"api_hash_file"`

	Phone string `koanf:"phone"`

	BotToken     string `koanf:"bot_token"`
	BotTokenFile string `koanf:"bot_token_file"`

	SessionKey     string `koanf:"session_key"`
	SessionKeyFile string `koanf:"session_key_file"`

	GRPCListen string `koanf:"grpc_listen"`
	// SendAllowlist restricts outgoing messages to these opaque chat ids. When
	// empty, sending is allowed to any chat.
	SendAllowlist []string `koanf:"send_allowlist"`
	// MaxFloodWait is the longest FLOOD_WAIT the connector sleeps through;
	// longer waits surface as a retryable error.
	MaxFloodWait       string `koanf:"max_flood_wait"`
	RateLimitPerSecond int    `koanf:"rate_limit_per_second"`
	RateLimitBurst     int    `koanf:"rate_limit_burst"`

	// Derived values. They are resolved by ValidateTelegram and never decoded
	// directly.
	APIHashValue         string        `koanf:"-"`
	BotTokenValue        string        `koanf:"-"`
	SessionKeyBytes      []byte        `koanf:"-"`
	MaxFloodWaitDuration time.Duration `koanf:"-"`
}

// WhatsApp configures the WhatsApp connector and pairing commands. The gateway
// does not require these fields, so they are validated by ValidateWhatsApp.
type WhatsApp struct {
	AccountID  string `koanf:"account_id"`
	GRPCListen string `koanf:"grpc_listen"`
	// StoreSchema is the Postgres schema holding the whatsmeow session tables.
	StoreSchema string `koanf:"store_schema"`
	// StoreDSN is an optional DSN for a dedicated whatsmeow role. When empty,
	// the main database URL is used with search_path set to StoreSchema.
	StoreDSN     string `koanf:"store_dsn"`
	StoreDSNFile string `koanf:"store_dsn_file"`
	// SendAllowlist restricts outgoing messages to these opaque chat ids. When
	// empty, sending is allowed to any chat observed by the connector.
	SendAllowlist []string `koanf:"send_allowlist"`
	// PairSyncTimeout is how long the pair command keeps the connection open to
	// import the initial history sync. Zero disables the grace period.
	PairSyncTimeout string `koanf:"pair_sync_timeout"`

	// Derived values. They are resolved by ValidateWhatsApp and never decoded
	// directly.
	StoreURL                string        `koanf:"-"`
	PairSyncTimeoutDuration time.Duration `koanf:"-"`
}

var defaults = map[string]any{
	"log.level":                        "info",
	"log.format":                       "json",
	"database.max_conns":               10,
	"gateway.listen":                   "127.0.0.1:8080",
	"gateway.public_url":               "http://127.0.0.1:8080",
	"gateway.shutdown_timeout":         "10s",
	"gateway.fake_connector":           false,
	"gateway.policy_file":              "",
	"gateway.confirmation_ttl":         "5m",
	"gateway.media_cache_dir":          "./data/media",
	"gateway.media_cache_max_mb":       512,
	"gateway.media_inline_max_kb":      1024,
	"gateway.media_upload_max_mb":      25,
	"gateway.media_download_max_mb":    25,
	"gateway.media_resource_max_mb":    25,
	"gateway.max_request_mb":           40,
	"gateway.ingest_enabled":           true,
	"gateway.contact_sync_interval":    "15m",
	"oauth.issuer":                     "",
	"oauth.audience":                   "",
	"oauth.jwks_url":                   "",
	"oauth.algorithms":                 []string{"RS256", "PS256", "ES256", "EdDSA"},
	"oauth.clock_skew":                 "30s",
	"oauth.allow_static_tokens":        true,
	"observability.metrics_listen":     "127.0.0.1:8081",
	"observability.otlp_endpoint":      "",
	"observability.trace_sample_ratio": 1.0,
	"observability.service_name":       "msgmcp",
	"observability.environment":        "development",
	"telegram.account_id":              "tg:personal",
	"telegram.mode":                    "user",
	"telegram.grpc_listen":             "127.0.0.1:9090",
	"telegram.max_flood_wait":          "30s",
	"telegram.rate_limit_per_second":   20,
	"telegram.rate_limit_burst":        20,
	"whatsapp.account_id":              "wa:main",
	"whatsapp.grpc_listen":             "127.0.0.1:9091",
	"whatsapp.store_schema":            "wa_store",
	"whatsapp.pair_sync_timeout":       "120s",
}

// envKeys maps the supported environment variables to koanf keys. Empty values
// are treated as unset.
var envKeys = map[string]string{ //nolint:gosec // environment variable names, not credentials
	"MSGMCP_LOG_LEVEL":                     "log.level",
	"MSGMCP_LOG_FORMAT":                    "log.format",
	"MSGMCP_DATABASE_URL":                  "database.url",
	"MSGMCP_DATABASE_URL_FILE":             "database.url_file",
	"MSGMCP_DATABASE_MAX_CONNS":            "database.max_conns",
	"MSGMCP_GATEWAY_LISTEN":                "gateway.listen",
	"MSGMCP_GATEWAY_PUBLIC_URL":            "gateway.public_url",
	"MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT":      "gateway.shutdown_timeout",
	"MSGMCP_GATEWAY_FAKE_CONNECTOR":        "gateway.fake_connector",
	"MSGMCP_GATEWAY_POLICY_FILE":           "gateway.policy_file",
	"MSGMCP_GATEWAY_CONFIRMATION_KEY":      "gateway.confirmation_key",
	"MSGMCP_GATEWAY_CONFIRMATION_KEY_FILE": "gateway.confirmation_key_file",
	"MSGMCP_GATEWAY_CONFIRMATION_TTL":      "gateway.confirmation_ttl",
	"MSGMCP_GATEWAY_MEDIA_CACHE_DIR":       "gateway.media_cache_dir",
	"MSGMCP_GATEWAY_MEDIA_CACHE_MAX_MB":    "gateway.media_cache_max_mb",
	"MSGMCP_GATEWAY_MEDIA_INLINE_MAX_KB":   "gateway.media_inline_max_kb",
	"MSGMCP_GATEWAY_MEDIA_UPLOAD_MAX_MB":   "gateway.media_upload_max_mb",
	"MSGMCP_GATEWAY_MEDIA_DOWNLOAD_MAX_MB": "gateway.media_download_max_mb",
	"MSGMCP_GATEWAY_MEDIA_RESOURCE_MAX_MB": "gateway.media_resource_max_mb",
	"MSGMCP_GATEWAY_MAX_REQUEST_MB":        "gateway.max_request_mb",
	"MSGMCP_GATEWAY_INGEST_ENABLED":        "gateway.ingest_enabled",
	"MSGMCP_GATEWAY_CONTACT_SYNC_INTERVAL": "gateway.contact_sync_interval",

	"MSGMCP_OAUTH_ISSUER":              "oauth.issuer",
	"MSGMCP_OAUTH_AUDIENCE":            "oauth.audience",
	"MSGMCP_OAUTH_JWKS_URL":            "oauth.jwks_url",
	"MSGMCP_OAUTH_CLOCK_SKEW":          "oauth.clock_skew",
	"MSGMCP_OAUTH_ALLOW_STATIC_TOKENS": "oauth.allow_static_tokens",

	"MSGMCP_OBSERVABILITY_METRICS_LISTEN":     "observability.metrics_listen",
	"MSGMCP_OBSERVABILITY_OTLP_ENDPOINT":      "observability.otlp_endpoint",
	"MSGMCP_OBSERVABILITY_TRACE_SAMPLE_RATIO": "observability.trace_sample_ratio",
	"MSGMCP_OBSERVABILITY_SERVICE_NAME":       "observability.service_name",
	"MSGMCP_OBSERVABILITY_ENVIRONMENT":        "observability.environment",

	"MSGMCP_TELEGRAM_ACCOUNT_ID":            "telegram.account_id",
	"MSGMCP_TELEGRAM_MODE":                  "telegram.mode",
	"MSGMCP_TELEGRAM_API_ID":                "telegram.api_id",
	"MSGMCP_TELEGRAM_API_HASH":              "telegram.api_hash",
	"MSGMCP_TELEGRAM_API_HASH_FILE":         "telegram.api_hash_file",
	"MSGMCP_TELEGRAM_PHONE":                 "telegram.phone",
	"MSGMCP_TELEGRAM_BOT_TOKEN":             "telegram.bot_token",
	"MSGMCP_TELEGRAM_BOT_TOKEN_FILE":        "telegram.bot_token_file",
	"MSGMCP_TELEGRAM_SESSION_KEY":           "telegram.session_key",
	"MSGMCP_TELEGRAM_SESSION_KEY_FILE":      "telegram.session_key_file",
	"MSGMCP_TELEGRAM_GRPC_LISTEN":           "telegram.grpc_listen",
	"MSGMCP_TELEGRAM_MAX_FLOOD_WAIT":        "telegram.max_flood_wait",
	"MSGMCP_TELEGRAM_RATE_LIMIT_PER_SECOND": "telegram.rate_limit_per_second",
	"MSGMCP_TELEGRAM_RATE_LIMIT_BURST":      "telegram.rate_limit_burst",

	"MSGMCP_WHATSAPP_ACCOUNT_ID":        "whatsapp.account_id",
	"MSGMCP_WHATSAPP_GRPC_LISTEN":       "whatsapp.grpc_listen",
	"MSGMCP_WHATSAPP_STORE_SCHEMA":      "whatsapp.store_schema",
	"MSGMCP_WHATSAPP_STORE_DSN":         "whatsapp.store_dsn",
	"MSGMCP_WHATSAPP_STORE_DSN_FILE":    "whatsapp.store_dsn_file",
	"MSGMCP_WHATSAPP_PAIR_SYNC_TIMEOUT": "whatsapp.pair_sync_timeout",
}

// Load reads configuration. path may be empty to skip the YAML file.
func Load(path string) (*Config, error) {
	k := koanf.New(".")
	if err := k.Load(confmap.Provider(defaults, "."), nil); err != nil {
		return nil, fmt.Errorf("load config defaults: %w", err)
	}
	if path != "" {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("load config file %q: %w", path, err)
		}
	}
	overrides, err := envOverrides()
	if err != nil {
		return nil, err
	}
	if err := k.Load(confmap.Provider(overrides, "."), nil); err != nil {
		return nil, fmt.Errorf("load config environment: %w", err)
	}

	var cfg Config
	decoder := &mapstructure.DecoderConfig{
		ErrorUnused:      true,
		WeaklyTypedInput: true,
		TagName:          "koanf",
	}
	if err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{Tag: "koanf", DecoderConfig: decoder}); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func envOverrides() (map[string]any, error) {
	overrides := make(map[string]any, len(envKeys)+3)
	for env, key := range envKeys {
		if value := os.Getenv(env); value != "" {
			overrides[key] = value
		}
	}
	if raw := os.Getenv("MSGMCP_TELEGRAM_SEND_ALLOWLIST"); raw != "" {
		overrides["telegram.send_allowlist"] = splitCSV(raw)
	}
	if raw := os.Getenv("MSGMCP_WHATSAPP_SEND_ALLOWLIST"); raw != "" {
		overrides["whatsapp.send_allowlist"] = splitCSV(raw)
	}
	if raw := os.Getenv("MSGMCP_GATEWAY_CONNECTORS"); raw != "" {
		connectors, err := parseConnectorEndpoints(raw)
		if err != nil {
			return nil, err
		}
		overrides["gateway.connectors"] = connectors
	}
	if raw := os.Getenv("MSGMCP_OAUTH_ALGORITHMS"); raw != "" {
		overrides["oauth.algorithms"] = splitCSV(raw)
	}
	return overrides, nil
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			values = append(values, value)
		}
	}
	return values
}

// parseConnectorEndpoints parses account=address pairs separated by commas.
func parseConnectorEndpoints(raw string) ([]map[string]any, error) {
	parts := splitCSV(raw)
	connectors := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		account, address, ok := strings.Cut(part, "=")
		account, address = strings.TrimSpace(account), strings.TrimSpace(address)
		if !ok || account == "" || address == "" {
			return nil, fmt.Errorf("MSGMCP_GATEWAY_CONNECTORS: invalid entry %q, want account=address", part)
		}
		connectors = append(connectors, map[string]any{
			"account_id": account,
			"address":    address,
		})
	}
	return connectors, nil
}

func (c *Config) validate() error {
	if _, err := logging.ParseLevel(c.Log.Level); err != nil {
		return fmt.Errorf("log.level: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(c.Log.Format)) {
	case "json", "text":
	default:
		return fmt.Errorf("log.format: unsupported value %q (want json or text)", c.Log.Format)
	}

	if err := c.resolveDatabaseURL(); err != nil {
		return err
	}
	if c.Database.MaxConns < 1 || c.Database.MaxConns > 1000 {
		return fmt.Errorf("database.max_conns: must be between 1 and 1000, got %d", c.Database.MaxConns)
	}

	if err := validateListen(c.Gateway.Listen); err != nil {
		return fmt.Errorf("gateway.listen: %w", err)
	}
	if err := validatePublicURL(c.Gateway.PublicURL); err != nil {
		return err
	}

	timeout, err := time.ParseDuration(c.Gateway.ShutdownTimeout)
	if err != nil {
		return fmt.Errorf("gateway.shutdown_timeout: %w", err)
	}
	if timeout <= 0 {
		return errors.New("gateway.shutdown_timeout: must be positive")
	}
	c.Gateway.Shutdown = timeout

	if err := validateConnectorEndpoints(c.Gateway.Connectors); err != nil {
		return err
	}
	if err := c.validateSecurity(); err != nil {
		return err
	}
	if err := c.validateMediaAndIngest(); err != nil {
		return err
	}
	if err := c.validateOAuth(); err != nil {
		return err
	}
	if err := c.validateObservability(); err != nil {
		return err
	}
	return nil
}

// resolveDatabaseURL reads database.url_file when configured and validates the
// effective URL.
func (c *Config) resolveDatabaseURL() error {
	filePath := strings.TrimSpace(c.Database.URLFile)
	c.Database.URL = strings.TrimSpace(c.Database.URL)
	switch {
	case filePath != "" && c.Database.URL != "":
		return errors.New("database.url: set either the value or the file, not both")
	case filePath != "":
		raw, err := os.ReadFile(filePath) //nolint:gosec // operator-supplied secret file path
		if err != nil {
			return fmt.Errorf("database.url_file: read secret file: %w", err)
		}
		value := strings.TrimSpace(string(raw))
		if value == "" {
			return errors.New("database.url_file: secret file is empty")
		}
		c.Database.URL = value
	}
	if c.Database.URL == "" {
		return errors.New("database.url is required (set MSGMCP_DATABASE_URL or MSGMCP_DATABASE_URL_FILE)")
	}
	return validateDatabaseURL(c.Database.URL)
}

// validateSecurity validates the policy, confirmation and kill-switch settings.
func (c *Config) validateSecurity() error {
	c.Gateway.PolicyFile = strings.TrimSpace(c.Gateway.PolicyFile)

	keyRaw, err := resolveOptionalSecret(c.Gateway.ConfirmationKey, c.Gateway.ConfirmationKeyFile, "gateway.confirmation_key")
	if err != nil {
		return err
	}
	if keyRaw != "" {
		key, err := decodeKey32(keyRaw, "gateway.confirmation_key")
		if err != nil {
			return err
		}
		c.Gateway.ConfirmationKeyBytes = key
	}

	ttl, err := time.ParseDuration(c.Gateway.ConfirmationTTL)
	if err != nil {
		return fmt.Errorf("gateway.confirmation_ttl: %w", err)
	}
	if ttl < 30*time.Second || ttl > 15*time.Minute {
		return errors.New("gateway.confirmation_ttl: must be between 30s and 15m")
	}
	c.Gateway.ConfirmationDuration = ttl
	return nil
}

// validateMediaAndIngest validates the M4 media cache, request limits and
// ingester settings.
func (c *Config) validateMediaAndIngest() error {
	g := &c.Gateway
	g.MediaCacheDir = strings.TrimSpace(g.MediaCacheDir)
	if g.MediaCacheDir == "" {
		return errors.New("gateway.media_cache_dir: must not be empty")
	}
	if g.MediaCacheMaxMB < 16 || g.MediaCacheMaxMB > 102400 {
		return fmt.Errorf("gateway.media_cache_max_mb: must be between 16 and 102400, got %d", g.MediaCacheMaxMB)
	}
	if g.MediaInlineMaxKB < 1 || g.MediaInlineMaxKB > 8192 {
		return fmt.Errorf("gateway.media_inline_max_kb: must be between 1 and 8192, got %d", g.MediaInlineMaxKB)
	}
	for name, value := range map[string]int64{
		"gateway.media_upload_max_mb":   g.MediaUploadMaxMB,
		"gateway.media_download_max_mb": g.MediaDownloadMaxMB,
		"gateway.media_resource_max_mb": g.MediaResourceMaxMB,
	} {
		if value < 1 || value > 48 {
			return fmt.Errorf("%s: must be between 1 and 48, got %d", name, value)
		}
	}
	// A base64 payload is 4/3 of its binary size; leave room for the JSON
	// envelope and the other tool arguments.
	minimumRequestMB := g.MediaUploadMaxMB*4/3 + 2
	if g.MaxRequestMB < minimumRequestMB || g.MaxRequestMB > 256 {
		return fmt.Errorf("gateway.max_request_mb: must be between %d and 256, got %d", minimumRequestMB, g.MaxRequestMB)
	}
	if g.ContactSyncInterval == "" {
		g.ContactSyncInterval = "0"
	}
	interval, err := time.ParseDuration(g.ContactSyncInterval)
	if err != nil {
		return fmt.Errorf("gateway.contact_sync_interval: %w", err)
	}
	if interval != 0 && (interval < time.Minute || interval > 24*time.Hour) {
		return errors.New("gateway.contact_sync_interval: must be 0 or between 1m and 24h")
	}

	g.MediaCacheBytes = g.MediaCacheMaxMB << 20
	g.MediaInlineBytes = g.MediaInlineMaxKB << 10
	g.MediaUploadBytes = g.MediaUploadMaxMB << 20
	g.MediaDownloadBytes = g.MediaDownloadMaxMB << 20
	g.MediaResourceBytes = g.MediaResourceMaxMB << 20
	g.MaxRequestBodyBytes = g.MaxRequestMB << 20
	g.ContactSyncDuration = interval
	return nil
}

// validateOAuth validates the resource-server settings. An empty issuer means
// OAuth is disabled.
func (c *Config) validateOAuth() error {
	o := &c.OAuth
	o.Issuer = strings.TrimRight(strings.TrimSpace(o.Issuer), "/")
	o.Audience = strings.TrimRight(strings.TrimSpace(o.Audience), "/")
	o.JWKSURL = strings.TrimSpace(o.JWKSURL)

	if o.Issuer == "" {
		if o.JWKSURL != "" || o.Audience != "" {
			return errors.New("oauth.issuer is required when oauth.audience or oauth.jwks_url is set")
		}
		return nil
	}
	if err := validateRemoteURL(o.Issuer, "oauth.issuer"); err != nil {
		return err
	}
	if o.Audience == "" {
		o.Audience = strings.TrimRight(c.Gateway.PublicURL, "/")
	}
	if err := validateRemoteURL(o.Audience, "oauth.audience"); err != nil {
		return err
	}
	if o.JWKSURL != "" {
		if err := validateRemoteURL(o.JWKSURL, "oauth.jwks_url"); err != nil {
			return err
		}
	}
	if len(o.Algorithms) == 0 {
		return errors.New("oauth.algorithms: at least one signing algorithm is required")
	}
	seen := make(map[string]struct{}, len(o.Algorithms))
	algorithms := make([]string, 0, len(o.Algorithms))
	for _, raw := range o.Algorithms {
		algorithm := strings.TrimSpace(raw)
		if algorithm == "" {
			continue
		}
		if !slices.Contains(auth.SupportedAlgorithms, algorithm) {
			return fmt.Errorf("oauth.algorithms: unsupported %q (supported: %s)", algorithm, strings.Join(auth.SupportedAlgorithms, ", "))
		}
		if _, exists := seen[algorithm]; exists {
			continue
		}
		seen[algorithm] = struct{}{}
		algorithms = append(algorithms, algorithm)
	}
	if len(algorithms) == 0 {
		return errors.New("oauth.algorithms: at least one signing algorithm is required")
	}
	o.Algorithms = algorithms

	skew, err := time.ParseDuration(o.ClockSkew)
	if err != nil {
		return fmt.Errorf("oauth.clock_skew: %w", err)
	}
	if skew < 0 || skew > 5*time.Minute {
		return errors.New("oauth.clock_skew: must be between 0 and 5m")
	}
	o.ClockSkewDuration = skew
	return nil
}

// validateObservability validates the metrics listener, OTLP endpoint and
// trace sampling settings.
func (c *Config) validateObservability() error {
	o := &c.Observability
	o.MetricsListen = strings.TrimSpace(o.MetricsListen)
	if o.MetricsListen != "" {
		if err := validateListen(o.MetricsListen); err != nil {
			return fmt.Errorf("observability.metrics_listen: %w", err)
		}
	}

	o.OTLPEndpoint = strings.TrimSpace(o.OTLPEndpoint)
	if o.OTLPEndpoint != "" {
		parsed, err := url.Parse(o.OTLPEndpoint)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return errors.New("observability.otlp_endpoint: must be an absolute http(s) URL")
		}
	}

	if o.TraceSampleRatio < 0 || o.TraceSampleRatio > 1 {
		return fmt.Errorf("observability.trace_sample_ratio: must be between 0 and 1, got %v", o.TraceSampleRatio)
	}

	o.ServiceName = strings.TrimSpace(o.ServiceName)
	if o.ServiceName == "" {
		return errors.New("observability.service_name: must not be empty")
	}
	o.Environment = strings.TrimSpace(o.Environment)
	if o.Environment == "" {
		return errors.New("observability.environment: must not be empty")
	}
	return nil
}

// validateRemoteURL accepts absolute http(s) URLs, with plain HTTP only for
// loopback development endpoints.
func validateRemoteURL(raw, name string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("%s: must be a valid absolute URL", name)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return fmt.Errorf("%s: plain HTTP is only allowed for loopback hosts", name)
	default:
		return fmt.Errorf("%s: scheme must be https", name)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateConnectorEndpoints(connectors []ConnectorEndpoint) error {
	seen := make(map[string]struct{}, len(connectors))
	for i, endpoint := range connectors {
		accountID := strings.TrimSpace(endpoint.AccountID)
		address := strings.TrimSpace(endpoint.Address)
		if accountID == "" {
			return fmt.Errorf("gateway.connectors[%d].account_id: required", i)
		}
		parts := strings.SplitN(accountID, ":", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("gateway.connectors[%d].account_id: want <connector>:<account>", i)
		}
		if address == "" {
			return fmt.Errorf("gateway.connectors[%d].address: required", i)
		}
		if _, exists := seen[accountID]; exists {
			return fmt.Errorf("gateway.connectors: duplicate account id %q", accountID)
		}
		seen[accountID] = struct{}{}
	}
	return nil
}

// ValidateTelegram validates and resolves the Telegram connector settings. It
// is called by the connector and login commands, not by the gateway.
func (c *Config) ValidateTelegram() error {
	t := &c.Telegram
	t.AccountID = strings.TrimSpace(t.AccountID)
	if t.AccountID == "" {
		t.AccountID = "tg:personal"
	}
	parts := strings.SplitN(t.AccountID, ":", 2)
	if len(parts) != 2 || parts[0] != "tg" || parts[1] == "" {
		return errors.New("telegram.account_id: want tg:<account>")
	}

	t.Mode = strings.ToLower(strings.TrimSpace(t.Mode))
	switch t.Mode {
	case "user", "bot":
	default:
		return errors.New("telegram.mode: must be user or bot")
	}
	if t.APIID <= 0 {
		return errors.New("telegram.api_id: must be a positive integer")
	}

	apiHash, err := resolveSecret(t.APIHash, t.APIHashFile, "telegram.api_hash")
	if err != nil {
		return err
	}
	t.APIHashValue = apiHash

	if t.Mode == "bot" {
		botToken, err := resolveSecret(t.BotToken, t.BotTokenFile, "telegram.bot_token")
		if err != nil {
			return err
		}
		t.BotTokenValue = botToken
	} else {
		t.BotTokenValue = ""
	}

	keyRaw, err := resolveSecret(t.SessionKey, t.SessionKeyFile, "telegram.session_key")
	if err != nil {
		return err
	}
	key, err := decodeKey32(keyRaw, "telegram.session_key")
	if err != nil {
		return err
	}
	t.SessionKeyBytes = key

	if err := validateListen(t.GRPCListen); err != nil {
		return fmt.Errorf("telegram.grpc_listen: %w", err)
	}

	maxFloodWait, err := time.ParseDuration(t.MaxFloodWait)
	if err != nil {
		return fmt.Errorf("telegram.max_flood_wait: %w", err)
	}
	if maxFloodWait <= 0 || maxFloodWait > 5*time.Minute {
		return errors.New("telegram.max_flood_wait: must be between 0 and 5m")
	}
	t.MaxFloodWaitDuration = maxFloodWait

	if t.RateLimitPerSecond <= 0 || t.RateLimitPerSecond > 1000 {
		return errors.New("telegram.rate_limit_per_second: must be between 1 and 1000")
	}
	if t.RateLimitBurst <= 0 || t.RateLimitBurst > 1000 {
		return errors.New("telegram.rate_limit_burst: must be between 1 and 1000")
	}

	allowed := make([]string, 0, len(t.SendAllowlist))
	for _, chatID := range t.SendAllowlist {
		chatID = strings.TrimSpace(chatID)
		if chatID == "" {
			continue
		}
		if !strings.HasPrefix(chatID, t.AccountID+":") || len(chatID) == len(t.AccountID)+1 {
			return fmt.Errorf("telegram.send_allowlist: %q does not belong to account %q", chatID, t.AccountID)
		}
		allowed = append(allowed, chatID)
	}
	t.SendAllowlist = allowed
	return nil
}

// whatsappSchemaPattern limits store schema names to safe identifiers: the name
// is interpolated as a quoted SQL identifier by the connector.
var whatsappSchemaPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ValidateWhatsApp validates and resolves the WhatsApp connector settings. It
// is called by the connector and pair commands, not by the gateway.
func (c *Config) ValidateWhatsApp() error {
	w := &c.WhatsApp
	w.AccountID = strings.TrimSpace(w.AccountID)
	if w.AccountID == "" {
		w.AccountID = "wa:main"
	}
	parts := strings.SplitN(w.AccountID, ":", 2)
	if len(parts) != 2 || parts[0] != "wa" || parts[1] == "" {
		return errors.New("whatsapp.account_id: want wa:<account>")
	}

	if err := validateListen(w.GRPCListen); err != nil {
		return fmt.Errorf("whatsapp.grpc_listen: %w", err)
	}

	w.StoreSchema = strings.TrimSpace(w.StoreSchema)
	if w.StoreSchema == "" {
		w.StoreSchema = "wa_store"
	}
	if !whatsappSchemaPattern.MatchString(w.StoreSchema) {
		return errors.New("whatsapp.store_schema: must be a lowercase SQL identifier")
	}
	storeDSN, err := resolveOptionalSecret(w.StoreDSN, w.StoreDSNFile, "whatsapp.store_dsn")
	if err != nil {
		return err
	}
	if storeDSN == "" {
		storeDSN = c.Database.URL
	}
	storeURL, err := withSearchPath(storeDSN, w.StoreSchema)
	if err != nil {
		return fmt.Errorf("whatsapp.store_dsn: %w", err)
	}
	w.StoreURL = storeURL

	syncTimeout, err := time.ParseDuration(w.PairSyncTimeout)
	if err != nil {
		return fmt.Errorf("whatsapp.pair_sync_timeout: %w", err)
	}
	if syncTimeout < 0 || syncTimeout > 30*time.Minute {
		return errors.New("whatsapp.pair_sync_timeout: must be between 0 and 30m")
	}
	w.PairSyncTimeoutDuration = syncTimeout

	allowed := make([]string, 0, len(w.SendAllowlist))
	for _, chatID := range w.SendAllowlist {
		chatID = strings.TrimSpace(chatID)
		if chatID == "" {
			continue
		}
		if !strings.HasPrefix(chatID, w.AccountID+":") || len(chatID) == len(w.AccountID)+1 {
			return fmt.Errorf("whatsapp.send_allowlist: %q does not belong to account %q", chatID, w.AccountID)
		}
		allowed = append(allowed, chatID)
	}
	w.SendAllowlist = allowed
	return nil
}

// withSearchPath forces the search_path of a Postgres URL to schema so the
// whatsmeow tables are created in and read from that schema.
func withSearchPath(raw, schema string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("must be a valid postgres:// URL")
	}
	switch parsed.Scheme {
	case "postgres", "postgresql":
	default:
		return "", errors.New("must use the postgres:// or postgresql:// scheme")
	}
	if parsed.Host == "" {
		return "", errors.New("must include a host")
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func resolveOptionalSecret(value, path, name string) (string, error) {
	value, path = strings.TrimSpace(value), strings.TrimSpace(path)
	if value == "" && path == "" {
		return "", nil
	}
	return resolveSecret(value, path, name)
}

func resolveSecret(value, path, name string) (string, error) {
	value, path = strings.TrimSpace(value), strings.TrimSpace(path)
	switch {
	case value != "" && path != "":
		return "", fmt.Errorf("%s: set either the value or the file, not both", name)
	case path != "":
		raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied secret file path
		if err != nil {
			return "", fmt.Errorf("%s: read secret file: %w", name, err)
		}
		resolved := strings.TrimSpace(string(raw))
		if resolved == "" {
			return "", fmt.Errorf("%s: secret file is empty", name)
		}
		return resolved, nil
	case value != "":
		return value, nil
	default:
		return "", fmt.Errorf("%s is required", name)
	}
}

func decodeKey32(raw, name string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if decoded, err := hex.DecodeString(raw); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		if decoded, err := encoding.DecodeString(raw); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("%s: must decode to 32 bytes (base64 or hex)", name)
}

func validateDatabaseURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("database.url: must be a valid postgres:// URL")
	}
	switch parsed.Scheme {
	case "postgres", "postgresql":
	default:
		return errors.New("database.url: must use the postgres:// or postgresql:// scheme")
	}
	if parsed.Host == "" {
		return errors.New("database.url: must include a host")
	}
	return nil
}

func validateListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

func validatePublicURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("gateway.public_url: must be a valid absolute URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("gateway.public_url: scheme must be http or https")
	}
	if parsed.Host == "" {
		return errors.New("gateway.public_url: must include a host")
	}
	return nil
}
