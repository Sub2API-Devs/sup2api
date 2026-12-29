package engine

import (
	"bytes"
	"context"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

func (k *localKV) GetMany(_ context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	if err := protocol.CheckKVBatchKeys(ns, keys); err != nil {
		return nil, err
	}
	now := k.clock()
	out := make([]pluginsdk.KVValue, len(keys))
	totalBytes := 0
	k.mu.RLock()
	for i, key := range keys {
		val, found := k.liveEntryLocked(ns, key, now)
		out[i] = pluginsdk.KVValue{Value: val, Found: found}
		totalBytes += len(val)
	}
	k.mu.RUnlock()

	if err := protocol.CheckKVBatchAnswer(totalBytes); err != nil {
		return nil, err
	}
	return out, nil
}

func (k *localKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	err := protocol.CheckKVBatchItems(ns, len(items), func(i int) (string, int, int64) {
		return items[i].Key, len(items[i].Value), ttlToWholeSeconds(items[i].TTL)
	})
	if err != nil {
		return err
	}
	mask := k.durableMaskForItems(ns, items)
	unlock := k.lockDurableShardMask(mask)
	defer unlock()

	now := k.clock()
	lastIdx := make(map[string]int, len(items))
	k.mu.Lock()
	nsMap := k.ensureNSLocked(ns)
	for i, it := range items {
		lastIdx[it.Key] = i
		sec := ttlToWholeSeconds(it.TTL)
		var exp time.Time
		if sec > 0 {
			exp = now.Add(time.Duration(sec) * time.Second)
		}
		nsMap[it.Key] = kvMemEntry{value: bytes.Clone(it.Value), expiresAt: exp}
	}
	k.mu.Unlock()

	if mask == 0 {
		return nil
	}
	for i, it := range items {
		if lastIdx[it.Key] != i || !IsDurableKVEntry(ns, it.Key) {
			continue
		}
		effTTL := time.Duration(ttlToWholeSeconds(it.TTL)) * time.Second
		if pErr := k.persistence.Set(ctx, ns, it.Key, bytes.Clone(it.Value), effTTL); pErr != nil {
			return pErr
		}
	}
	return nil
}

func (k *localKV) durableMaskForItems(ns string, items []pluginsdk.KVItem) uint64 {
	if k.persistence == nil {
		return 0
	}
	var mask uint64
	for _, it := range items {
		if IsDurableKVEntry(ns, it.Key) {
			mask |= uint64(1) << kvPersistShard(ns, it.Key)
		}
	}
	return mask
}

func (k *localKV) durableMaskForKeys(ns string, keys []string) uint64 {
	if k.persistence == nil {
		return 0
	}
	var mask uint64
	for _, key := range keys {
		if IsDurableKVEntry(ns, key) {
			mask |= uint64(1) << kvPersistShard(ns, key)
		}
	}
	return mask
}

func (k *localKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	if err := protocol.CheckKVBatchKeys(ns, keys); err != nil {
		return err
	}
	mask := k.durableMaskForKeys(ns, keys)
	unlock := k.lockDurableShardMask(mask)
	defer unlock()

	k.mu.Lock()
	if nsMap := k.data[ns]; nsMap != nil {
		for _, key := range keys {
			delete(nsMap, key)
		}
		if len(nsMap) == 0 {
			delete(k.data, ns)
		}
	}
	k.mu.Unlock()

	if mask == 0 {
		return nil
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if seen[key] || !IsDurableKVEntry(ns, key) {
			continue
		}
		seen[key] = true
		if pErr := k.persistence.Delete(ctx, ns, key); pErr != nil {
			return pErr
		}
	}
	return nil
}

func (k *localKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	ttlSec := casTTLToWholeSeconds(req.TTL)
	if err := protocol.CheckKVCompareAndSwap(ns, key, req.ExpectFound, len(req.Expect), req.Delete, len(req.Value), ttlSec); err != nil {
		return pluginsdk.KVCASResult{}, err
	}
	durable := k.persistence != nil && IsDurableKVEntry(ns, key)
	var mask uint64
	if durable {
		mask = uint64(1) << kvPersistShard(ns, key)
	}
	unlock := k.lockDurableShardMask(mask)
	defer unlock()

	now := k.clock()
	effTTL := time.Duration(ttlSec) * time.Second

	k.mu.Lock()
	nsMap := k.ensureNSLocked(ns)
	cur, found := nsMap[key]
	if found && !cur.expiresAt.IsZero() && !now.Before(cur.expiresAt) {
		delete(nsMap, key)
		found = false
	}
	if found != req.ExpectFound || (found && !bytes.Equal(cur.value, req.Expect)) {
		var curVal []byte
		if found {
			curVal = bytes.Clone(cur.value)
		}
		if len(nsMap) == 0 {
			delete(k.data, ns)
		}
		k.mu.Unlock()
		return pluginsdk.KVCASResult{Swapped: false, Found: found, Current: curVal}, nil
	}
	if req.Delete {
		delete(nsMap, key)
		if len(nsMap) == 0 {
			delete(k.data, ns)
		}
		k.mu.Unlock()
		if durable {
			if err := k.persistence.Delete(ctx, ns, key); err != nil {
				return pluginsdk.KVCASResult{}, err
			}
		}
		return pluginsdk.KVCASResult{Swapped: true, Found: false}, nil
	}
	writtenCopy := bytes.Clone(req.Value)
	var exp time.Time
	if ttlSec > 0 {
		exp = now.Add(effTTL)
	}
	nsMap[key] = kvMemEntry{value: writtenCopy, expiresAt: exp}
	k.mu.Unlock()

	if durable {
		if err := k.persistence.Set(ctx, ns, key, writtenCopy, effTTL); err != nil {
			return pluginsdk.KVCASResult{}, err
		}
	}
	return pluginsdk.KVCASResult{Swapped: true, Found: true, Current: bytes.Clone(writtenCopy)}, nil
}

func ttlToWholeSeconds(ttl time.Duration) int64 {
	if ttl < 0 {
		return -1
	}
	return int64(ttl / time.Second)
}

func casTTLToWholeSeconds(ttl time.Duration) int64 {
	if ttl < 0 {
		return -1
	}
	s := int64(ttl / time.Second)
	if ttl%time.Second != 0 {
		s++
	}
	return min(s, protocol.KVMaxTTLSeconds)
}

var (
	_ pluginsdk.KVBatch = (*localKV)(nil)
	_ pluginsdk.KVCAS   = (*localKV)(nil)
)
