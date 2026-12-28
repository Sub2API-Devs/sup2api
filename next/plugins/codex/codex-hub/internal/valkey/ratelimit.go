package valkey

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
)

const (
	LoginMaxUserFailures      = 5
	LoginMaxIPFailures        = 25
	DefaultLoginLockoutWindow = 15 * time.Minute
)

var checkLoginAllowedLua = redis.NewScript(`
local ipCount = tonumber(redis.call("GET", KEYS[1]) or "0")
if ipCount >= tonumber(ARGV[1]) then
	return 0
end
if KEYS[2] ~= "" then
	local userCount = tonumber(redis.call("GET", KEYS[2]) or "0")
	if userCount >= tonumber(ARGV[2]) then
		return 0
	end
end
return 1
`)

var recordLoginFailureLua = redis.NewScript(`
local ttlMs = tonumber(ARGV[1])
local ipCount = redis.call("INCR", KEYS[1])
if ipCount == 1 or redis.call("PTTL", KEYS[1]) < 0 then
	redis.call("PEXPIRE", KEYS[1], ttlMs)
end
if KEYS[2] ~= "" then
	local userCount = redis.call("INCR", KEYS[2])
	if userCount == 1 or redis.call("PTTL", KEYS[2]) < 0 then
		redis.call("PEXPIRE", KEYS[2], ttlMs)
	end
end
return ipCount
`)

// CheckLoginAllowed checks whether a login attempt from (ip, username) is within
// the per-(ip, username) (<= 5) and per-ip (<= 25) brute-force failure limits.
func (c *Client) CheckLoginAllowed(ctx context.Context, ip, username string) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("valkey: client is nil")
	}
	ipKey, userKey := c.loginFailureKeys(ip, username)
	n, err := checkLoginAllowedLua.Run(ctx, c.rdb, []string{ipKey, userKey}, LoginMaxIPFailures, LoginMaxUserFailures).Int64()
	if err != nil {
		return false, fmt.Errorf("valkey: check login rate limit: %w", err)
	}
	return n == 1, nil
}

// RecordLoginFailure atomically increments the per-ip and per-(ip, username) login failure counters.
func (c *Client) RecordLoginFailure(ctx context.Context, ip, username string, window time.Duration) error {
	if c == nil || c.rdb == nil {
		return errors.New("valkey: client is nil")
	}
	if window <= 0 {
		window = DefaultLoginLockoutWindow
	}
	ipKey, userKey := c.loginFailureKeys(ip, username)
	ms := max(window.Milliseconds(), 1)
	if err := recordLoginFailureLua.Run(ctx, c.rdb, []string{ipKey, userKey}, ms).Err(); err != nil {
		return fmt.Errorf("valkey: record login failure: %w", err)
	}
	return nil
}

// ClearLoginFailures resets the per-(ip, username) failure counter after a successful login.
func (c *Client) ClearLoginFailures(ctx context.Context, ip, username string) error {
	if c == nil || c.rdb == nil {
		return nil
	}
	_, userKey := c.loginFailureKeys(ip, username)
	if userKey == "" {
		return nil
	}
	return c.rdb.Del(ctx, userKey).Err()
}

func (c *Client) loginFailureKeys(ip, username string) (ipKey, userKey string) {
	normIP := cmp.Or(strings.TrimSpace(ip), "unknown")
	normUser := strings.ToLower(strings.TrimSpace(username))
	ipKey = c.prefix + "rl:login:ip:" + crypto.HashToken(normIP)
	if normUser != "" {
		userKey = c.prefix + "rl:login:user:" + crypto.HashToken(normIP+"\x00"+normUser)
	}
	return ipKey, userKey
}
