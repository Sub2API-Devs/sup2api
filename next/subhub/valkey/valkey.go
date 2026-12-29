// Package valkey keeps the live state of a Hub in Valkey: console sessions, API key cache, authorization sessions,
// distributed locks, login throttling, persistent engine state and the single-instance lease.
package valkey

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const MaxSessionAge = 7 * 24 * time.Hour

var (
	ErrNotFound     = errors.New("valkey: key not found")
	ErrInvalidInput = errors.New("valkey: invalid input")
)

var unlockLua = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)

// Options configures a Valkey/Redis connection and the names a Hub uses in it.
type Options struct {
	RedisURL string
	RedisDB  int
	// Prefix starts every key except the default lease key; empty means DefaultPrefix.
	Prefix        string
	DefaultPrefix string
	// LeaseKey names the single-instance lease. It is used as is under DefaultPrefix and prefixed otherwise.
	LeaseKey string
	// ServiceName and IgnoreLeaseEnv are only used in messages.
	ServiceName    string
	IgnoreLeaseEnv string
	// SessionPrefix starts console session tokens; empty means hubcore.DefaultSessionPrefix.
	SessionPrefix string
}

// OptionsFor returns the options of the Hub id with the connection settings of cfg.
func OptionsFor(id hubcore.HubIdentity, cfg *config.Config) Options {
	return Options{
		RedisURL:       cfg.RedisURL,
		RedisDB:        cfg.RedisDB,
		Prefix:         cfg.RedisPrefix,
		DefaultPrefix:  id.RedisPrefix,
		LeaseKey:       id.LeaseKey,
		ServiceName:    id.ServiceName,
		IgnoreLeaseEnv: id.Env("IGNORE_SINGLETON_LEASE"),
		SessionPrefix:  id.SessionTokenPrefix(),
	}
}

// SessionData stores console session identity in Valkey under a hashed token key.
type SessionData struct {
	UserID    int64     `json:"user_id"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// CachedAPIKey stores resolved API key metadata in Valkey under a SHA-256 key hash.
type CachedAPIKey struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	AccountID int64  `json:"account_id,omitempty"`
	KeyPrefix string `json:"key_prefix"`
	Status    string `json:"status"`
}

// Client wraps go-redis operations for Hub sessions, locks, key cache, and EngineKV.
type Client struct {
	rdb    redis.UniversalClient
	prefix string
	opts   Options
}

// Open parses opts.RedisURL (supporting redis:// and rediss:// TLS), applies
// opts.RedisDB when >= 0, and returns a Client.
func Open(opts Options) (*Client, error) {
	if strings.TrimSpace(opts.RedisURL) == "" {
		return nil, errors.New("valkey: RedisURL is required")
	}
	parsed, err := redis.ParseURL(strings.TrimSpace(opts.RedisURL))
	if err != nil {
		// Never wrap redis.ParseURL error directly if it might echo URL secrets.
		return nil, errors.New("valkey: invalid REDIS_URL")
	}
	if opts.RedisDB >= 0 {
		parsed.DB = opts.RedisDB
	}
	if strings.TrimSpace(opts.Prefix) == "" && strings.TrimSpace(opts.DefaultPrefix) == "" {
		return nil, errors.New("valkey: Prefix or DefaultPrefix is required")
	}
	return New(redis.NewClient(parsed), opts), nil
}

// OpenFromConfig opens the client of the Hub cfg was loaded for.
func OpenFromConfig(cfg *config.Config) (*Client, error) {
	if cfg == nil {
		return nil, errors.New("valkey: nil config")
	}
	return Open(OptionsFor(cfg.Identity(), cfg))
}

// New wraps an existing redis.UniversalClient; the connection fields of opts are ignored.
func New(rdb redis.UniversalClient, opts Options) *Client {
	if strings.TrimSpace(opts.Prefix) == "" {
		opts.Prefix = opts.DefaultPrefix
	}
	opts.SessionPrefix = cmp.Or(opts.SessionPrefix, hubcore.DefaultSessionPrefix)
	opts.ServiceName = cmp.Or(opts.ServiceName, "hub")
	return &Client{rdb: rdb, prefix: opts.Prefix, opts: opts}
}

// Ping verifies connectivity to Valkey.
func (c *Client) Ping(ctx context.Context) error {
	return c.rdb.Ping(ctx).Err()
}

// Close closes the underlying Valkey client pool.
func (c *Client) Close() error {
	if c == nil || c.rdb == nil {
		return nil
	}
	return c.rdb.Close()
}

// CreateSession generates an opaque console session token and persists only
// its SHA-256 hash in Valkey with ttl.
func (c *Client) CreateSession(ctx context.Context, userID int64, role string, ttl time.Duration) (string, error) {
	if userID <= 0 || strings.TrimSpace(role) == "" || ttl <= 0 {
		return "", ErrInvalidInput
	}
	raw, hash, err := crypto.GenerateSessionToken(c.opts.SessionPrefix)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(SessionData{
		UserID:    userID,
		Role:      strings.TrimSpace(role),
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		return "", fmt.Errorf("valkey: marshal session: %w", err)
	}
	if err := c.rdb.Set(ctx, c.sessionKey(hash), payload, ttl).Err(); err != nil {
		return "", fmt.Errorf("valkey: store session: %w", err)
	}
	return raw, nil
}

// GetSession looks up a session token by its SHA-256 hash and extends
// its TTL to slideTTL when slideTTL > 0.
func (c *Client) GetSession(ctx context.Context, rawToken string, slideTTL time.Duration) (*SessionData, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, c.opts.SessionPrefix) {
		return nil, ErrNotFound
	}
	key := c.sessionKey(crypto.HashToken(rawToken))

	var raw []byte
	var err error
	if slideTTL > 0 {
		raw, err = c.rdb.GetEx(ctx, key, slideTTL).Bytes()
	} else {
		raw, err = c.rdb.Get(ctx, key).Bytes()
	}
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("valkey: get session: %w", err)
	}
	var data SessionData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("valkey: unmarshal session: %w", err)
	}
	if data.CreatedAt.IsZero() || time.Since(data.CreatedAt) > MaxSessionAge {
		_ = c.rdb.Del(ctx, key).Err()
		return nil, ErrNotFound
	}
	return &data, nil
}

// DeleteSession deletes a session token by its SHA-256 hash.
func (c *Client) DeleteSession(ctx context.Context, rawToken string) error {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, c.opts.SessionPrefix) {
		return nil
	}
	key := c.sessionKey(crypto.HashToken(rawToken))
	return c.rdb.Del(ctx, key).Err()
}

// SaveOAuthSession persists temporary state for an OAuth or Device Code login flow.
func (c *Client) SaveOAuthSession(ctx context.Context, flow, sessionID string, payload []byte, ttl time.Duration) error {
	key, err := c.oauthKey(flow, sessionID)
	if err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidInput
	}
	return c.rdb.Set(ctx, key, payload, ttl).Err()
}

// GetOAuthSession retrieves temporary OAuth flow state, or ErrNotFound if missing/expired.
func (c *Client) GetOAuthSession(ctx context.Context, flow, sessionID string) ([]byte, error) {
	key, err := c.oauthKey(flow, sessionID)
	if err != nil {
		return nil, err
	}
	raw, err := c.rdb.Get(ctx, key).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("valkey: get oauth session: %w", err)
	}
	return raw, nil
}

// DeleteOAuthSession removes temporary OAuth flow state.
func (c *Client) DeleteOAuthSession(ctx context.Context, flow, sessionID string) error {
	key, err := c.oauthKey(flow, sessionID)
	if err != nil {
		return err
	}
	return c.rdb.Del(ctx, key).Err()
}

// AcquireLock attempts to acquire a non-blocking distributed lock under an explicit owner token.
func (c *Client) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("valkey: client is nil")
	}
	name = strings.TrimSpace(name)
	owner = strings.TrimSpace(owner)
	if name == "" || owner == "" || ttl <= 0 {
		return false, ErrInvalidInput
	}
	lockKey := c.prefix + "lock:" + name
	resErr := c.rdb.SetArgs(ctx, lockKey, owner, redis.SetArgs{
		Mode: "NX",
		TTL:  ttl,
	}).Err()
	if errors.Is(resErr, redis.Nil) {
		return false, nil
	}
	if resErr != nil {
		return false, fmt.Errorf("valkey: acquire lock %s: %w", name, resErr)
	}
	return true, nil
}

// RenewLock atomically extends the distributed lock TTL via PEXPIRE only if owner still holds it.
func (c *Client) RenewLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("valkey: client is nil")
	}
	name = strings.TrimSpace(name)
	owner = strings.TrimSpace(owner)
	if name == "" || owner == "" || ttl <= 0 {
		return false, ErrInvalidInput
	}
	ms := max(ttl.Milliseconds(), 1)
	n, err := renewLeaseLua.Run(ctx, c.rdb, []string{c.prefix + "lock:" + name}, owner, ms).Int64()
	if err != nil {
		return false, fmt.Errorf("valkey: renew lock %s: %w", name, err)
	}
	return n == 1, nil
}

// ReleaseLock deletes the distributed lock in Valkey only if owner still holds it.
func (c *Client) ReleaseLock(ctx context.Context, name, owner string) error {
	if c == nil || c.rdb == nil {
		return nil
	}
	name = strings.TrimSpace(name)
	owner = strings.TrimSpace(owner)
	if name == "" || owner == "" {
		return nil
	}
	err := unlockLua.Run(ctx, c.rdb, []string{c.prefix + "lock:" + name}, owner).Err()
	if err != nil && !errors.Is(err, redis.Nil) {
		return fmt.Errorf("valkey: release lock %s: %w", name, err)
	}
	return nil
}

// TryLock attempts to acquire a non-blocking distributed lock for ttl. When ok
// is true, the caller must invoke unlock when finished.
func (c *Client) TryLock(ctx context.Context, name string, ttl time.Duration) (unlock func(context.Context), ok bool, err error) {
	name = strings.TrimSpace(name)
	if name == "" || ttl <= 0 {
		return nil, false, ErrInvalidInput
	}
	var tokenBuf [16]byte
	if _, rErr := io.ReadFull(rand.Reader, tokenBuf[:]); rErr != nil {
		return nil, false, fmt.Errorf("valkey: lock token rand: %w", rErr)
	}
	owner := hex.EncodeToString(tokenBuf[:])
	acquired, err := c.AcquireLock(ctx, name, owner, ttl)
	if err != nil || !acquired {
		return nil, false, err
	}
	release := func(uCtx context.Context) {
		_ = c.ReleaseLock(uCtx, name, owner)
	}
	return release, true, nil
}

func (c *Client) sessionKey(hash string) string {
	return c.prefix + "sess:" + hash
}

func (c *Client) oauthKey(flow, sessionID string) (string, error) {
	flow = strings.TrimSpace(flow)
	sessionID = strings.TrimSpace(sessionID)
	if flow == "" || sessionID == "" {
		return "", ErrInvalidInput
	}
	return c.prefix + "oauth:" + url.QueryEscape(flow) + ":" + url.QueryEscape(sessionID), nil
}
