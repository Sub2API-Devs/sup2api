// Package config loads the settings every Hub shares from environment variables named after its HubIdentity.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	DefaultPGMaxConns    = 15
	DefaultAdminUsername = "admin"
	DefaultLogLevel      = "info"
	DefaultMaxBodyMB     = 320 // the core takes 256 by default; what it makes of a request may be longer

	// MaxBodyLimitMB is the most MAX_BODY_MB and MAX_INFLIGHT_BODY_MB may be, as in the core: in bytes it is far
	// from overflowing.
	MaxBodyLimitMB = 65536
)

var schemaRegex = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidateSchema checks that schema is a safe unquoted PostgreSQL identifier
// and forbids shared or system schemas ("public", "pg_catalog", "information_schema", "pg_toast*").
func ValidateSchema(schema string) error {
	if !schemaRegex.MatchString(schema) {
		return fmt.Errorf("config: invalid database schema %q (must match ^[a-z_][a-z0-9_]{0,62}$)", schema)
	}
	if isForbiddenSchema(schema) {
		return fmt.Errorf("config: forbidden database schema %q (a hub requires a dedicated non-public schema)", schema)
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

// Config holds runtime configuration for a standalone Hub service.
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
	StateDir             string
	AllowPrivateUpstream bool
	AllowPrivateProxy    bool
	TrustedProxies       []string
	MaxBodyMB            int
	MaxInflightBodyMB    int // of all data-plane requests together; 0 is no limit
	IgnoreSingletonLease bool

	identity hubcore.HubIdentity
	getenv   func(string) string
}

// Shared returns c. A Hub's own configuration embeds Config and so has this method too.
func (c *Config) Shared() *Config { return c }

// Identity returns the identity the configuration was loaded for.
func (c *Config) Identity() hubcore.HubIdentity { return c.identity }

// ExtraEnv returns the trimmed value of a variable only this Hub knows, by its suffix after the prefix. It reads
// the source the rest of the configuration came from.
func (c *Config) ExtraEnv(suffix string) string {
	if c == nil || c.getenv == nil {
		return ""
	}
	return strings.TrimSpace(c.getenv(c.identity.Env(suffix)))
}

// FromEnv loads and validates Config from the process environment.
func FromEnv(id hubcore.HubIdentity) (*Config, error) {
	return FromLookup(id, os.Getenv)
}

// FromLookup loads and validates Config using the provided variable reader. DATABASE_URL and REDIS_URL carry no
// prefix; every other variable is id.Env(suffix), with defaults taken from id.
func FromLookup(id hubcore.HubIdentity, getenv func(string) string) (*Config, error) {
	if getenv == nil {
		return nil, errors.New("config: nil lookup function")
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	env := envReader{id: id, getenv: getenv}

	dbURL := strings.TrimSpace(getenv("DATABASE_URL"))
	if dbURL == "" {
		return nil, errors.New("config: DATABASE_URL is required")
	}
	schema := cmp.Or(env.text("SCHEMA"), id.DefaultSchema)
	if err := ValidateSchema(schema); err != nil {
		return nil, err
	}
	redisURL := strings.TrimSpace(getenv("REDIS_URL"))
	if redisURL == "" {
		return nil, errors.New("config: REDIS_URL is required")
	}
	if err := validateRedisURL(redisURL); err != nil {
		return nil, err
	}
	redisPrefix := getenv(id.Env("REDIS_PREFIX"))
	if strings.TrimSpace(redisPrefix) == "" {
		redisPrefix = id.RedisPrefix
	}
	masterKey := env.text("MASTER_KEY")
	if masterKey == "" {
		return nil, fmt.Errorf("config: %s is required", id.Env("MASTER_KEY"))
	}

	cfg := &Config{
		ListenAddr:           cmp.Or(env.text("LISTEN"), id.DefaultAddr),
		LogLevel:             env.logLevel("LOG_LEVEL"),
		DatabaseURL:          dbURL,
		DBSchema:             schema,
		PGMaxConns:           env.positiveInt("PG_MAX_CONNS", DefaultPGMaxConns),
		RedisURL:             redisURL,
		RedisDB:              env.redisDB("REDIS_DB"),
		RedisPrefix:          redisPrefix,
		MasterKey:            masterKey,
		AdminUsername:        cmp.Or(env.text("ADMIN_USERNAME"), DefaultAdminUsername),
		AdminPassword:        getenv(id.Env("ADMIN_PASSWORD")),
		BootstrapAdminAPIKey: env.text("BOOTSTRAP_ADMIN_API_KEY"),
		CLIBin:               env.text("CLI_BIN"),
		StateDir:             env.text("STATE_DIR"),
		AllowPrivateUpstream: env.flag("ALLOW_PRIVATE"),
		AllowPrivateProxy:    env.flag("ALLOW_PRIVATE_PROXY"),
		TrustedProxies:       env.trustedProxies("TRUSTED_PROXIES"),
		MaxBodyMB:            env.bodyLimit("MAX_BODY_MB", env.positiveInt("MAX_BODY_MB", DefaultMaxBodyMB)),
		MaxInflightBodyMB:    env.bodyLimit("MAX_INFLIGHT_BODY_MB", env.nonNegativeInt("MAX_INFLIGHT_BODY_MB")),
		IgnoreSingletonLease: env.flag("IGNORE_SINGLETON_LEASE"),
		identity:             id,
		getenv:               getenv,
	}
	if env.err != nil {
		return nil, env.err
	}
	return cfg, nil
}

// envReader reads prefixed variables and keeps the first error.
type envReader struct {
	id     hubcore.HubIdentity
	getenv func(string) string
	err    error
}

func (r *envReader) text(suffix string) string {
	return strings.TrimSpace(r.getenv(r.id.Env(suffix)))
}

func (r *envReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("config: "+format, args...)
	}
}

func (r *envReader) positiveInt(suffix string, fallback int) int {
	raw := r.text(suffix)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		r.fail("%s must be a positive integer", r.id.Env(suffix))
	}
	return n
}

// nonNegativeInt reads a number that is 0 when unset.
func (r *envReader) nonNegativeInt(suffix string) int {
	raw := r.text(suffix)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		r.fail("%s must be an integer >= 0", r.id.Env(suffix))
	}
	return n
}

// bodyLimit checks mb, read from suffix, against MaxBodyLimitMB.
func (r *envReader) bodyLimit(suffix string, mb int) int {
	if mb > MaxBodyLimitMB {
		r.fail("%s must be at most %d", r.id.Env(suffix), MaxBodyLimitMB)
	}
	return mb
}

func (r *envReader) redisDB(suffix string) int {
	raw := r.text(suffix)
	if raw == "" {
		return r.id.RedisDB()
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < -1 {
		r.fail("%s must be an integer >= -1", r.id.Env(suffix))
	}
	return n
}

func (r *envReader) flag(suffix string) bool {
	raw := r.text(suffix)
	if raw == "" {
		return false
	}
	b, err := parseBool(raw)
	if err != nil {
		r.fail("%s must be a boolean", r.id.Env(suffix))
	}
	return b
}

func (r *envReader) logLevel(suffix string) string {
	level := cmp.Or(strings.ToLower(r.text(suffix)), DefaultLogLevel)
	switch level {
	case "debug", "info", "warn", "warning", "error":
	default:
		r.fail("%s must be debug, info, warn, or error", r.id.Env(suffix))
	}
	return level
}

func (r *envReader) trustedProxies(suffix string) []string {
	list, err := parseTrustedProxies(r.text(suffix))
	if err != nil {
		r.fail("%s %w", r.id.Env(suffix), err)
	}
	return list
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
				return nil, fmt.Errorf("contains invalid IP or CIDR %q", entry)
			}
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return []string{"127.0.0.1", "::1"}, nil
	}
	return out, nil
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
