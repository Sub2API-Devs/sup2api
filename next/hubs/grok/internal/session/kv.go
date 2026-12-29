// Package session keeps what makes many callers look like one Grok client per account: a few conversations,
// and which of them each response belongs to. All of it lives in memory and is written through to Valkey, so that a
// restart does not look like a new client.
package session

import (
	"context"
	"hash/fnv"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	// namespace holds every key of this package in Valkey.
	namespace = "session"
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

// Sealer encrypts what is written to Valkey: it links callers to their
// conversations. A value only opens under its key.
type Sealer interface {
	Seal(key string, plain []byte) ([]byte, error)
	Unseal(key string, stored []byte) ([]byte, error)
}

// memoryKV is the state of every account. One process owns the data, so memory is the authority; Valkey only has to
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

// get returns the live value of key. Values are replaced, never changed, so the result needs no copy.
func (kv *memoryKV) get(key string) ([]byte, bool) {
	kv.mu.RLock()
	defer kv.mu.RUnlock()
	return kv.live(key)
}

// set stores value under key for ttl; 0 keeps it for good.
func (kv *memoryKV) set(ctx context.Context, key string, value []byte, ttl time.Duration) {
	_ = kv.update(ctx, key, ttl, func([]byte) ([]byte, error) { return value, nil })
}

// update replaces the value of key with what change makes of it. Nobody else writes key meanwhile. The only errors are
// those of change, which leave the value as it is.
func (kv *memoryKV) update(ctx context.Context, key string, ttl time.Duration, change func(cur []byte) ([]byte, error)) error {
	lock := kv.writeLock(key)
	lock.Lock()
	defer lock.Unlock()
	cur, _ := kv.get(key)
	value, err := change(cur)
	if err != nil {
		return err
	}
	entry := valkey.EngineKVEntry{Value: value}
	if ttl > 0 {
		entry.ExpiresAt = kv.clock().Add(ttl)
	}
	kv.mu.Lock()
	kv.data[key] = entry
	kv.mu.Unlock()

	// A caller that hangs up must not leave Valkey behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := kv.persist(ctx, key, value, ttl); err != nil {
		kv.log.Warn("grok-hub: session state was not saved to Valkey", "error", err.Error())
	}
	return nil
}

func (kv *memoryKV) persist(ctx context.Context, key string, value []byte, ttl time.Duration) error {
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
	slices.Sort(keys) // "pool:" before the many "resp:", should the time not suffice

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

// keys returns the live keys that start with prefix.
func (kv *memoryKV) keys(prefix string) []string {
	kv.mu.RLock()
	defer kv.mu.RUnlock()
	var keys []string
	for key := range kv.data {
		if _, ok := kv.live(key); ok && strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys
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
