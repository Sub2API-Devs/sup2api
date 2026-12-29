package account

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// cacheFillConcurrency bounds the read-through fills (and legacy renewals)
// one LoadMany runs at a time.
const cacheFillConcurrency = 8

// accountCache is one plugin KV namespace holding one JSON value per account,
// keyed by the account id. It is the only reader and writer of the codex
// per-account caches (subscription, reset_count):
//   - an entry never expires (TTL 0); it is replaced only by a newer value
//     (Store) and removed with the account or its credentials (Delete);
//   - LoadMany reads all ids in one batch call and returns a KV error to the
//     caller instead of an empty answer; an entry that does not decode counts
//     as missing and is logged;
//   - with a fill function, LoadMany reads missing entries through it (at
//     most cacheFillConcurrency at a time, one flight per account on this
//     node) and writes them back with a compare-and-swap against what it
//     read, so a concurrent Store is never overwritten;
//   - entries written before codex 0.8.7 carried a TTL; LoadMany rewrites
//     each once without one, under the same compare-and-swap rule.
type accountCache[T any] struct {
	svc  *Service
	ns   string
	fill func(ctx context.Context, id int64) (T, error)

	mu      sync.Mutex
	flights map[int64]*cacheFlight[T]
}

type cacheFlight[T any] struct {
	done chan struct{}
	v    T
	ok   bool
}

// cacheJob is an entry LoadMany completes: a missing one to fill (prev is
// nil when the key is absent, else the bytes that did not decode) or a legacy
// one to rewrite without a TTL (have is set).
type cacheJob[T any] struct {
	id   int64
	prev []byte
	v    T
	have bool
}

func newAccountCache[T any](svc *Service, ns string, fill func(context.Context, int64) (T, error)) *accountCache[T] {
	return &accountCache[T]{svc: svc, ns: ns, fill: fill, flights: map[int64]*cacheFlight[T]{}}
}

// Store replaces account id's entry with v, without expiry; a failure is logged.
func (c *accountCache[T]) Store(ctx context.Context, id int64, v T) {
	if id <= 0 {
		return
	}
	kv, err := c.svc.kv()
	if err == nil {
		err = kv.Set(ctx, c.ns, accountKey(id), encodeCacheEntry(v), 0)
	}
	if err != nil {
		c.svc.log().Warn("codex: write the account cache", "namespace", c.ns, "account_id", id, "error", err.Error())
	}
}

// Delete removes account id's entry; a failure is logged.
func (c *accountCache[T]) Delete(ctx context.Context, id int64) {
	c.svc.deleteEntry(ctx, c.ns, accountKey(id))
}

// LoadMany returns the entries of ids keyed by account id string, filling
// the missing ones when the cache has a fill function. Only reading the KV
// fails it; a failed fill leaves its account out and is retried next time.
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
	var jobs []cacheJob[T]
	for i, v := range values {
		if !v.Found {
			jobs = append(jobs, cacheJob[T]{id: ids[i]})
			continue
		}
		e, permanent, ok := c.decode(ids[i], v.Value)
		switch {
		case !ok:
			jobs = append(jobs, cacheJob[T]{id: ids[i], prev: v.Value})
		case !permanent:
			jobs = append(jobs, cacheJob[T]{id: ids[i], prev: v.Value, v: e, have: true})
			out[keys[i]] = e
		default:
			out[keys[i]] = e
		}
	}
	c.complete(ctx, kv, jobs, out)
	return out, nil
}

// complete runs jobs with bounded concurrency and records their results in out.
func (c *accountCache[T]) complete(ctx context.Context, kv pluginsdk.KV, jobs []cacheJob[T], out map[string]T) {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, cacheFillConcurrency)
	)
	for _, j := range jobs {
		if !j.have && c.fill == nil {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			var v T
			var ok bool
			if j.have {
				v, ok = c.swap(ctx, kv, j.id, j.prev, j.v)
			} else {
				v, ok = c.fillOnce(ctx, kv, j)
			}
			mu.Lock()
			defer mu.Unlock()
			if ok {
				out[accountKey(j.id)] = v
			} else {
				delete(out, accountKey(j.id))
			}
		})
	}
	wg.Wait()
}

// fillOnce fills j through c.fill, sharing one flight between the concurrent
// loads of the same account on this node.
func (c *accountCache[T]) fillOnce(ctx context.Context, kv pluginsdk.KV, j cacheJob[T]) (T, bool) {
	c.mu.Lock()
	if f := c.flights[j.id]; f != nil {
		c.mu.Unlock()
		<-f.done
		return f.v, f.ok
	}
	f := &cacheFlight[T]{done: make(chan struct{})}
	c.flights[j.id] = f
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.flights, j.id)
		c.mu.Unlock()
		close(f.done)
	}()
	v, err := c.fill(ctx, j.id)
	if err != nil {
		c.svc.log().Warn("codex: fill the account cache", "namespace", c.ns, "account_id", j.id, "error", err.Error())
		return f.v, false
	}
	f.v, f.ok = c.swap(ctx, kv, j.id, j.prev, v)
	return f.v, f.ok
}

// swap writes v for account id, without expiry, only if the key still holds
// prev (nil: absent). It returns the entry after the call: v, or the newer
// value that made the condition fail; false when the key was deleted
// meanwhile. When the write itself fails, v is returned and the next load
// tries again.
func (c *accountCache[T]) swap(ctx context.Context, kv pluginsdk.KV, id int64, prev []byte, v T) (T, bool) {
	r, err := pluginsdk.KVCompareAndSwap(ctx, kv, c.ns, accountKey(id), pluginsdk.KVCASRequest{
		ExpectFound: prev != nil, Expect: prev, Value: encodeCacheEntry(v),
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
	if cur, _, ok := c.decode(id, r.Current); ok {
		return cur, true
	}
	return v, true
}

// decode reads one entry; permanent reports that it was written without a
// TTL (codex 0.8.7 or later). A failure is logged and the entry is missing.
func (c *accountCache[T]) decode(id int64, raw []byte) (v T, permanent, ok bool) {
	if err := json.Unmarshal(raw, &v); err != nil {
		c.svc.log().Warn("codex: decode the account cache", "namespace", c.ns, "account_id", id, "error", err.Error())
		return v, false, false
	}
	var mark struct {
		TTL *int `json:"ttl"`
	}
	_ = json.Unmarshal(raw, &mark)
	return v, mark.TTL != nil, true
}

// encodeCacheEntry is v's JSON object with "ttl":0 added, which tells an
// entry written without expiry from one written by codex 0.8.4–0.8.6.
func encodeCacheEntry(v any) []byte {
	b, _ := json.Marshal(v)
	if len(b) < 2 || b[len(b)-1] != '}' {
		return b
	}
	sep := ","
	if len(b) == 2 {
		sep = ""
	}
	return append(b[:len(b)-1:len(b)-1], sep+`"ttl":0}`...)
}
