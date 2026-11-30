package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	boundHeaderMaxEntries   = 32768
	boundHeaderTTL          = 2 * time.Hour
	boundHeaderRedisPrefix  = "s2a:bh:"
	boundHeaderRedisTimeout = 250 * time.Millisecond
)

type boundHeaderEntry struct {
	accountID int64
	expiresAt time.Time
	slot      int
}

// boundHeaderTracker records which upstream account issued each opaque
// account-bound response header value (such as x-codex-turn-state) and enforces
// fail-closed ownership across HTTP requests, failovers, and cluster nodes.
type boundHeaderTracker struct {
	rdb redis.UniversalClient
	now func() time.Time

	mu       sync.Mutex
	entries  map[[32]byte]boundHeaderEntry
	ring     [boundHeaderMaxEntries][32]byte
	occupied [boundHeaderMaxEntries]bool
	cursor   int
}

func newBoundHeaderTracker(rdb redis.UniversalClient, now func() time.Time) *boundHeaderTracker {
	if now == nil {
		now = time.Now
	}
	return &boundHeaderTracker{
		rdb:     rdb,
		now:     now,
		entries: make(map[[32]byte]boundHeaderEntry, 256),
	}
}

func boundHeaderKey(lowerName, value string) [32]byte {
	h := sha256.New()
	h.Write([]byte(lowerName))
	h.Write([]byte{0})
	h.Write([]byte(value))
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func (t *boundHeaderTracker) putLocal(k [32]byte, accountID int64, expiresAt time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.entries[k]; ok {
		existing.accountID = accountID
		existing.expiresAt = expiresAt
		t.entries[k] = existing
		return
	}
	slot := t.cursor
	if t.occupied[slot] {
		delete(t.entries, t.ring[slot])
	}
	t.ring[slot] = k
	t.occupied[slot] = true
	t.entries[k] = boundHeaderEntry{
		accountID: accountID,
		expiresAt: expiresAt,
		slot:      slot,
	}
	t.cursor = (slot + 1) % boundHeaderMaxEntries
}

// Record binds (name, value) to accountID for boundHeaderTTL in memory and,
// when configured, in Redis so other cluster nodes share ownership.
func (t *boundHeaderTracker) Record(ctx context.Context, name, value string, accountID int64) {
	if t == nil || accountID <= 0 || value == "" {
		return
	}
	lower := headerLower(name)
	if lower == "" {
		return
	}
	k := boundHeaderKey(lower, value)
	t.putLocal(k, accountID, t.now().Add(boundHeaderTTL))
	if t.rdb != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), boundHeaderRedisTimeout)
		_ = t.rdb.Set(rctx, boundHeaderRedisPrefix+hex.EncodeToString(k[:]), strconv.FormatInt(accountID, 10), boundHeaderTTL).Err()
		cancel()
	}
}

// Allows reports whether (name, value) was positively recorded as owned by
// accountID and has not expired. Any unknown, untracked, expired, or
// other-account value returns false (fail-closed).
func (t *boundHeaderTracker) Allows(ctx context.Context, name, value string, accountID int64) bool {
	if t == nil || accountID <= 0 || value == "" {
		return false
	}
	lower := headerLower(name)
	if lower == "" {
		return false
	}
	k := boundHeaderKey(lower, value)
	now := t.now()

	t.mu.Lock()
	ent, ok := t.entries[k]
	if ok {
		if !now.Before(ent.expiresAt) {
			delete(t.entries, k)
			t.occupied[ent.slot] = false
			ok = false
		} else {
			owner := ent.accountID
			t.mu.Unlock()
			return owner == accountID
		}
	}
	t.mu.Unlock()

	if t.rdb != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(ctx, boundHeaderRedisTimeout)
		raw, err := t.rdb.Get(rctx, boundHeaderRedisPrefix+hex.EncodeToString(k[:])).Result()
		cancel()
		if err == nil {
			if owner, parseErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); parseErr == nil && owner > 0 {
				t.putLocal(k, owner, now.Add(boundHeaderTTL))
				return owner == accountID
			}
		}
	}
	return false
}

func (g *Gateway) recordBoundHeaders(ctx context.Context, rt *typeRoute, accountID int64, h http.Header) {
	if g == nil || g.boundHeaders == nil || rt == nil || accountID <= 0 || len(rt.boundHeaders) == 0 || len(h) == 0 {
		return
	}
	for _, name := range rt.boundHeaders {
		for _, v := range h.Values(name) {
			if v != "" {
				g.boundHeaders.Record(ctx, name, v, accountID)
			}
		}
	}
}

func (c *call) boundHeaderContext() context.Context {
	if c != nil && c.c != nil && c.c.Request != nil {
		return c.c.Request.Context()
	}
	return context.Background()
}

// attemptHeaders is ExecuteRequest.inbound_headers for an attempt on
// account id: the client headers rt hands the plugin (passHeaders), less
// the account-bound ones (manifest accountBoundHeaders, CONTRACTS §141.4)
// unless id is both the call/session's firstAccount AND positively confirmed as
// the issuing owner of the header value by boundHeaderTracker (fail-closed).
func (c *call) attemptHeaders(rt *typeRoute, id int64) map[string]string {
	h := c.passHeaders(rt.passHeaders)
	if c.firstAccount == 0 {
		c.firstAccount = id
	}
	if len(rt.boundHeaders) == 0 {
		return h
	}
	var tracker *boundHeaderTracker
	if c.g != nil {
		tracker = c.g.boundHeaders
	}
	ctx := c.boundHeaderContext()
	for _, name := range rt.boundHeaders {
		lower := headerLower(name)
		v, ok := h[lower]
		if !ok || v == "" {
			delete(h, lower)
			continue
		}
		if id != c.firstAccount || !tracker.Allows(ctx, lower, v, id) {
			delete(h, lower)
		}
	}
	return h
}

func (c *call) allowPassthroughBoundHeader(ctx context.Context, rt *typeRoute, accountID int64, headerName string, vals []string) bool {
	if rt == nil || len(rt.boundHeaders) == 0 {
		return true
	}
	lower := headerLower(headerName)
	isBound := false
	for _, b := range rt.boundHeaders {
		if headerLower(b) == lower {
			isBound = true
			break
		}
	}
	if !isBound {
		return true
	}
	if accountID <= 0 || (c.firstAccount != 0 && accountID != c.firstAccount) || len(vals) == 0 {
		return false
	}
	var tracker *boundHeaderTracker
	if c.g != nil {
		tracker = c.g.boundHeaders
	}
	for _, v := range vals {
		if v == "" || !tracker.Allows(ctx, lower, v, accountID) {
			return false
		}
	}
	return true
}
