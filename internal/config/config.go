// Package config loads msgmcp configuration from defaults, an optional YAML
// file and environment variables, in increasing order of precedence.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/logging"
	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// Config is the full msgmcp configuration.
type Config struct {
	Log      Log      `koanf:"log"`
	Database Database `koanf:"database"`
	Gateway  Gateway  `koanf:"gateway"`
}

// Log configures logging.
type Log struct {
	Level  string `koanf:"level"`
	Format string `koanf:"format"`
}

// Database configures the Postgres connection pool.
type Database struct {
	URL      string `koanf:"url"`
	MaxConns int32  `koanf:"max_conns"`
}

// Gateway configures the HTTP gateway.
type Gateway struct {
	Listen          string `koanf:"listen"`
	PublicURL       string `koanf:"public_url"`
	ShutdownTimeout string `koanf:"shutdown_timeout"`
	// FakeConnector enables the deterministic in-process demo connector. It is
	// for development only and must stay false in production.
	FakeConnector bool `koanf:"fake_connector"`
	// Shutdown is the parsed ShutdownTimeout. It is derived during validation
	// and cannot be set directly.
	Shutdown time.Duration `koanf:"-"`
}

var defaults = map[string]any{
	"log.level":                "info",
	"log.format":               "json",
	"database.max_conns":       10,
	"gateway.listen":           "127.0.0.1:8080",
	"gateway.public_url":       "http://127.0.0.1:8080",
	"gateway.shutdown_timeout": "10s",
	"gateway.fake_connector":   false,
}

// envKeys maps the supported environment variables to koanf keys. Empty values
// are treated as unset.
var envKeys = map[string]string{
	"MSGMCP_LOG_LEVEL":                "log.level",
	"MSGMCP_LOG_FORMAT":               "log.format",
	"MSGMCP_DATABASE_URL":             "database.url",
	"MSGMCP_DATABASE_MAX_CONNS":       "database.max_conns",
	"MSGMCP_GATEWAY_LISTEN":           "gateway.listen",
	"MSGMCP_GATEWAY_PUBLIC_URL":       "gateway.public_url",
	"MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT": "gateway.shutdown_timeout",
	"MSGMCP_GATEWAY_FAKE_CONNECTOR":   "gateway.fake_connector",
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
	if err := k.Load(confmap.Provider(envOverrides(), "."), nil); err != nil {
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

func envOverrides() map[string]any {
	overrides := make(map[string]any, len(envKeys))
	for env, key := range envKeys {
		if value := os.Getenv(env); value != "" {
			overrides[key] = value
		}
	}
	return overrides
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

	if c.Database.URL == "" {
		return errors.New("database.url is required (set MSGMCP_DATABASE_URL)")
	}
	if err := validateDatabaseURL(c.Database.URL); err != nil {
		return err
	}
	if c.Database.MaxConns < 1 || c.Database.MaxConns > 1000 {
		return fmt.Errorf("database.max_conns: must be between 1 and 1000, got %d", c.Database.MaxConns)
	}

	if err := validateListen(c.Gateway.Listen); err != nil {
		return err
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

	return nil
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
		return fmt.Errorf("gateway.listen: %w", err)
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return fmt.Errorf("gateway.listen: invalid port %q", port)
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
