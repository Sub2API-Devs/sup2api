package account

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// cacheFillConcurrency bounds legacy TTL-0 renewal swaps one LoadMany runs at a time.
	cacheFillConcurrency = 8
	// negativeMemoTTL bounds in-memory negative caching for unknown entries so
	// empty records are never persisted to KV with TTL=0 while avoiding Hub storms.
	negativeMemoTTL = 30 * time.Second
)

type cacheFillResult[T any] struct {
	val     T
	persist bool
	negMemo bool
}

// accountCache is one plugin KV namespace holding one JSON value per account,
// keyed by the account id:
//   - persisted entries never expire (TTL 0); empty/unknown fill results are
//     kept only in a 30s in-memory negative memo instead of KV;
//   - LoadMany reads all ids in one batch KV call and fills cold misses via a
//     single batch fillMany function with per-account single-flight coalescing
//     and compare-and-swap writes so concurrent Store calls are never clobbered.
type accountCache[T any] struct {
	svc      *Service
	ns       string
	ttl      time.Duration
	isEmpty  func(T) bool
	fillMany func(ctx context.Context, ids []int64) map[int64]cacheFillResult[T]

	mu      sync.Mutex
	flights map[int64]*cacheFlight[T]

	negMu    sync.RWMutex
	negUntil map[int64]time.Time
}

func (c *accountCache[T]) withTTL(d time.Duration) *accountCache[T] {
	c.ttl = max(d, 0)
	return c
}

type cacheFlight[T any] struct {
	done chan struct{}
	v    T
	ok   bool
}

type cacheJob[T any] struct {
	id   int64
	prev []byte
	v    T
	have bool
}

type flightWaiter[T any] struct {
	id int64
	fl *cacheFlight[T]
}

func newAccountCache[T any](svc *Service, ns string, fill func(context.Context, int64) (T, error)) *accountCache[T] {
	return newAccountCacheWithBatchFill(svc, ns, nil, wrapSingleCacheFill(svc, ns, fill))
}

func wrapSingleCacheFill[T any](
	svc *Service,
	ns string,
	fill func(context.Context, int64) (T, error),
) func(context.Context, []int64) map[int64]cacheFillResult[T] {
	if fill == nil {
		return nil
	}
	return func(ctx context.Context, ids []int64) map[int64]cacheFillResult[T] {
		return runSingleCacheFills(ctx, svc, ns, ids, fill)
	}
}

func runSingleCacheFills[T any](
	ctx context.Context,
	svc *Service,
	ns string,
	ids []int64,
	fill func(context.Context, int64) (T, error),
) map[int64]cacheFillResult[T] {
	res := make(map[int64]cacheFillResult[T], len(ids))
	for _, id := range ids {
		v, err := fill(ctx, id)
		if err != nil {
			svc.log().Warn("codex: fill the account cache", "namespace", ns, "account_id", id, "error", err.Error())
			continue
		}
		res[id] = cacheFillResult[T]{val: v, persist: true}
	}
	return res
}

func newAccountCacheWithBatchFill[T any](
	svc *Service,
	ns string,
	isEmpty func(T) bool,
	fillMany func(context.Context, []int64) map[int64]cacheFillResult[T],
) *accountCache[T] {
	return &accountCache[T]{
		svc:      svc,
		ns:       ns,
		isEmpty:  isEmpty,
		fillMany: fillMany,
		flights:  make(map[int64]*cacheFlight[T]),
		negUntil: make(map[int64]time.Time),
	}
}

// Store replaces account id's entry with v using c.ttl; a failure is logged.
func (c *accountCache[T]) Store(ctx context.Context, id int64, v T) {
	if id <= 0 {
		return
	}
	c.clearNegMemo(id)
	kv, err := c.svc.kv()
	if err == nil {
		err = kv.Set(ctx, c.ns, accountKey(id), encodeCacheEntry(v, c.ttl), c.ttl)
	}
	if err != nil {
		c.svc.log().Warn("codex: write the account cache", "namespace", c.ns, "account_id", id, "error", err.Error())
	}
}

// Delete removes account id's entry and clears any negative memo.
func (c *accountCache[T]) Delete(ctx context.Context, id int64) {
	c.clearNegMemo(id)
	c.svc.deleteEntry(ctx, c.ns, accountKey(id))
}

// ClearNegativeMemos drops all in-memory negative memos (e.g. after settings updates).
func (c *accountCache[T]) ClearNegativeMemos() {
	if c == nil {
		return
	}
	c.negMu.Lock()
	clear(c.negUntil)
	c.negMu.Unlock()
}

func (c *accountCache[T]) isNegMemo(id int64, now time.Time) bool {
	c.negMu.RLock()
	until, ok := c.negUntil[id]
	c.negMu.RUnlock()
	return ok && now.Before(until)
}

func (c *accountCache[T]) setNegMemo(id int64, until time.Time) {
	c.negMu.Lock()
	c.negUntil[id] = until
	c.negMu.Unlock()
}

func (c *accountCache[T]) clearNegMemo(id int64) {
	c.negMu.Lock()
	delete(c.negUntil, id)
	c.negMu.Unlock()
}

// LoadMany returns the entries of ids keyed by account id string, filling
// cold misses in one batched fillMany invocation.
func (c *accountCache[T]) LoadMany(ctx context.Context, ids []int64) (map[string]T, error) {
	out := make(map[string]T, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	kv, err := c.svc.kv()
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = accountKey(id)
	}
	values, err := pluginsdk.KVGetMany(ctx, kv, c.ns, keys)
	if err != nil {
		c.svc.log().Warn("codex: read the account cache", "namespace", c.ns, "accounts", len(ids), "error", err.Error())
		return nil, err
	}
	now := c.svc.now()
	var renewJobs, missJobs []cacheJob[T]
	for i, v := range values {
		c.classifyValue(ids[i], keys[i], v, now, out, &renewJobs, &missJobs)
	}
	if len(renewJobs) > 0 {
		c.completeRenewals(ctx, kv, renewJobs, out)
	}
	if len(missJobs) > 0 && c.fillMany != nil {
		c.completeBatchFills(ctx, kv, missJobs, out)
	}
	return out, nil
}

func (c *accountCache[T]) classifyValue(
	id int64,
	key string,
	v pluginsdk.KVValue,
	now time.Time,
	out map[string]T,
	renewJobs, missJobs *[]cacheJob[T],
) {
	if !v.Found {
		if !c.isNegMemo(id, now) {
			*missJobs = append(*missJobs, cacheJob[T]{id: id})
		}
		return
	}
	e, permanent, ok := c.decode(id, v.Value)
	switch {
	case !ok || (c.isEmpty != nil && c.isEmpty(e)):
		if !c.isNegMemo(id, now) {
			*missJobs = append(*missJobs, cacheJob[T]{id: id, prev: v.Value})
		}
	case !permanent:
		*renewJobs = append(*renewJobs, cacheJob[T]{id: id, prev: v.Value, v: e, have: true})
		out[key] = e
	default:
		out[key] = e
	}
}

func (c *accountCache[T]) completeRenewals(ctx context.Context, kv pluginsdk.KV, jobs []cacheJob[T], out map[string]T) {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, cacheFillConcurrency)
	)
	for _, j := range jobs {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			v, ok := c.swap(ctx, kv, j.id, j.prev, j.v)
			mu.Lock()
			if ok {
				out[accountKey(j.id)] = v
			} else {
				delete(out, accountKey(j.id))
			}
			mu.Unlock()
		})
	}
	wg.Wait()
}

func (c *accountCache[T]) completeBatchFills(ctx context.Context, kv pluginsdk.KV, jobs []cacheJob[T], out map[string]T) {
	leaders, leaderFlights, waiters := c.claimFlights(jobs)
	if len(leaders) > 0 {
		c.runLeaderBatch(ctx, kv, leaders, leaderFlights, out)
	}
	for _, w := range waiters {
		<-w.fl.done
		if w.fl.ok {
			out[accountKey(w.id)] = w.fl.v
		}
	}
}

func (c *accountCache[T]) claimFlights(jobs []cacheJob[T]) ([]cacheJob[T], []*cacheFlight[T], []flightWaiter[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var leaders []cacheJob[T]
	var leaderFlights []*cacheFlight[T]
	var waiters []flightWaiter[T]
	for _, j := range jobs {
		if existing := c.flights[j.id]; existing != nil {
			waiters = append(waiters, flightWaiter[T]{id: j.id, fl: existing})
			continue
		}
		fl := &cacheFlight[T]{done: make(chan struct{})}
		c.flights[j.id] = fl
		leaders = append(leaders, j)
		leaderFlights = append(leaderFlights, fl)
	}
	return leaders, leaderFlights, waiters
}

func (c *accountCache[T]) runLeaderBatch(
	ctx context.Context,
	kv pluginsdk.KV,
	leaders []cacheJob[T],
	flights []*cacheFlight[T],
	out map[string]T,
) {
	defer func() {
		c.mu.Lock()
		for i, j := range leaders {
			delete(c.flights, j.id)
			close(flights[i].done)
		}
		c.mu.Unlock()
	}()

	ids := make([]int64, len(leaders))
	for i, j := range leaders {
		ids[i] = j.id
	}
	filled := c.fillMany(ctx, ids)
	negExpiry := c.svc.now().Add(negativeMemoTTL)
	for i, j := range leaders {
		res, ok := filled[j.id]
		if !ok {
			continue
		}
		if res.persist {
			v, swapped := c.swap(ctx, kv, j.id, j.prev, res.val)
			flights[i].v, flights[i].ok = v, swapped
			if swapped {
				out[accountKey(j.id)] = v
			}
		} else if res.negMemo {
			c.setNegMemo(j.id, negExpiry)
		}
	}
}

func (c *accountCache[T]) swap(ctx context.Context, kv pluginsdk.KV, id int64, prev []byte, v T) (T, bool) {
	r, err := pluginsdk.KVCompareAndSwap(ctx, kv, c.ns, accountKey(id), pluginsdk.KVCASRequest{
		ExpectFound: prev != nil, Expect: prev, Value: encodeCacheEntry(v, c.ttl), TTL: c.ttl,
	})
	if err != nil {
		c.svc.log().Warn("codex: write the account cache", "namespace", c.ns, "account_id", id, "error", err.Error())
		return v, true
	}
	if r.Swapped {
		return v, true
	}
	if !r.Found {
		var zero T
		return zero, false
	}
	if cur, _, ok := c.decode(id, r.Current); ok && (c.isEmpty == nil || !c.isEmpty(cur)) {
		return cur, true
	}
	return v, true
}

func (c *accountCache[T]) decode(id int64, raw []byte) (v T, permanent, ok bool) {
	if err := json.Unmarshal(raw, &v); err != nil {
		c.svc.log().Warn("codex: decode the account cache", "namespace", c.ns, "account_id", id, "error", err.Error())
		return v, false, false
	}
	var mark struct {
		TTL *int `json:"ttl"`
	}
	_ = json.Unmarshal(raw, &mark)
	wantSec := int(c.ttl / time.Second)
	return v, mark.TTL != nil && *mark.TTL == wantSec, true
}

func encodeCacheEntry(v any, ttl time.Duration) []byte {
	b, _ := json.Marshal(v)
	if len(b) < 2 || b[len(b)-1] != '}' {
		return b
	}
	sep := ","
	if len(b) == 2 {
		sep = ""
	}
	sec := strconv.Itoa(int(max(ttl, 0) / time.Second))
	return append(b[:len(b)-1:len(b)-1], sep+`"ttl":`+sec+`}`...)
}
