package subhubclient

import (
	"context"
	"errors"
	"hash/maphash"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// memoMaxEntries bounds each in-process cache.
const memoMaxEntries = 8192

const memoStripes = 64

// memo is a bounded in-process cache with an expiry per entry, in front of
// Host.KV.
//
// What this process writes (set, delete) and what it read from the KV
// (observe) can cross: a read that started before a write must not bring the
// old value back. So a reader takes the key's epoch before it reads and
// observe drops the value when the key was written since.
type memo[K comparable, V any] struct {
	limit int
	seed  maphash.Seed

	mu     sync.RWMutex
	items  map[K]memoItem[V]
	epochs [memoStripes]uint64
}

type memoItem[V any] struct {
	value V
	until time.Time
}

func newMemo[K comparable, V any](limit int) *memo[K, V] {
	return &memo[K, V]{limit: limit, seed: maphash.MakeSeed(), items: map[K]memoItem[V]{}}
}

func (m *memo[K, V]) stripe(k K) uint64 { return maphash.Comparable(m.seed, k) % memoStripes }

// get returns k's value and its epoch, for a later observe.
func (m *memo[K, V]) get(k K, now time.Time) (v V, epoch uint64, ok bool) {
	stripe := m.stripe(k)
	m.mu.RLock()
	defer m.mu.RUnlock()
	epoch = m.epochs[stripe]
	it, found := m.items[k]
	if !found || !now.Before(it.until) {
		return v, epoch, false
	}
	return it.value, epoch, true
}

// last is k's value even when it is too old for get, the zero one when there
// is none: what to go by while the KV cannot be read.
func (m *memo[K, V]) last(k K) V {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.items[k].value
}

func (m *memo[K, V]) set(k K, v V, until, now time.Time) {
	stripe := m.stripe(k)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.epochs[stripe]++
	m.put(k, v, until, now)
}

// observe stores what was read since epoch, unless k was written meanwhile,
// and reports whether it did.
func (m *memo[K, V]) observe(k K, v V, epoch uint64, until, now time.Time) bool {
	stripe := m.stripe(k)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.epochs[stripe] != epoch {
		return false
	}
	m.put(k, v, until, now)
	return true
}

// unchanged reports whether k was not written since epoch.
func (m *memo[K, V]) unchanged(k K, epoch uint64) bool {
	stripe := m.stripe(k)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.epochs[stripe] == epoch
}

func (m *memo[K, V]) delete(k K) {
	stripe := m.stripe(k)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.epochs[stripe]++
	delete(m.items, k)
}

// deleteFunc drops the entries of the keys match accepts, including those
// being read right now.
func (m *memo[K, V]) deleteFunc(match func(K) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.epochs {
		m.epochs[i]++
	}
	for k := range m.items {
		if match(k) {
			delete(m.items, k)
		}
	}
}

func (m *memo[K, V]) len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.items)
}

func (m *memo[K, V]) put(k K, v V, until, now time.Time) {
	if _, replaces := m.items[k]; !replaces && len(m.items) >= m.limit {
		m.evict(now)
	}
	m.items[k] = memoItem[V]{value: v, until: until}
}

// evict makes room: expired entries first, then arbitrary ones down to 7/8 of
// the limit, so that a full cache is not scanned on every write. The KV still
// has what is dropped.
func (m *memo[K, V]) evict(now time.Time) {
	for k, it := range m.items {
		if !now.Before(it.until) {
			delete(m.items, k)
		}
	}
	keep := m.limit * 7 / 8
	for k := range m.items {
		if len(m.items) <= keep {
			return
		}
		delete(m.items, k)
	}
}

// kvReadBatch is how many keys one batch read asks for. The values of this
// package are far below 3 MiB / 512, but a cache's may be up to 64 KiB, of
// which 48 always fit: getMany halves a batch that is too large.
const kvReadBatch = protocol.KVBatchMaxKeys

// getMany reads any number of keys, in the order of keys.
func getMany(ctx context.Context, kv pluginsdk.KV, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	out := make([]pluginsdk.KVValue, 0, len(keys))
	for part := range slices.Chunk(keys, kvReadBatch) {
		values, err := getBatch(ctx, kv, ns, part)
		if err != nil {
			return nil, err
		}
		out = append(out, values...)
	}
	return out, nil
}

func getBatch(ctx context.Context, kv pluginsdk.KV, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	values, err := pluginsdk.KVGetMany(ctx, kv, ns, keys)
	if err == nil && len(values) != len(keys) {
		return nil, errors.New("subhubclient: the KV did not answer every key")
	}
	if status.Code(err) != codes.ResourceExhausted || len(keys) == 1 {
		return values, err
	}
	half := len(keys) / 2
	first, err := getBatch(ctx, kv, ns, keys[:half])
	if err != nil {
		return nil, err
	}
	rest, err := getBatch(ctx, kv, ns, keys[half:])
	return append(first, rest...), err
}

// deletePrefix deletes every key of ns that starts with prefix.
func deletePrefix(ctx context.Context, kv pluginsdk.KV, ns, prefix string) error {
	var keys []string
	for cursor := ""; ; {
		page, next, err := kv.List(ctx, ns, prefix, cursor, 500)
		if err != nil {
			return err
		}
		keys = append(keys, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	for part := range slices.Chunk(keys, protocol.KVBatchMaxKeys) {
		if err := pluginsdk.KVDeleteMany(ctx, kv, ns, part); err != nil {
			return err
		}
	}
	return nil
}
