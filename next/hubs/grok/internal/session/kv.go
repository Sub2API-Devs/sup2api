// Package session keeps what makes many callers look like one Grok client per account: a few conversation IDs, one
// session ID, and the cookies xAI set. All of it lives in memory and is written through to Valkey, so that a restart
// does not look like a new client.
package session

import (
	"bytes"
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	// namespace holds every key of this package in Valkey.
	namespace    = "session"
	listPageSize = 500
	// deleteParallel bounds the deletions in Valkey that run at once.
	deleteParallel = 16
	// purgeTimeout bounds how long forgetting an account waits for Valkey.
	purgeTimeout = 3 * time.Second
)

// persistence is the part of *valkey.Client this package uses.
type persistence interface {
	EngineKVLoadNamespace(ctx context.Context, ns string) (map[string]valkey.EngineKVEntry, error)
	EngineKVSet(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error
	EngineKVDelete(ctx context.Context, ns, key string) error
}

var _ persistence = (*valkey.Client)(nil)

// Sealer encrypts what is written to Valkey: the cookies may be as good as a login. A value only opens under its key.
type Sealer interface {
	Seal(key string, plain []byte) ([]byte, error)
	Unseal(key string, stored []byte) ([]byte, error)
}

// memoryKV is the backend of kvstore.Store. One process owns the data, so memory is the authority; Valkey only has to
// survive a restart, and a failure to write there is logged, not returned. Only the copy in Valkey is encrypted.
type memoryKV struct {
	db    persistence
	seal  Sealer
	log   *slog.Logger
	clock func() time.Time

	// writeLocks keep the Valkey writes of one key in the order of its memory writes.
	writeLocks [64]sync.Mutex
	mu         sync.RWMutex
	data       map[string]valkey.EngineKVEntry
}

func loadKV(ctx context.Context, db persistence, seal Sealer, clock func() time.Time, log *slog.Logger) (*memoryKV, error) {
	data, err := db.EngineKVLoadNamespace(ctx, namespace)
	if err != nil {
		return nil, err
	}
	unreadable := 0
	for key, entry := range data {
		if entry.Value, err = seal.Unseal(key, entry.Value); err != nil {
			delete(data, key)
			unreadable++
			continue
		}
		data[key] = entry
	}
	if unreadable > 0 {
		log.Warn("grok-hub: skipped session state that cannot be decrypted", "entries", unreadable)
	}
	return &memoryKV{db: db, seal: seal, log: log, clock: clock, data: data}, nil
}

func (kv *memoryKV) live(key string) ([]byte, bool) {
	e, ok := kv.data[key]
	if !ok || (!e.ExpiresAt.IsZero() && !kv.clock().Before(e.ExpiresAt)) {
		return nil, false
	}
	return e.Value, true
}

// Get implements pluginsdk.KV.
func (kv *memoryKV) Get(_ context.Context, _, key string) ([]byte, bool, error) {
	kv.mu.RLock()
	defer kv.mu.RUnlock()
	v, ok := kv.live(key)
	return bytes.Clone(v), ok, nil
}

// Set implements pluginsdk.KV.
func (kv *memoryKV) Set(ctx context.Context, _, key string, value []byte, ttl time.Duration) error {
	kv.write(ctx, key, value, ttl, nil)
	return nil
}

// Delete implements pluginsdk.KV.
func (kv *memoryKV) Delete(ctx context.Context, _, key string) error {
	kv.write(ctx, key, nil, 0, nil)
	return nil
}

// CompareAndSwap implements pluginsdk.KVCAS.
func (kv *memoryKV) CompareAndSwap(ctx context.Context, _, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	value := req.Value
	if req.Delete {
		value = nil
	} else if value == nil {
		return pluginsdk.KVCASResult{}, errors.New("session: a swap needs a value")
	}
	return kv.write(ctx, key, value, req.TTL, &req), nil
}

// write stores value, or deletes the key when value is nil. With cond it does so only when cond holds.
func (kv *memoryKV) write(ctx context.Context, key string, value []byte, ttl time.Duration, cond *pluginsdk.KVCASRequest) pluginsdk.KVCASResult {
	lock := kv.writeLock(key)
	lock.Lock()
	defer lock.Unlock()

	kv.mu.Lock()
	if cur, found := kv.live(key); cond != nil && (found != cond.ExpectFound || (found && !bytes.Equal(cur, cond.Expect))) {
		kv.mu.Unlock()
		return pluginsdk.KVCASResult{Found: found, Current: bytes.Clone(cur)}
	}
	if value == nil {
		delete(kv.data, key)
	} else {
		entry := valkey.EngineKVEntry{Value: bytes.Clone(value)}
		if ttl > 0 {
			entry.ExpiresAt = kv.clock().Add(ttl)
		}
		kv.data[key] = entry
	}
	kv.mu.Unlock()

	// A caller that hangs up must not leave Valkey behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := kv.persist(ctx, key, value, ttl); err != nil {
		kv.log.Warn("grok-hub: session state was not saved to Valkey", "error", err.Error())
	}
	return pluginsdk.KVCASResult{Swapped: true, Found: value != nil, Current: value}
}

func (kv *memoryKV) persist(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if value == nil {
		return kv.db.EngineKVDelete(ctx, namespace, key)
	}
	sealed, err := kv.seal.Seal(key, value)
	if err != nil {
		return err
	}
	return kv.db.EngineKVSet(ctx, namespace, key, sealed, ttl)
}

// deleteMatching deletes the keys match accepts: from memory at once, then from Valkey for at most purgeTimeout in
// all. The account's calls wait for it, and an account may have very many responses.
func (kv *memoryKV) deleteMatching(ctx context.Context, match func(key string) bool) {
	var keys []string
	kv.mu.Lock()
	for key := range kv.data {
		if match(key) {
			delete(kv.data, key)
			keys = append(keys, key)
		}
	}
	kv.mu.Unlock()
	slices.Sort(keys) // "cookie:" and "pool:" before the many "resp:", should the time not suffice

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), purgeTimeout)
	defer cancel()
	queue := make(chan string, len(keys))
	for _, key := range keys {
		queue <- key
	}
	close(queue)
	var deleted atomic.Int64
	var wg sync.WaitGroup
	for range min(deleteParallel, len(keys)) {
		wg.Go(func() { kv.unpersistAll(ctx, queue, &deleted) })
	}
	// The client of Valkey may notice the end of ctx late, so do not wait for it.
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-ctx.Done():
	}
	if left := int64(len(keys)) - deleted.Load(); left > 0 {
		kv.log.Warn("grok-hub: session state was not deleted from Valkey", "entries", left)
	}
}

// unpersistAll deletes the keys of queue from Valkey until ctx ends, and counts them in deleted.
func (kv *memoryKV) unpersistAll(ctx context.Context, queue <-chan string, deleted *atomic.Int64) {
	for key := range queue {
		if ctx.Err() == nil && kv.unpersist(ctx, key) == nil {
			deleted.Add(1)
		}
	}
}

// unpersist deletes key from Valkey unless it has been written again since it was deleted from memory.
func (kv *memoryKV) unpersist(ctx context.Context, key string) error {
	lock := kv.writeLock(key)
	lock.Lock()
	defer lock.Unlock()
	kv.mu.RLock()
	_, again := kv.data[key]
	kv.mu.RUnlock()
	if again {
		return nil
	}
	return kv.db.EngineKVDelete(ctx, namespace, key)
}

func (kv *memoryKV) writeLock(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &kv.writeLocks[h.Sum32()%uint32(len(kv.writeLocks))]
}

// List implements pluginsdk.KV.
func (kv *memoryKV) List(_ context.Context, _, prefix, cursor string, limit int) ([]string, string, error) {
	kv.mu.RLock()
	var keys []string
	for key := range kv.data {
		if _, ok := kv.live(key); ok && key > cursor && strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	kv.mu.RUnlock()
	slices.Sort(keys)
	if limit <= 0 || limit > listPageSize {
		limit = listPageSize
	}
	if len(keys) <= limit {
		return keys, "", nil
	}
	return keys[:limit], keys[limit-1], nil
}

// sweep drops expired entries from memory; Valkey drops its own.
func (kv *memoryKV) sweep() {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	for key := range kv.data {
		if _, ok := kv.live(key); !ok {
			delete(kv.data, key)
		}
	}
}

// kvHost gives kvstore the one host service it needs here. Any other call panics on the nil interface.
type kvHost struct {
	pluginsdk.Host
	kv *memoryKV
}

// KV implements pluginsdk.Host.
func (h kvHost) KV() pluginsdk.KV { return h.kv }
