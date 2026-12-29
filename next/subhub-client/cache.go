package subhubclient

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	cacheMemoTTL     = 5 * time.Second
	cacheNegativeTTL = 30 * time.Second
	cacheFillTimeout = 10 * time.Second

	remoteSettingsTTL     = 5 * time.Second
	remoteSettingsTimeout = 5 * time.Second
)

// AccountCacheConfig configures an AccountCache.
type AccountCacheConfig[T any] struct {
	Host      HostFunc
	Namespace string
	// TTL is how long an entry lives in Host.KV; 0: until it is replaced.
	TTL time.Duration
	// MemoTTL is how long the process trusts what it read: the longest a
	// change made on another node goes unseen (default 5 seconds).
	MemoTTL time.Duration
	// NegativeTTL is how long an account Fill had nothing for is not asked
	// about again (default 30 seconds). That is not kept in the KV.
	NegativeTTL time.Duration
	// Fill reads the values of accounts that have none, usually from the
	// hub; an account left out has nothing. Without it the cache only
	// returns what was stored.
	Fill func(ctx context.Context, accountIDs []int64) (map[int64]T, error)
}

// AccountCache keeps one JSON value per account in the process and in Host.KV.
// Concurrent callers missing the same account share one Fill. Values are
// shared between callers: do not change what one points to.
type AccountCache[T any] struct {
	cfg  AccountCacheConfig[T]
	now  func() time.Time
	memo *memo[int64, cached[T]]

	mu      sync.Mutex
	flights map[int64]*cacheFlight[T]
}

type cached[T any] struct {
	value T
	found bool
}

type cacheFlight[T any] struct {
	done   chan struct{}
	result cached[T]
	err    error
}

// NewAccountCache returns a cache; cfg.Host and cfg.Namespace are required.
func NewAccountCache[T any](cfg AccountCacheConfig[T]) *AccountCache[T] {
	if cfg.MemoTTL <= 0 {
		cfg.MemoTTL = cacheMemoTTL
	}
	if cfg.NegativeTTL <= 0 {
		cfg.NegativeTTL = cacheNegativeTTL
	}
	return &AccountCache[T]{cfg: cfg, now: time.Now, memo: newMemo[int64, cached[T]](memoMaxEntries), flights: map[int64]*cacheFlight[T]{}}
}

// Get returns the account's value, false when it has none.
func (c *AccountCache[T]) Get(ctx context.Context, accountID int64) (T, bool, error) {
	all, err := c.GetMany(ctx, []int64{accountID})
	v, ok := all[accountID]
	return v, ok, err
}

// miss is an account the process knows nothing of, and its epoch before it was
// looked up.
type miss struct {
	id    int64
	epoch uint64
}

// GetMany returns the values of those of accountIDs that have one. With an
// error it still returns what it has.
func (c *AccountCache[T]) GetMany(ctx context.Context, accountIDs []int64) (map[int64]T, error) {
	out := make(map[int64]T, len(accountIDs))
	seen := make(map[int64]bool, len(accountIDs))
	now := c.now()
	var misses []miss
	for _, id := range accountIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		v, epoch, known := c.memo.get(id, now)
		if !known {
			misses = append(misses, miss{id, epoch})
		} else if v.found {
			out[id] = v.value
		}
	}
	if len(misses) == 0 {
		return out, nil
	}
	misses, err := c.readKV(ctx, misses, out)
	if err != nil || len(misses) == 0 || c.cfg.Fill == nil {
		return out, err
	}
	return out, c.fill(ctx, misses, out)
}

// readKV adds the entries the KV has to out and returns the other misses.
func (c *AccountCache[T]) readKV(ctx context.Context, misses []miss, out map[int64]T) ([]miss, error) {
	kv, err := c.cfg.Host.kv()
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(misses))
	for i, m := range misses {
		keys[i] = accountKVKey(m.id)
	}
	values, err := getMany(ctx, kv, c.cfg.Namespace, keys)
	if err != nil {
		return nil, err
	}
	now := c.now()
	var rest []miss
	for i, m := range misses {
		var v T
		if !values[i].Found || json.Unmarshal(values[i].Value, &v) != nil {
			rest = append(rest, m)
			continue
		}
		out[m.id] = v
		c.memo.observe(m.id, cached[T]{v, true}, m.epoch, now.Add(c.cfg.MemoTTL), now)
	}
	return rest, nil
}

// fill adds what Fill has for misses to out, joining the fills already under
// way.
func (c *AccountCache[T]) fill(ctx context.Context, misses []miss, out map[int64]T) error {
	var lead []miss
	flights := make([]*cacheFlight[T], len(misses))
	c.mu.Lock()
	for i, m := range misses {
		if flights[i] = c.flights[m.id]; flights[i] == nil {
			flights[i] = &cacheFlight[T]{done: make(chan struct{})}
			c.flights[m.id] = flights[i]
			lead = append(lead, m)
		}
	}
	c.mu.Unlock()
	if len(lead) > 0 {
		// Apart from the caller: others may be waiting for it as well.
		go c.lead(context.WithoutCancel(ctx), lead)
	}
	var errs []error
	for i, m := range misses {
		select {
		case <-flights[i].done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if f := flights[i]; f.err != nil {
			errs = append(errs, f.err)
		} else if f.result.found {
			out[m.id] = f.result.value
		}
	}
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// lead runs one Fill and ends its flights.
func (c *AccountCache[T]) lead(ctx context.Context, misses []miss) {
	ctx, cancel := context.WithTimeout(ctx, cacheFillTimeout)
	defer cancel()
	ids := make([]int64, len(misses))
	for i, m := range misses {
		ids[i] = m.id
	}
	values, err := c.cfg.Fill(ctx, ids)
	results := make([]cached[T], len(misses))
	for i, m := range misses {
		if err != nil {
			continue
		}
		v, found := values[m.id]
		results[i] = c.keep(ctx, m, cached[T]{v, found})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, m := range misses {
		f := c.flights[m.id]
		delete(c.flights, m.id)
		f.result, f.err = results[i], err
		close(f.done)
	}
}

// keep stores a filled value, unless the account's entry was written since it
// was found missing, here or on another node: then that one is newer.
func (c *AccountCache[T]) keep(ctx context.Context, m miss, v cached[T]) cached[T] {
	now := c.now()
	if !v.found {
		c.memo.observe(m.id, v, m.epoch, now.Add(c.cfg.NegativeTTL), now)
		return v
	}
	if !c.memo.unchanged(m.id, m.epoch) {
		return v
	}
	current, err := c.swapIn(ctx, m.id, v.value)
	if err != nil {
		c.cfg.Host.warn(ctx, "write the account cache", "namespace", c.cfg.Namespace, "account_id", m.id, "error", err.Error())
		return v
	}
	c.memo.observe(m.id, cached[T]{current, true}, m.epoch, now.Add(c.cfg.MemoTTL), now)
	return cached[T]{current, true}
}

// swapIn writes v if the KV has no entry and returns the one it has then.
func (c *AccountCache[T]) swapIn(ctx context.Context, id int64, v T) (T, error) {
	kv, err := c.cfg.Host.kv()
	if err != nil {
		return v, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v, err
	}
	r, err := pluginsdk.KVCompareAndSwap(ctx, kv, c.cfg.Namespace, accountKVKey(id), pluginsdk.KVCASRequest{Value: raw, TTL: c.cfg.TTL})
	if errors.Is(err, pluginsdk.ErrKVCASUnsupported) {
		return v, kv.Set(ctx, c.cfg.Namespace, accountKVKey(id), raw, c.cfg.TTL)
	}
	if err != nil || r.Swapped {
		return v, err
	}
	var current T
	if json.Unmarshal(r.Current, &current) == nil {
		return current, nil
	}
	// An entry nobody can read.
	return v, kv.Set(ctx, c.cfg.Namespace, accountKVKey(id), raw, c.cfg.TTL)
}

// Store replaces the account's value.
func (c *AccountCache[T]) Store(ctx context.Context, accountID int64, v T) error {
	if accountID <= 0 {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	now := c.now()
	c.memo.set(accountID, cached[T]{v, true}, now.Add(c.cfg.MemoTTL), now)
	kv, err := c.cfg.Host.kv()
	if err != nil {
		return err
	}
	return kv.Set(ctx, c.cfg.Namespace, accountKVKey(accountID), raw, c.cfg.TTL)
}

// Delete forgets the account's value, also that it has none.
func (c *AccountCache[T]) Delete(ctx context.Context, accountID int64) error {
	kv, err := c.cfg.Host.kv()
	if err == nil {
		err = kv.Delete(ctx, c.cfg.Namespace, accountKVKey(accountID))
	}
	// After the KV: see memo.
	c.memo.delete(accountID)
	return err
}
