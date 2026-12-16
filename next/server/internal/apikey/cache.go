package apikey

import (
	"container/list"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The authentication cache (CONTRACTS §168): each node keeps the rows
// lookupQuery read, by key hash, in a bounded LRU. A row is kept cacheTTL,
// quotaTTL when the key has a quota (quota_used grows with every bill; the
// bill that reaches the cap drops the key at once, DropIfExhausted), and a
// hash of no key missTTL. Every write that changes what the row holds
// calls core.InvalidateAPIKeys after its commit: this node drops the keys at
// once and the others on apikey:changed; a lost message costs at most the
// TTL, and a bus reconnect drops everything.
//
// Invalidation moves the epoch. A read records the epoch before it asks
// PostgreSQL and only stores its row while the epoch is still that one, so
// a read that raced a revoke cannot put the revoked row back; concurrent
// misses of one hash in one epoch share a read.
const (
	cacheSize = 65536
	cacheTTL  = 30 * time.Second
	quotaTTL  = 2 * time.Second
	missTTL   = 5 * time.Second
)

type cacheEntry struct {
	hash  string
	row   *cached
	until time.Time
}

type keyCache struct {
	mu     sync.Mutex
	epoch  uint64
	order  *list.List // of *cacheEntry, most recently used first
	items  map[string]*list.Element
	reads  singleflight.Group
	now    func() time.Time
	maxLen int
}

func newKeyCache() *keyCache {
	return &keyCache{order: list.New(), items: map[string]*list.Element{}, now: time.Now, maxLen: cacheSize}
}

// ttl is how long row may be served from the cache.
func ttl(row *cached) time.Duration {
	switch {
	case !row.Found:
		return missTTL
	case row.KeyQuota.Limit.IsPositive():
		return quotaTTL
	}
	return cacheTTL
}

// get returns the fresh row of hash, or the epoch a read of it starts in.
func (c *keyCache) get(hash string) (*cached, uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[hash]
	if !ok {
		return nil, c.epoch, false
	}
	ent := el.Value.(*cacheEntry)
	if !c.now().Before(ent.until) {
		c.remove(el)
		return nil, c.epoch, false
	}
	c.order.MoveToFront(el)
	return ent.row, c.epoch, true
}

// put stores the row of hash read in epoch, unless an invalidation came
// since.
func (c *keyCache) put(hash string, row *cached, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return
	}
	ent := &cacheEntry{hash: hash, row: row, until: c.now().Add(ttl(row))}
	if el, ok := c.items[hash]; ok {
		el.Value = ent
		c.order.MoveToFront(el)
		return
	}
	c.items[hash] = c.order.PushFront(ent)
	for c.order.Len() > c.maxLen {
		c.remove(c.order.Back())
	}
}

// drop forgets the keys of ch (every key when it names none) and moves the
// epoch, so reads already under way do not store their rows.
func (c *keyCache) drop(ch core.APIKeyChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	if len(ch.KeyHashes) == 0 && len(ch.UserIDs) == 0 {
		c.order.Init()
		c.items = map[string]*list.Element{}
		return
	}
	for _, h := range ch.KeyHashes {
		if el, ok := c.items[h]; ok {
			c.remove(el)
		}
	}
	if len(ch.UserIDs) == 0 {
		return
	}
	for el := c.order.Front(); el != nil; {
		next := el.Next()
		if row := el.Value.(*cacheEntry).row; row.Found && slices.Contains(ch.UserIDs, row.UserID) {
			c.remove(el)
		}
		el = next
	}
}

func (c *keyCache) remove(el *list.Element) {
	delete(c.items, c.order.Remove(el).(*cacheEntry).hash)
}

// find is the row of hash: the cached one, or one read (lookup) and cached.
// The read does not end with ctx, which only stops waiting for it: other
// callers may share it. It is bounded by snapshot.LoadTimeout instead.
func (s *Service) find(ctx context.Context, hash string) (*cached, error) {
	row, epoch, ok := s.cache.get(hash)
	if ok {
		return row, nil
	}
	ch := s.cache.reads.DoChan(hash+"@"+strconv.FormatUint(epoch, 10), func() (any, error) {
		base, cancel := snapshot.Detach(ctx)
		defer cancel()
		row, err := s.lookup(base, hash)
		if err != nil {
			return nil, err
		}
		s.cache.put(hash, row, epoch)
		return row, nil
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(*cached), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// InvalidateAPIKeys drops the keys of ch on this node at once and asks the
// other nodes to (core.APIKeyInvalidator).
func (s *Service) InvalidateAPIKeys(ctx context.Context, ch core.APIKeyChange) {
	s.cache.drop(ch)
	if s.bus == nil {
		return
	}
	payload, _ := json.Marshal(ch)
	if err := s.bus.Publish(context.WithoutCancel(ctx), core.ChannelAPIKeyChanged, payload); err != nil {
		slog.WarnContext(ctx, "apikey: publish apikey:changed", "err", err)
	}
}

// subscribe drops the keys other nodes announce, and every key after a bus
// reconnect (its missed messages are lost).
func (s *Service) subscribe(bus core.Bus) {
	bus.Subscribe(core.ChannelAPIKeyChanged, func(payload []byte) {
		var ch core.APIKeyChange
		if json.Unmarshal(payload, &ch) != nil {
			ch = core.APIKeyChange{}
		}
		s.cache.drop(ch)
	})
	if r, ok := bus.(core.BusReconnects); ok {
		r.OnReconnect(func() { s.cache.drop(core.APIKeyChange{}) })
	}
}

// DropIfExhausted implements core.APIKeyQuotaWatcher: one read of the key
// by its primary key; when its cap is reached (quota_used is what the
// billing trigger added), InvalidateAPIKeys drops it on every node, so the
// next request reads quota_used again and is refused.
func (s *Service) DropIfExhausted(ctx context.Context, keyID int64) {
	var hashes []string
	err := store.G(ctx, s.db.Gorm).Model(&model.APIKey{}).
		Where("id = ? AND quota_limit > 0 AND quota_used >= quota_limit", keyID).
		Pluck("key_hash", &hashes).Error
	if err != nil {
		slog.WarnContext(ctx, "apikey: read quota after billing", "key_id", keyID, "err", err)
		return
	}
	s.invalidateKeys(ctx, hashes...)
}

// invalidateKeys is InvalidateAPIKeys of the key hashes, those that are set.
func (s *Service) invalidateKeys(ctx context.Context, hashes ...string) {
	hashes = slices.DeleteFunc(hashes, func(h string) bool { return h == "" })
	if len(hashes) > 0 {
		s.InvalidateAPIKeys(ctx, core.APIKeyChange{KeyHashes: hashes})
	}
}
