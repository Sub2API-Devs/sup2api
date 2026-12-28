package engine

import (
	"bytes"
	"cmp"
	"context"
	"math/bits"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

type kvMemEntry struct {
	value     []byte
	expiresAt time.Time
}

type localKV struct {
	clock        func() time.Time
	persistence  PersistenceKV
	persistLocks [64]sync.Mutex
	mu           sync.RWMutex
	data         map[string]map[string]kvMemEntry
}

func newLocalKV(clock func() time.Time, persistence PersistenceKV) *localKV {
	return &localKV{
		clock:       clock,
		persistence: persistence,
		data:        make(map[string]map[string]kvMemEntry),
	}
}

func kvPersistShard(ns, key string) uint {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(ns); i++ {
		h = (h ^ uint64(ns[i])) * prime64
	}
	h = (h ^ 0) * prime64
	for i := 0; i < len(key); i++ {
		h = (h ^ uint64(key[i])) * prime64
	}
	return uint(h & 63)
}

func (k *localKV) lockDurableShardMask(mask uint64) func() {
	if mask == 0 {
		return func() {}
	}
	for m := mask; m != 0; m &= m - 1 {
		k.persistLocks[bits.TrailingZeros64(m)].Lock()
	}
	return func() {
		for m := mask; m != 0; m &= m - 1 {
			k.persistLocks[bits.TrailingZeros64(m)].Unlock()
		}
	}
}

func (k *localKV) Preload(ctx context.Context) error {
	if k.persistence == nil {
		return nil
	}
	entries, err := k.persistence.LoadAll(ctx)
	if err != nil {
		return err
	}
	now := k.clock()
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, e := range entries {
		if e.Namespace == "" || e.Key == "" {
			continue
		}
		if !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt) {
			continue
		}
		nsMap := k.ensureNSLocked(e.Namespace)
		nsMap[e.Key] = kvMemEntry{
			value:     bytes.Clone(e.Value),
			expiresAt: e.ExpiresAt,
		}
	}
	return nil
}

func (k *localKV) SweepExpired(now time.Time) int {
	if now.IsZero() {
		now = k.clock()
	}
	evicted := 0
	k.mu.Lock()
	for ns, nsMap := range k.data {
		evicted += sweepNSMapLocked(nsMap, now)
		if len(nsMap) == 0 {
			delete(k.data, ns)
		}
	}
	k.mu.Unlock()
	return evicted
}

func sweepNSMapLocked(nsMap map[string]kvMemEntry, now time.Time) int {
	evicted := 0
	for key, entry := range nsMap {
		if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
			delete(nsMap, key)
			evicted++
		}
	}
	return evicted
}

func (k *localKV) NamespaceCount() int {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return len(k.data)
}

func (k *localKV) ensureNSLocked(ns string) map[string]kvMemEntry {
	nsMap := k.data[ns]
	if nsMap == nil {
		nsMap = make(map[string]kvMemEntry)
		k.data[ns] = nsMap
	}
	return nsMap
}

func (k *localKV) liveEntryLocked(ns, key string, now time.Time) ([]byte, bool) {
	nsMap := k.data[ns]
	if nsMap == nil {
		return nil, false
	}
	e, ok := nsMap[key]
	if !ok {
		return nil, false
	}
	if !e.expiresAt.IsZero() && !now.Before(e.expiresAt) {
		return nil, false
	}
	return bytes.Clone(e.value), true
}

func (k *localKV) Get(_ context.Context, ns, key string) ([]byte, bool, error) {
	if err := cmp.Or(protocol.CheckKVNamespace(ns), protocol.CheckKVKey(key)); err != nil {
		return nil, false, err
	}
	now := k.clock()
	k.mu.RLock()
	val, found := k.liveEntryLocked(ns, key, now)
	k.mu.RUnlock()
	return val, found, nil
}

func (k *localKV) Set(ctx context.Context, ns, key string, value []byte, ttl time.Duration) error {
	ttlSec := ttlToWholeSeconds(ttl)
	if err := cmp.Or(protocol.CheckKVNamespace(ns), protocol.CheckKVKey(key), protocol.CheckKVValue(len(value)), protocol.CheckKVTTL(ttlSec)); err != nil {
		return err
	}
	durable := k.persistence != nil && IsDurableKVEntry(ns, key)
	var mask uint64
	if durable {
		mask = uint64(1) << kvPersistShard(ns, key)
	}
	unlock := k.lockDurableShardMask(mask)
	defer unlock()

	cp := bytes.Clone(value)
	var exp time.Time
	effTTL := time.Duration(ttlSec) * time.Second
	if ttlSec > 0 {
		exp = k.clock().Add(effTTL)
	}
	k.mu.Lock()
	k.ensureNSLocked(ns)[key] = kvMemEntry{value: cp, expiresAt: exp}
	k.mu.Unlock()

	if durable {
		return k.persistence.Set(ctx, ns, key, cp, effTTL)
	}
	return nil
}

func (k *localKV) Delete(ctx context.Context, ns, key string) error {
	if err := cmp.Or(protocol.CheckKVNamespace(ns), protocol.CheckKVKey(key)); err != nil {
		return err
	}
	durable := k.persistence != nil && IsDurableKVEntry(ns, key)
	var mask uint64
	if durable {
		mask = uint64(1) << kvPersistShard(ns, key)
	}
	unlock := k.lockDurableShardMask(mask)
	defer unlock()

	k.mu.Lock()
	if nsMap := k.data[ns]; nsMap != nil {
		delete(nsMap, key)
		if len(nsMap) == 0 {
			delete(k.data, ns)
		}
	}
	k.mu.Unlock()

	if durable {
		return k.persistence.Delete(ctx, ns, key)
	}
	return nil
}

func (k *localKV) List(_ context.Context, ns, prefix, cursor string, limit int) ([]string, string, error) {
	if err := protocol.CheckKVNamespace(ns); err != nil {
		return nil, "", err
	}
	now := k.clock()
	k.mu.RLock()
	nsMap := k.data[ns]
	var keys []string
	for key, e := range nsMap {
		if !e.expiresAt.IsZero() && !now.Before(e.expiresAt) {
			continue
		}
		if strings.HasPrefix(key, prefix) && key > cursor {
			keys = append(keys, key)
		}
	}
	k.mu.RUnlock()

	sort.Strings(keys)
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	next := ""
	if len(keys) > limit {
		keys = keys[:limit]
		next = keys[limit-1]
	}
	return keys, next, nil
}

var _ pluginsdk.KV = (*localKV)(nil)
