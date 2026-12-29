package kvstore

import (
	"context"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// LockHandle represents an acquired distributed cluster lock (or an in-process
// fallback lock entry when Host == nil in unit tests).
type LockHandle struct {
	store   *Store
	name    string
	sdkLock *pluginsdk.Lock
	localID uint64
}

// Name returns the lock name.
func (h *LockHandle) Name() string {
	if h == nil {
		return ""
	}
	return h.name
}

// SDKLock returns the underlying *pluginsdk.Lock when backed by Host.Locks(), or nil in offline tests.
func (h *LockHandle) SDKLock() *pluginsdk.Lock {
	if h == nil {
		return nil
	}
	return h.sdkLock
}

// Keep starts background lock renewal via pluginsdk.Lock.Keep when backed by
// Host.Locks(), or returns a cancellable child context in offline unit tests.
func (h *LockHandle) Keep(ctx context.Context) (context.Context, context.CancelFunc) {
	if h != nil && h.sdkLock != nil {
		return h.sdkLock.Keep(ctx)
	}
	return context.WithCancel(ctx)
}

// Release releases the lock idempotently.
func (h *LockHandle) Release(ctx context.Context) error {
	if h == nil || h.store == nil {
		return nil
	}
	return h.store.ReleaseLock(ctx, h)
}

// TryAcquireLock attempts a non-blocking distributed lock acquisition via
// Host.Locks(), falling back to a bounded in-process lock table when Host == nil.
func (s *Store) TryAcquireLock(ctx context.Context, name string, ttl time.Duration) (*LockHandle, bool) {
	if name == "" || ttl <= 0 {
		return nil, false
	}
	if s.host != nil && s.host.Locks() != nil {
		lk, acquired, err := s.host.Locks().TryAcquire(ctx, name, ttl)
		if err != nil || !acquired || lk == nil {
			return nil, false
		}
		return &LockHandle{
			store:   s,
			name:    name,
			sdkLock: lk,
		}, true
	}

	nowMs := s.NowMs()
	s.localLocksMu.Lock()
	defer s.localLocksMu.Unlock()

	if existing, held := s.localLocks[name]; held && nowMs < existing.expiresMs {
		return nil, false
	}
	if len(s.localLocks) >= MaxL1Entries {
		s.pruneLocalLocksLocked(nowMs)
	}
	s.localLockSeq++
	id := s.localLockSeq
	s.localLocks[name] = localLockEntry{
		token:     id,
		expiresMs: nowMs + ttl.Milliseconds(),
	}
	return &LockHandle{
		store:   s,
		name:    name,
		localID: id,
	}, true
}

// ReleaseLock releases a previously acquired LockHandle idempotently.
func (s *Store) ReleaseLock(ctx context.Context, h *LockHandle) error {
	if h == nil {
		return nil
	}
	if h.sdkLock != nil {
		return h.sdkLock.Release(ctx)
	}
	if h.localID == 0 || h.name == "" {
		return nil
	}
	s.localLocksMu.Lock()
	if cur, ok := s.localLocks[h.name]; ok && cur.token == h.localID {
		delete(s.localLocks, h.name)
	}
	s.localLocksMu.Unlock()
	return nil
}

func (s *Store) pruneLocalLocksLocked(nowMs int64) {
	for k, e := range s.localLocks {
		if nowMs >= e.expiresMs {
			delete(s.localLocks, k)
		}
	}
	if len(s.localLocks) < MaxL1Entries {
		return
	}
	var oldestKey string
	var oldestExp int64
	first := true
	for k, e := range s.localLocks {
		if first || e.expiresMs < oldestExp {
			oldestKey, oldestExp, first = k, e.expiresMs, false
		}
	}
	if !first {
		delete(s.localLocks, oldestKey)
	}
}
