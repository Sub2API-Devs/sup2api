package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultListenAddr    = ":18900"
	DefaultDBSchema      = "codex_hub"
	DefaultPGMaxConns    = 15
	DefaultRedisDB       = 1
	DefaultRedisPrefix   = "cxhub:"
	DefaultAdminUsername = "admin"
	DefaultLogLevel      = "info"
	DefaultMaxBodyMB     = 256
)

var schemaRegex = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidateSchema checks that schema is a safe unquoted PostgreSQL identifier
// and forbids shared or system schemas ("public", "pg_catalog", "information_schema", "pg_toast*").
func ValidateSchema(schema string) error {
	if !schemaRegex.MatchString(schema) {
		return fmt.Errorf("config: invalid database schema %q (must match ^[a-z_][a-z0-9_]{0,62}$)", schema)
	}
	if isForbiddenSchema(schema) {
		return fmt.Errorf("config: forbidden database schema %q (codex-hub requires a dedicated non-public schema)", schema)
	}
	return nil
}

func isForbiddenSchema(schema string) bool {
	switch schema {
	case "public", "pg_catalog", "information_schema":
		return true
	default:
		return strings.HasPrefix(schema, "pg_toast")
	}
}

// Config holds runtime configuration for the standalone codex-hub service.
type Config struct {
	ListenAddr           string
	LogLevel             string
	DatabaseURL          string
	DBSchema             string
	PGMaxConns           int
	RedisURL             string
	RedisDB              int
	RedisPrefix          string
	MasterKey            string
	AdminUsername        string
	AdminPassword        string
	BootstrapAdminAPIKey string
	CLIBin               string
	AllowDirectFallback  bool
	AllowPrivateUpstream bool
	AllowPrivateProxy    bool
	TrustedProxies       []string
	AuthBaseURL          string
	ChatGPTBaseURL       string
	MaxBodyMB            int
	IgnoreSingletonLease bool
}

// FromEnv loads and validates Config from process environment variables.
func FromEnv() (*Config, error) {
	return FromLookup(os.Getenv)
}

// FromLookup loads and validates Config using the provided variable reader.
func FromLookup(getenv func(string) string) (*Config, error) {
	if getenv == nil {
		return nil, errors.New("config: nil lookup function")
	}

	listen := strings.TrimSpace(getenv("CODEX_HUB_LISTEN"))
	if listen == "" {
		listen = DefaultListenAddr
	}

	dbURL := strings.TrimSpace(getenv("DATABASE_URL"))
	if dbURL == "" {
		return nil, errors.New("config: DATABASE_URL is required")
	}

	schema := strings.TrimSpace(getenv("CODEX_HUB_SCHEMA"))
	if schema == "" {
		schema = DefaultDBSchema
	}
	if err := ValidateSchema(schema); err != nil {
		return nil, err
	}

	maxConns := DefaultPGMaxConns
	if raw := strings.TrimSpace(getenv("CODEX_HUB_PG_MAX_CONNS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return nil, errors.New("config: CODEX_HUB_PG_MAX_CONNS must be a positive integer")
		}
		maxConns = n
	}

	redisURL := strings.TrimSpace(getenv("REDIS_URL"))
	if redisURL == "" {
		return nil, errors.New("config: REDIS_URL is required")
	}
	if err := validateRedisURL(redisURL); err != nil {
		return nil, err
	}

	redisDB := DefaultRedisDB
	if raw := strings.TrimSpace(getenv("CODEX_HUB_REDIS_DB")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < -1 {
			return nil, errors.New("config: CODEX_HUB_REDIS_DB must be an integer >= -1")
		}
		redisDB = n
	}

	redisPrefix := getenv("CODEX_HUB_REDIS_PREFIX")
	if strings.TrimSpace(redisPrefix) == "" {
		redisPrefix = DefaultRedisPrefix
	}

	masterKey := strings.TrimSpace(getenv("CODEX_HUB_MASTER_KEY"))
	if masterKey == "" {
		return nil, errors.New("config: CODEX_HUB_MASTER_KEY is required")
	}

	adminUser := strings.TrimSpace(getenv("CODEX_HUB_ADMIN_USERNAME"))
	if adminUser == "" {
		adminUser = DefaultAdminUsername
	}

	allowPrivate, err := parseOptionalBool(getenv("CODEX_HUB_ALLOW_PRIVATE"), "CODEX_HUB_ALLOW_PRIVATE")
	if err != nil {
		return nil, err
	}
	allowPrivateProxy, err := parseOptionalBool(getenv("CODEX_HUB_ALLOW_PRIVATE_PROXY"), "CODEX_HUB_ALLOW_PRIVATE_PROXY")
	if err != nil {
		return nil, err
	}
	trustedProxies, err := parseTrustedProxies(getenv("CODEX_HUB_TRUSTED_PROXIES"))
	if err != nil {
		return nil, err
	}
	allowDirectFallback, err := parseOptionalBool(getenv("CODEX_HUB_ALLOW_DIRECT_FALLBACK"), "CODEX_HUB_ALLOW_DIRECT_FALLBACK")
	if err != nil {
		return nil, err
	}
	ignoreSingletonLease, err := parseOptionalBool(getenv("CODEX_HUB_IGNORE_SINGLETON_LEASE"), "CODEX_HUB_IGNORE_SINGLETON_LEASE")
	if err != nil {
		return nil, err
	}

	maxBodyMB := DefaultMaxBodyMB
	if raw := strings.TrimSpace(getenv("CODEX_HUB_MAX_BODY_MB")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n <= 0 {
			return nil, errors.New("config: CODEX_HUB_MAX_BODY_MB must be a positive integer")
		}
		maxBodyMB = n
	}

	logLevel := strings.ToLower(strings.TrimSpace(getenv("CODEX_HUB_LOG_LEVEL")))
	if logLevel == "" {
		logLevel = DefaultLogLevel
	}
	switch logLevel {
	case "debug", "info", "warn", "warning", "error":
	default:
		return nil, errors.New("config: CODEX_HUB_LOG_LEVEL must be debug, info, warn, or error")
	}

	return &Config{
		ListenAddr:           listen,
		LogLevel:             logLevel,
		DatabaseURL:          dbURL,
		DBSchema:             schema,
		PGMaxConns:           maxConns,
		RedisURL:             redisURL,
		RedisDB:              redisDB,
		RedisPrefix:          redisPrefix,
		MasterKey:            masterKey,
		AdminUsername:        adminUser,
		AdminPassword:        getenv("CODEX_HUB_ADMIN_PASSWORD"),
		BootstrapAdminAPIKey: strings.TrimSpace(getenv("CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY")),
		CLIBin:               strings.TrimSpace(getenv("CODEX_HUB_CLI_BIN")),
		AllowDirectFallback:  allowDirectFallback,
		AllowPrivateUpstream: allowPrivate,
		AllowPrivateProxy:    allowPrivateProxy,
		TrustedProxies:       trustedProxies,
		AuthBaseURL:          strings.TrimSpace(getenv("CODEX_HUB_AUTH_BASE_URL")),
		ChatGPTBaseURL:       strings.TrimSpace(getenv("CODEX_HUB_CHATGPT_BASE_URL")),
		MaxBodyMB:            maxBodyMB,
		IgnoreSingletonLease: ignoreSingletonLease,
	}, nil
}

// ParseLogLevel converts a log level string ("debug", "info", "warn", "error") into slog.Level.
func ParseLogLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func parseTrustedProxies(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{"127.0.0.1", "::1"}, nil
	}
	if strings.EqualFold(trimmed, "none") {
		return []string{}, nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		entry := strings.TrimSpace(p)
		if entry == "" {
			continue
		}
		if net.ParseIP(entry) == nil {
			if _, _, err := net.ParseCIDR(entry); err != nil {
				return nil, fmt.Errorf("config: CODEX_HUB_TRUSTED_PROXIES contains invalid IP or CIDR %q", entry)
			}
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return []string{"127.0.0.1", "::1"}, nil
	}
	return out, nil
}

func parseOptionalBool(raw, name string) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, nil
	}
	b, err := parseBool(trimmed)
	if err != nil {
		return false, fmt.Errorf("config: %s must be a boolean", name)
	}
	return b, nil
}

func validateRedisURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		// Never wrap url.Error directly because it echoes credentials.
		return errors.New("config: REDIS_URL is malformed")
	}
	switch strings.ToLower(u.Scheme) {
	case "redis", "rediss", "unix":
		return nil
	default:
		return errors.New("config: REDIS_URL scheme must be redis://, rediss://, or unix://")
	}
}

func parseBool(raw string) (bool, error) {
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return strconv.ParseBool(raw)
	}
}
