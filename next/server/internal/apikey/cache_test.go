package apikey

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
)

// reads counts the key lookups of e's database and, while gate is set,
// holds each one until gate is closed; entered is signalled as one starts.
type reads struct {
	n       atomic.Int64
	mu      sync.Mutex
	gate    chan struct{}
	entered chan struct{}
}

func countReads(t *testing.T, e *env) *reads {
	t.Helper()
	r := &reads{}
	require.NoError(t, e.db.Gorm.Callback().Row().Before("gorm:row").Register("test:count_reads", func(*gorm.DB) {
		r.n.Add(1)
		r.mu.Lock()
		gate, entered := r.gate, r.entered
		r.mu.Unlock()
		if gate != nil {
			entered <- struct{}{}
			<-gate
		}
	}))
	return r
}

// hold makes the next reads wait; the returned function lets them go.
func (r *reads) hold() (entered <-chan struct{}, release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gate, r.entered = make(chan struct{}), make(chan struct{}, 64)
	gate := r.gate
	return r.entered, func() {
		r.mu.Lock()
		r.gate = nil
		r.mu.Unlock()
		close(gate)
	}
}

// clock replaces the cache's clock of e by one the test moves.
func clock(e *env) func(time.Duration) {
	var mu sync.Mutex
	now := time.Now()
	e.svc.cache.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
}

func (e *env) pubGroup() int64 {
	return e.exec1(`INSERT INTO groups (name) VALUES ('pub') RETURNING id`)
}

func keyIDOf(t *testing.T, e *env, raw string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, e.db.SQL.QueryRowContext(t.Context(), `SELECT id FROM api_keys WHERE key_hash = $1`, HashKey(raw)).Scan(&id))
	return id
}

// A cached key costs no database read until its entry expires; a write
// nobody announces shows only then.
func TestCacheHitSkipsDatabase(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	r := countReads(t, e)
	advance := clock(e)
	for range 5 {
		_, err := e.svc.Authenticate(t.Context(), raw)
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, r.n.Load())

	e.write(`UPDATE api_keys SET status = 'disabled' WHERE key_hash = $1`, HashKey(raw))
	_, err := e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err, "unannounced write is served from the cache")
	advance(cacheTTL)
	_, err = e.svc.Authenticate(t.Context(), raw)
	require.Equal(t, "unauthenticated", codeOf(err))
	require.EqualValues(t, 2, r.n.Load())
}

// A key with a quota is kept quotaTTL: quota_used grows with every bill,
// which announces nothing.
func TestCacheQuotaKeyShortTTL(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	e.exec(`UPDATE api_keys SET quota_limit = 1 WHERE key_hash = $1`, HashKey(raw))
	r := countReads(t, e)
	advance := clock(e)
	_, err := e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err)
	e.write(`UPDATE api_keys SET quota_used = 1 WHERE key_hash = $1`, HashKey(raw))
	advance(quotaTTL)
	p, err := e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err)
	require.True(t, p.KeyQuota.Exhausted())
	require.EqualValues(t, 2, r.n.Load())
}

// Revoking or disabling a key, and disabling its owner, apply on this node
// at once; dropping one user's keys leaves the others cached.
func TestRevokeAppliesAtOnce(t *testing.T) {
	e := setup(t)
	pub := e.pubGroup()
	other := e.exec1(`INSERT INTO users (email, password_hash) VALUES ('o@x.com', 'x') RETURNING id`)
	a, b, c := e.addKey(e.user, pub), e.addKey(e.user, pub), e.addKey(other, pub)
	r := countReads(t, e)
	for _, raw := range []string{a, b, c} {
		_, err := e.svc.Authenticate(t.Context(), raw)
		require.NoError(t, err)
	}

	status, out := e.do(e.user, "PATCH", fmt.Sprintf("/me/api-keys/%d", keyIDOf(t, e, a)), map[string]any{"status": "disabled"})
	require.Equal(t, 200, status, out)
	_, err := e.svc.Authenticate(t.Context(), a)
	require.Equal(t, "unauthenticated", codeOf(err))

	status, _ = e.do(e.user, "DELETE", fmt.Sprintf("/me/api-keys/%d", keyIDOf(t, e, b)), nil)
	require.Equal(t, 204, status)
	_, err = e.svc.Authenticate(t.Context(), b)
	require.Equal(t, "unauthenticated", codeOf(err))

	// The owner disabled (iam.UpdateUser announces the user).
	reads := r.n.Load()
	e.write(`UPDATE users SET status = 'disabled' WHERE id = $1`, e.user)
	e.svc.InvalidateAPIKeys(t.Context(), core.APIKeyChange{UserIDs: []int64{e.user}})
	e.write(`UPDATE api_keys SET status = 'active' WHERE key_hash = $1`, HashKey(a))
	e.svc.InvalidateAPIKeys(t.Context(), core.APIKeyChange{KeyHashes: []string{HashKey(a)}})
	_, err = e.svc.Authenticate(t.Context(), a)
	require.Equal(t, "unauthenticated", codeOf(err))
	_, err = e.svc.Authenticate(t.Context(), c)
	require.NoError(t, err)
	require.EqualValues(t, reads+1, r.n.Load(), "the other user's key stays cached")
}

// memBus delivers every message to every node's subscribers, as Redis
// pub/sub does, and can simulate a reconnect.
type memBus struct {
	mu         sync.Mutex
	handlers   map[string][]func([]byte)
	reconnects []func()
}

func (b *memBus) Publish(_ context.Context, ch string, p []byte) error {
	b.mu.Lock()
	hs := append([]func([]byte){}, b.handlers[ch]...)
	b.mu.Unlock()
	for _, h := range hs {
		h(p)
	}
	return nil
}

func (b *memBus) Subscribe(ch string, h func([]byte)) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.handlers == nil {
		b.handlers = map[string][]func([]byte){}
	}
	b.handlers[ch] = append(b.handlers[ch], h)
	return func() {}
}

func (b *memBus) OnReconnect(fn func()) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reconnects = append(b.reconnects, fn)
	return func() {}
}

// A change made on another node applies here once apikey:changed arrives;
// after a bus reconnect (messages lost) every key is read again.
func TestCrossNodeInvalidation(t *testing.T) {
	e := setup(t)
	pub := e.pubGroup()
	bus := &memBus{}
	here := New(e.db, bus, e.authz, fakeRegistry{gen: testGen()})
	there := New(e.db, bus, e.authz, fakeRegistry{gen: testGen()})
	a, b := e.addKey(e.user, pub), e.addKey(e.user, pub)
	for _, raw := range []string{a, b} {
		_, err := here.Authenticate(t.Context(), raw)
		require.NoError(t, err)
	}

	require.NoError(t, there.softDelete(t.Context(), keyIDOf(t, e, a), e.user))
	_, err := here.Authenticate(t.Context(), a)
	require.Equal(t, "unauthenticated", codeOf(err))

	e.write(`UPDATE api_keys SET status = 'disabled' WHERE key_hash = $1`, HashKey(b))
	_, err = here.Authenticate(t.Context(), b)
	require.NoError(t, err, "unannounced write is served from the cache")
	for _, fn := range bus.reconnects {
		fn()
	}
	_, err = here.Authenticate(t.Context(), b)
	require.Equal(t, "unauthenticated", codeOf(err))
}

// A read under way when an invalidation comes does not store its row: the
// revoke is not undone by it.
func TestEpochDiscardsRacingRead(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	r := countReads(t, e)
	entered, release := r.hold()
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.Authenticate(context.Background(), raw)
		done <- err
	}()
	<-entered
	// The revoke commits and is announced while the read is still out.
	e.write(`UPDATE api_keys SET status = 'disabled' WHERE key_hash = $1`, HashKey(raw))
	e.svc.InvalidateAPIKeys(t.Context(), core.APIKeyChange{KeyHashes: []string{HashKey(raw)}})
	release()
	<-done
	_, err := e.svc.Authenticate(t.Context(), raw)
	require.Equal(t, "unauthenticated", codeOf(err))
	require.EqualValues(t, 2, r.n.Load())
}

// A hash of no key is remembered missTTL; creating a key drops it.
func TestNegativeCache(t *testing.T) {
	e := setup(t)
	pub := e.pubGroup()
	r := countReads(t, e)
	advance := clock(e)
	unknown := KeyPrefix + "0123456789012345678901234567890123456789"
	for range 3 {
		_, err := e.svc.Authenticate(t.Context(), unknown)
		require.Equal(t, "unauthenticated", codeOf(err))
	}
	require.EqualValues(t, 1, r.n.Load())
	advance(missTTL)
	_, _ = e.svc.Authenticate(t.Context(), unknown)
	require.EqualValues(t, 2, r.n.Load())

	// The key comes to exist: refused while the miss is cached, accepted
	// once its creation is announced (createMine).
	e.write(`INSERT INTO api_keys (user_id, group_id, name, key_prefix, key_hash) VALUES ($1, $2, 'k', $3, $4)`,
		e.user, pub, unknown[:displayPrefix], HashKey(unknown))
	_, err := e.svc.Authenticate(t.Context(), unknown)
	require.Equal(t, "unauthenticated", codeOf(err))
	e.svc.invalidateKeys(t.Context(), HashKey(unknown))
	_, err = e.svc.Authenticate(t.Context(), unknown)
	require.NoError(t, err)
}

// Concurrent misses of one key share one read.
func TestSingleflight(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	r := countReads(t, e)
	entered, release := r.hold()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := e.svc.Authenticate(context.Background(), raw)
			errs <- err
		})
	}
	<-entered
	time.Sleep(50 * time.Millisecond) // let the others join the read
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, r.n.Load())
}

// A WebSocket session authenticates on the upgrade and again before every
// turn (gateway refresh): one read serves them all, and the turn after a
// revoke is refused.
func TestWebSocketTurnsReadOnce(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	r := countReads(t, e)
	for range 1 + 5 { // the upgrade, then five turns
		_, err := e.svc.Authenticate(t.Context(), raw)
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, r.n.Load())
	status, _ := e.do(e.user, "PATCH", fmt.Sprintf("/me/api-keys/%d", keyIDOf(t, e, raw)), map[string]any{"status": "disabled"})
	require.Equal(t, 200, status)
	_, err := e.svc.Authenticate(t.Context(), raw)
	require.Equal(t, "unauthenticated", codeOf(err))
}

// The cache keeps the most recently used keys up to its size.
func TestCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := newKeyCache()
	c.maxLen = 2
	row := &cached{Found: true}
	c.put("a", row, 0)
	c.put("b", row, 0)
	_, _, _ = c.get("a")
	c.put("c", row, 0)
	_, _, okA := c.get("a")
	_, _, okB := c.get("b")
	_, _, okC := c.get("c")
	require.Equal(t, []bool{true, false, true}, []bool{okA, okB, okC})
}

// The shared read is detached from the request but bounded by
// snapshot.LoadTimeout: a hung connection does not keep it forever.
func TestCacheReadDetachedButBounded(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	type seen struct {
		err      error
		deadline time.Time
		ok       bool
	}
	got := make(chan seen, 1)
	require.NoError(t, e.db.Gorm.Callback().Row().Before("gorm:row").Register("test:read_ctx", func(tx *gorm.DB) {
		d, ok := tx.Statement.Context.Deadline()
		got <- seen{tx.Statement.Context.Err(), d, ok}
	}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the client left
	_, _ = e.svc.Authenticate(ctx, raw)
	r := <-got
	require.NoError(t, r.err, "the request's cancellation reached the read")
	require.True(t, r.ok, "the read has no deadline")
	require.False(t, r.deadline.After(time.Now().Add(snapshot.LoadTimeout)))
}

// DropIfExhausted (called after a capped key's row is billed) drops the key
// at once when its cap is reached, so it is refused before quotaTTL; a key
// under its cap stays cached.
func TestDropIfExhausted(t *testing.T) {
	e := setup(t)
	raw := e.addKey(e.user, e.pubGroup())
	id := keyIDOf(t, e, raw)
	e.exec(`UPDATE api_keys SET quota_limit = 1 WHERE id = $1`, id)
	r := countReads(t, e)
	clock(e) // no expiry during the test
	_, err := e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err)

	e.write(`UPDATE api_keys SET quota_used = 0.5 WHERE id = $1`, id)
	e.svc.DropIfExhausted(t.Context(), id)
	_, err = e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err)
	require.EqualValues(t, 1, r.n.Load(), "a key under its cap was dropped")

	e.write(`UPDATE api_keys SET quota_used = 1 WHERE id = $1`, id)
	e.svc.DropIfExhausted(t.Context(), id)
	p, err := e.svc.Authenticate(t.Context(), raw)
	require.NoError(t, err)
	require.True(t, p.KeyQuota.Exhausted(), "the used-up key was served from the cache")
	require.EqualValues(t, 2, r.n.Load())
}
