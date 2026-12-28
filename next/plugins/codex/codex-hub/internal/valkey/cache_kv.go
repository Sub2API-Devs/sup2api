package valkey

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
)

const RevokedAPIKeyTombstoneTTL = 30 * time.Second

// EngineKVEntry holds a preloaded persistent simulation KV value and its optional expiry timestamp.
type EngineKVEntry struct {
	Value     []byte
	ExpiresAt time.Time
}

// GetCachedAPIKey reads cached API key metadata by SHA-256 hash (or raw key, which is hashed automatically).
// Revocation tombstones (status != "active") return ErrNotFound while blocking concurrent NX cache fills.
func (c *Client) GetCachedAPIKey(ctx context.Context, keyOrHash string) (*CachedAPIKey, error) {
	hash := crypto.NormalizeKeyHash(keyOrHash)
	if hash == "" {
		return nil, ErrNotFound
	}
	raw, err := c.rdb.Get(ctx, c.apiKeyCacheKey(hash)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("valkey: get cached api key: %w", err)
	}
	var entry CachedAPIKey
	if err := json.Unmarshal(raw, &entry); err != nil {
		return nil, fmt.Errorf("valkey: unmarshal cached api key: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(entry.Status), "active") {
		return nil, ErrNotFound
	}
	return &entry, nil
}

// SetCachedAPIKey caches API key metadata under its SHA-256 hash using NX so an
// in-flight PostgreSQL lookup can never overwrite a revocation tombstone.
func (c *Client) SetCachedAPIKey(ctx context.Context, keyOrHash string, entry CachedAPIKey, ttl time.Duration) error {
	hash := crypto.NormalizeKeyHash(keyOrHash)
	if hash == "" || ttl <= 0 {
		return ErrInvalidInput
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("valkey: marshal cached api key: %w", err)
	}
	resErr := c.rdb.SetArgs(ctx, c.apiKeyCacheKey(hash), raw, redis.SetArgs{
		Mode: "NX",
		TTL:  ttl,
	}).Err()
	if errors.Is(resErr, redis.Nil) {
		return nil
	}
	return resErr
}

// InvalidateAPIKey writes a short-lived revocation tombstone for a cached API key hash (or raw key).
func (c *Client) InvalidateAPIKey(ctx context.Context, keyOrHash string) error {
	err := c.InvalidateAPIKeysWithError(ctx, keyOrHash)
	if err != nil {
		slog.Default().Error("valkey: failed to invalidate cached api keys after retry", "count", 1, "error", err.Error())
	}
	return err
}

// InvalidateAPIKeys writes short-lived revocation tombstones for one or more API key hashes
// (matches store.Options.OnKeyInvalidated) so concurrent NX cache fills cannot resurrect revoked keys.
func (c *Client) InvalidateAPIKeys(ctx context.Context, keysOrHashes ...string) {
	if err := c.InvalidateAPIKeysWithError(ctx, keysOrHashes...); err != nil {
		slog.Default().Error("valkey: failed to invalidate cached api keys after retry", "count", len(keysOrHashes), "error", err.Error())
	}
}

// InvalidateAPIKeysWithError writes revocation tombstones in a pipeline, retrying once on transient failure.
func (c *Client) InvalidateAPIKeysWithError(ctx context.Context, keysOrHashes ...string) error {
	keys := make([]string, 0, len(keysOrHashes))
	for _, item := range keysOrHashes {
		if h := crypto.NormalizeKeyHash(item); h != "" {
			keys = append(keys, c.apiKeyCacheKey(h))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	tombstone, err := json.Marshal(CachedAPIKey{Status: "revoked"})
	if err != nil {
		return err
	}
	err = c.execInvalidateTombstones(ctx, keys, tombstone)
	if err == nil {
		return nil
	}
	time.Sleep(20 * time.Millisecond)
	if retryErr := c.execInvalidateTombstones(ctx, keys, tombstone); retryErr != nil {
		return fmt.Errorf("valkey: invalidate api keys: %w", retryErr)
	}
	return nil
}

func (c *Client) execInvalidateTombstones(ctx context.Context, keys []string, tombstone []byte) error {
	invCtx, cancel := detachInvalidateContext(ctx)
	defer cancel()
	pipe := c.rdb.Pipeline()
	for _, k := range keys {
		pipe.Set(invCtx, k, tombstone, RevokedAPIKeyTombstoneTTL)
	}
	_, err := pipe.Exec(invCtx)
	return err
}

func detachInvalidateContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, 3*time.Second)
}

// EngineKVSet writes one key into the simulation engine's persistent namespace with optional ttl (0 = no expiry).
func (c *Client) EngineKVSet(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error {
	redisKey, err := c.engineKVKey(ns, key)
	if err != nil {
		return err
	}
	if ttl < 0 {
		ttl = 0
	}
	return c.rdb.Set(ctx, redisKey, val, ttl).Err()
}

// EngineKVDelete deletes one key from the simulation engine's persistent namespace.
func (c *Client) EngineKVDelete(ctx context.Context, ns, key string) error {
	redisKey, err := c.engineKVKey(ns, key)
	if err != nil {
		return err
	}
	return c.rdb.Del(ctx, redisKey).Err()
}

// EngineKVLoadNamespace scans and loads all live key-value pairs and remaining PTTLs in namespace ns.
func (c *Client) EngineKVLoadNamespace(ctx context.Context, ns string) (map[string]EngineKVEntry, error) {
	nsPrefix, err := c.engineKVNamespacePrefix(ns)
	if err != nil {
		return nil, err
	}
	matchPattern := escapeRedisGlob(nsPrefix) + "*"
	out := make(map[string]EngineKVEntry)

	var cursor uint64
	for {
		keys, next, sErr := c.rdb.Scan(ctx, cursor, matchPattern, 200).Result()
		if sErr != nil {
			return nil, fmt.Errorf("valkey: scan namespace %s: %w", ns, sErr)
		}
		if err := c.fetchNamespaceBatch(ctx, nsPrefix, keys, out); err != nil {
			return nil, err
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return out, nil
}

func (c *Client) fetchNamespaceBatch(ctx context.Context, nsPrefix string, keys []string, dst map[string]EngineKVEntry) error {
	if len(keys) == 0 {
		return nil
	}
	pipe := c.rdb.Pipeline()
	getCmds := make([]*redis.StringCmd, len(keys))
	pttlCmds := make([]*redis.DurationCmd, len(keys))
	for i, fullKey := range keys {
		getCmds[i] = pipe.Get(ctx, fullKey)
		pttlCmds[i] = pipe.PTTL(ctx, fullKey)
	}
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return fmt.Errorf("valkey: pipeline namespace batch: %w", err)
	}

	now := time.Now().UTC()
	for i, fullKey := range keys {
		entry, keep, err := buildNamespaceEntry(getCmds[i], pttlCmds[i], now)
		if err != nil {
			return err
		}
		if keep {
			dst[strings.TrimPrefix(fullKey, nsPrefix)] = entry
		}
	}
	return nil
}

func buildNamespaceEntry(getCmd *redis.StringCmd, pttlCmd *redis.DurationCmd, now time.Time) (EngineKVEntry, bool, error) {
	val, gErr := getCmd.Bytes()
	if errors.Is(gErr, redis.Nil) {
		return EngineKVEntry{}, false, nil
	}
	if gErr != nil {
		return EngineKVEntry{}, false, fmt.Errorf("valkey: get namespace key: %w", gErr)
	}
	pttl, pErr := pttlCmd.Result()
	if pErr != nil {
		return EngineKVEntry{}, false, fmt.Errorf("valkey: pttl namespace key: %w", pErr)
	}
	if pttl == -2 || pttl == -2*time.Millisecond {
		return EngineKVEntry{}, false, nil
	}
	var expiresAt time.Time
	if pttl > 0 {
		expiresAt = now.Add(pttl)
	}
	return EngineKVEntry{Value: bytes.Clone(val), ExpiresAt: expiresAt}, true, nil
}

func (c *Client) apiKeyCacheKey(hash string) string {
	return c.prefix + "ak:" + hash
}

func (c *Client) engineKVNamespacePrefix(ns string) (string, error) {
	ns = strings.TrimSpace(ns)
	if ns == "" {
		return "", ErrInvalidInput
	}
	return c.prefix + "kv:" + url.QueryEscape(ns) + ":", nil
}

func (c *Client) engineKVKey(ns, key string) (string, error) {
	if key == "" {
		return "", ErrInvalidInput
	}
	nsPrefix, err := c.engineKVNamespacePrefix(ns)
	if err != nil {
		return "", err
	}
	return nsPrefix + key, nil
}

func escapeRedisGlob(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
