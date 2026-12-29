package valkey_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func codexOptions(redisURL, prefix string) valkey.Options {
	id := codexIdentity()
	return valkey.OptionsFor(id, &config.Config{RedisURL: redisURL, RedisDB: id.RedisDB(), RedisPrefix: prefix})
}

// codexLeaseKey is the literal key deployed instances use.
const codexLeaseKey = "codex_hub:singleton_lease"

func openMiniValkey(t *testing.T) (*miniredis.Miniredis, *valkey.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	cli, err := valkey.Open(codexOptions("redis://"+mr.Addr()+"/0", "cxhub:"))
	if err != nil {
		t.Fatalf("valkey.Open: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if err := cli.Ping(context.Background()); err != nil {
		t.Fatalf("cli.Ping: %v", err)
	}
	return mr, cli
}

func TestAdminSessionsSlidingExpiryAndHashIsolation(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()

	rawTok, err := cli.CreateSession(ctx, 42, "admin", 10*time.Minute)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !strings.HasPrefix(rawTok, "s2h_") {
		t.Fatalf("unexpected session token: %q", rawTok)
	}

	// Verify DB 1 is used (DB 0 must have zero keys) and raw token never appears in DB 1 keys or values.
	if len(mr.DB(0).Keys()) != 0 {
		t.Fatalf("expected DB 0 empty when RedisDB=1, got %v", mr.DB(0).Keys())
	}
	db1 := mr.DB(1)
	for _, k := range db1.Keys() {
		if strings.Contains(k, rawTok) {
			t.Fatalf("Valkey key leaked raw session token: %q", k)
		}
		v, _ := db1.Get(k)
		if strings.Contains(v, rawTok) {
			t.Fatalf("Valkey value leaked raw session token: %q", v)
		}
	}

	// Advance 8 minutes (< 10m TTL), read with 10m slideTTL, then advance another 8 minutes (total 16m > initial 10m).
	mr.FastForward(8 * time.Minute)
	sess, err := cli.GetSession(ctx, rawTok, 10*time.Minute)
	if err != nil {
		t.Fatalf("GetSession before expiry: %v", err)
	}
	if sess.UserID != 42 || sess.Role != "admin" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	mr.FastForward(8 * time.Minute)
	if _, err := cli.GetSession(ctx, rawTok, 10*time.Minute); err != nil {
		t.Fatalf("GetSession after sliding renewal failed: %v", err)
	}

	// Advance past full 10m window without renewal -> must expire.
	mr.FastForward(11 * time.Minute)
	if _, err := cli.GetSession(ctx, rawTok, 10*time.Minute); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("expired session err = %v, want ErrNotFound", err)
	}

	// Explicit DeleteSession.
	tok2, err := cli.CreateSession(ctx, 7, "viewer", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.DeleteSession(ctx, tok2); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := cli.GetSession(ctx, tok2, 0); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("deleted session err = %v, want ErrNotFound", err)
	}
}

func TestOAuthSessionsAndDistributedLocks(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()

	payload := []byte(`{"verifier":"pkce_123","proxy_url":"socks5://127.0.0.1:1080"}`)
	if err := cli.SaveOAuthSession(ctx, "codex", "sess_abc", payload, 5*time.Minute); err != nil {
		t.Fatalf("SaveOAuthSession: %v", err)
	}
	got, err := cli.GetOAuthSession(ctx, "codex", "sess_abc")
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("GetOAuthSession = (%q, %v)", got, err)
	}
	if err := cli.DeleteOAuthSession(ctx, "codex", "sess_abc"); err != nil {
		t.Fatalf("DeleteOAuthSession: %v", err)
	}
	if _, err := cli.GetOAuthSession(ctx, "codex", "sess_abc"); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("deleted oauth session err = %v", err)
	}

	// Lock mutual exclusion and owner-checked unlock.
	unlock1, ok1, err := cli.TryLock(ctx, "refresh:acct:1", 30*time.Second)
	if err != nil || !ok1 {
		t.Fatalf("TryLock 1 = (%v, %v)", ok1, err)
	}
	_, ok2, err := cli.TryLock(ctx, "refresh:acct:1", 30*time.Second)
	if err != nil || ok2 {
		t.Fatalf("TryLock 2 while held = (%v, %v), want false nil", ok2, err)
	}

	// Simulate lock1 TTL expiring and lock3 acquiring before unlock1 runs: unlock1 must NOT evict lock3!
	mr.FastForward(31 * time.Second)
	unlock3, ok3, err := cli.TryLock(ctx, "refresh:acct:1", 30*time.Second)
	if err != nil || !ok3 {
		t.Fatalf("TryLock 3 after expiry = (%v, %v)", ok3, err)
	}
	unlock1(ctx)
	if _, ok4, _ := cli.TryLock(ctx, "refresh:acct:1", 30*time.Second); ok4 {
		t.Fatal("stale unlock1 must not delete lock3")
	}
	unlock3(ctx)
	unlock5, ok5, err := cli.TryLock(ctx, "refresh:acct:1", 30*time.Second)
	if err != nil || !ok5 {
		t.Fatalf("TryLock 5 after unlock3 = (%v, %v)", ok5, err)
	}
	unlock5(ctx)

	// Atomic owner-checked AcquireLock / RenewLock / ReleaseLock.
	if ok, err := cli.AcquireLock(ctx, "owner:42", "tok-A", 20*time.Second); err != nil || !ok {
		t.Fatalf("AcquireLock tok-A = (%v, %v)", ok, err)
	}
	if ok, err := cli.RenewLock(ctx, "owner:42", "tok-B", 20*time.Second); err != nil || ok {
		t.Fatalf("RenewLock wrong owner tok-B = (%v, %v), want false nil", ok, err)
	}
	mr.FastForward(15 * time.Second)
	if ok, err := cli.RenewLock(ctx, "owner:42", "tok-A", 20*time.Second); err != nil || !ok {
		t.Fatalf("RenewLock tok-A = (%v, %v), want true nil", ok, err)
	}
	mr.FastForward(10 * time.Second) // 25s total > original 20s TTL, still alive thanks to atomic PEXPIRE!
	if ok, err := cli.AcquireLock(ctx, "owner:42", "tok-B", 20*time.Second); err != nil || ok {
		t.Fatalf("AcquireLock tok-B while renewed tok-A alive = (%v, %v), want false nil", ok, err)
	}
	_ = cli.ReleaseLock(ctx, "owner:42", "tok-B")
	if ok, _ := cli.AcquireLock(ctx, "owner:42", "tok-B", 20*time.Second); ok {
		t.Fatal("ReleaseLock with wrong owner tok-B must not delete tok-A's lock")
	}
	if err := cli.ReleaseLock(ctx, "owner:42", "tok-A"); err != nil {
		t.Fatalf("ReleaseLock tok-A: %v", err)
	}
}

func TestAPIKeyCacheAndEngineKV(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()

	rawKey, prefix, hash, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	entry := valkey.CachedAPIKey{
		ID:        99,
		Name:      "acct-99",
		Kind:      crypto.KeyKindAccount,
		AccountID: 15,
		KeyPrefix: prefix,
		Status:    "active",
	}
	if err := cli.SetCachedAPIKey(ctx, rawKey, entry, 5*time.Minute); err != nil {
		t.Fatalf("SetCachedAPIKey: %v", err)
	}
	for _, k := range mr.DB(1).Keys() {
		if strings.Contains(k, rawKey) {
			t.Fatalf("Valkey key leaked raw API key: %q", k)
		}
	}
	gotKey, err := cli.GetCachedAPIKey(ctx, hash)
	if err != nil || gotKey.AccountID != 15 || gotKey.ID != 99 {
		t.Fatalf("GetCachedAPIKey = (%+v, %v)", gotKey, err)
	}
	if err := cli.InvalidateAPIKeysWithError(ctx, hash); err != nil {
		t.Fatalf("InvalidateAPIKeysWithError: %v", err)
	}
	if _, err := cli.GetCachedAPIKey(ctx, rawKey); !errors.Is(err, valkey.ErrNotFound) {
		t.Fatalf("after the invalidation err = %v, want ErrNotFound", err)
	}

	// EngineKV across namespaces with colons/globs and optional TTLs.
	if err := cli.EngineKVSet(ctx, "cookies:v1", "acct:1", []byte("jar-1"), 0); err != nil {
		t.Fatalf("EngineKVSet 1: %v", err)
	}
	if err := cli.EngineKVSet(ctx, "cookies:v1", "acct:2", []byte("jar-2"), 2*time.Minute); err != nil {
		t.Fatalf("EngineKVSet 2: %v", err)
	}
	if err := cli.EngineKVSet(ctx, "statsig*v1", "acct:1", []byte("other-ns"), 0); err != nil {
		t.Fatalf("EngineKVSet other ns: %v", err)
	}

	nsMap, err := cli.EngineKVLoadNamespace(ctx, "cookies:v1")
	if err != nil || len(nsMap) != 2 || string(nsMap["acct:1"].Value) != "jar-1" || string(nsMap["acct:2"].Value) != "jar-2" {
		t.Fatalf("EngineKVLoadNamespace = (%v, %v)", nsMap, err)
	}
	if !nsMap["acct:1"].ExpiresAt.IsZero() {
		t.Fatalf("expected persistent acct:1 ExpiresAt to be zero, got %v", nsMap["acct:1"].ExpiresAt)
	}
	remTTL := time.Until(nsMap["acct:2"].ExpiresAt)
	if remTTL <= time.Minute || remTTL > 2*time.Minute+5*time.Second {
		t.Fatalf("expected acct:2 ExpiresAt ~2m in future, got remaining=%v", remTTL)
	}

	// Expire acct:2 (2m TTL), acct:1 (no TTL) must remain.
	mr.FastForward(3 * time.Minute)
	nsMapAfter, err := cli.EngineKVLoadNamespace(ctx, "cookies:v1")
	if err != nil || len(nsMapAfter) != 1 || string(nsMapAfter["acct:1"].Value) != "jar-1" {
		t.Fatalf("EngineKVLoadNamespace after TTL = (%v, %v)", nsMapAfter, err)
	}

	if err := cli.EngineKVDelete(ctx, "cookies:v1", "acct:1"); err != nil {
		t.Fatalf("EngineKVDelete: %v", err)
	}
	nsMapEmpty, err := cli.EngineKVLoadNamespace(ctx, "cookies:v1")
	if err != nil || len(nsMapEmpty) != 0 {
		t.Fatalf("EngineKVLoadNamespace after delete = (%v, %v)", nsMapEmpty, err)
	}
}

func TestSingletonLeaseAcquireRenewReleaseAndPrefixIsolation(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()

	// 1. Acquire lease via StartSingletonLeaseGuard and verify literal key "codex_hub:singleton_lease" in DB 1.
	g1, err := cli.StartSingletonLeaseGuard(ctx, "inst-alpha", 90*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("StartSingletonLeaseGuard 1: %v", err)
	}
	defer func() { _ = g1.Close() }()

	gotVal, gErr := mr.DB(1).Get(codexLeaseKey)
	if gErr != nil || gotVal != "inst-alpha" {
		t.Fatalf("DB 1 %q = (%q, %v), want inst-alpha", codexLeaseKey, gotVal, gErr)
	}

	// 2. Second live instance on the same prefix fails fast with ErrSingletonLeaseHeld.
	_, err2 := cli.StartSingletonLeaseGuard(ctx, "inst-beta", 90*time.Millisecond, nil)
	if !errors.Is(err2, valkey.ErrSingletonLeaseHeld) || !strings.Contains(err2.Error(), "single-instance stateful engine") {
		t.Fatalf("expected ErrSingletonLeaseHeld, got: %v", err2)
	}

	// 3. Unique RedisPrefix isolates cleanly on the same Valkey server.
	isoCli, err := valkey.Open(codexOptions("redis://"+mr.Addr()+"/0", "cxhub_iso_2:"))
	if err != nil {
		t.Fatalf("valkey.Open iso: %v", err)
	}
	defer func() { _ = isoCli.Close() }()
	gIso, err := isoCli.StartSingletonLeaseGuard(ctx, "inst-iso", 90*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("isolated prefix StartSingletonLeaseGuard failed: %v", err)
	}
	_ = gIso.Release(ctx)

	if !strings.Contains(err2.Error(), "codex-hub is a single-instance") || !strings.Contains(err2.Error(), "CODEX_HUB_IGNORE_SINGLETON_LEASE=true") {
		t.Fatalf("held lease message = %v", err2)
	}
	if keys := mr.DB(1).Keys(); len(keys) != 1 || keys[0] != codexLeaseKey {
		t.Fatalf("keys = %v", keys)
	}

	// 4. Background renewal every ttl/3 (~30ms) keeps lease alive past initial 90ms wall clock.
	time.Sleep(110 * time.Millisecond)
	if err := cli.AcquireSingletonLease(ctx, "inst-beta", 90*time.Millisecond); !errors.Is(err, valkey.ErrSingletonLeaseHeld) {
		t.Fatalf("expected renewed lease to still block inst-beta, got: %v", err)
	}

	// 5. Releasing g1 deletes the lease immediately so inst-beta can start without waiting for TTL expiry.
	if err := g1.Release(ctx); err != nil {
		t.Fatalf("g1.Release: %v", err)
	}
	g2, err := cli.StartSingletonLeaseGuard(ctx, "inst-beta", valkey.DefaultSingletonLeaseTTL, nil)
	if err != nil {
		t.Fatalf("StartSingletonLeaseGuard after release failed: %v", err)
	}
	if err := g2.Release(ctx); err != nil {
		t.Fatalf("g2.Release: %v", err)
	}

	// 6. Self-fencing on ErrSingletonLeaseHeld when another live instance usurps the lease.
	lostCh1 := make(chan error, 1)
	gFence1, err := cli.StartSingletonLeaseGuard(ctx, "inst-victim", 60*time.Millisecond, nil, func(lostErr error) {
		lostCh1 <- lostErr
	})
	if err != nil {
		t.Fatalf("StartSingletonLeaseGuard inst-victim: %v", err)
	}
	defer func() { _ = gFence1.Close() }()
	_ = mr.DB(1).Set(codexLeaseKey, "inst-usurper")
	select {
	case lostErr := <-lostCh1:
		if !errors.Is(lostErr, valkey.ErrSingletonLeaseHeld) {
			t.Fatalf("expected ErrSingletonLeaseHeld in onLost, got %v", lostErr)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for onLost on stolen singleton lease")
	}
	// Releasing deposed victim must NOT delete inst-usurper's lease!
	_ = gFence1.Release(ctx)
	if holder, _ := mr.DB(1).Get(codexLeaseKey); holder != "inst-usurper" {
		t.Fatalf("victim Release overwrote usurper lease: holder=%q", holder)
	}
	_ = cli.ReleaseSingletonLease(ctx, "inst-usurper")

	// 7. Self-fencing when Valkey renewal fails continuously beyond remaining lease TTL.
	lostCh2 := make(chan error, 1)
	gFence2, err := cli.StartSingletonLeaseGuard(ctx, "inst-partitioned", 60*time.Millisecond, nil, func(lostErr error) {
		lostCh2 <- lostErr
	})
	if err != nil {
		t.Fatalf("StartSingletonLeaseGuard inst-partitioned: %v", err)
	}
	defer func() { _ = gFence2.Close() }()
	mr.SetError("LOADING Valkey is loading the dataset in memory")
	select {
	case lostErr := <-lostCh2:
		if lostErr == nil || !strings.Contains(lostErr.Error(), "singleton lease expired after renewal failure") {
			t.Fatalf("unexpected partition fencing error: %v", lostErr)
		}
	case <-time.After(time.Second):
		mr.SetError("")
		t.Fatal("timed out waiting for onLost after renewal failures exceeded TTL")
	}
	mr.SetError("")
}

// Every key of the deployed Codex Hub, spelled out: renaming one would drop live sessions, locks or engine state.
func TestKeyNamesOfTheDeployedHub(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()
	check := func(what, want string) {
		t.Helper()
		keys := mr.DB(1).Keys()
		if len(keys) != 1 || keys[0] != want {
			t.Errorf("%s keys = %v, want %q", what, keys, want)
		}
		mr.FlushAll()
	}
	tok, err := cli.CreateSession(ctx, 1, "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check("session", "cxhub:sess:"+crypto.HashToken(tok))
	hash := crypto.HashToken("cxh_ak_x")
	_ = cli.SetCachedAPIKey(ctx, hash, valkey.CachedAPIKey{ID: 1, Status: "active"}, time.Minute)
	check("API key", "cxhub:ak:"+hash)
	_ = cli.SaveOAuthSession(ctx, "codex", "sid", []byte("x"), time.Minute)
	check("OAuth session", "cxhub:oauth:codex:sid")
	_, _, _ = cli.TryLock(ctx, "refresh:1", time.Minute)
	check("lock", "cxhub:lock:refresh:1")
	_ = cli.EngineKVSet(ctx, "ns", "k", []byte("v"), 0)
	check("engine KV", "cxhub:kv:ns:k")
}

func TestAcquireSingletonLeaseIfEnabled(t *testing.T) {
	t.Parallel()
	mr, cli := openMiniValkey(t)
	ctx := context.Background()
	if guard, err := cli.AcquireSingletonLeaseIfEnabled(ctx, true, nil); guard != nil || err != nil {
		t.Fatalf("ignored lease = %v, %v", guard, err)
	}
	guard, err := cli.AcquireSingletonLeaseIfEnabled(ctx, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if holder, _ := mr.DB(1).Get(codexLeaseKey); strings.Count(holder, ":") < 2 {
		t.Fatalf("holder = %q, want host:pid:uuid", holder)
	}
	if _, err := cli.AcquireSingletonLeaseIfEnabled(ctx, false, nil); !errors.Is(err, valkey.ErrSingletonLeaseHeld) {
		t.Fatalf("second instance: err = %v", err)
	}
	if err := guard.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyPrefixMeansTheDefaultOne(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	cli, err := valkey.Open(codexOptions("redis://"+mr.Addr(), " "))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if err := cli.AcquireSingletonLease(context.Background(), "a", time.Minute); err != nil {
		t.Fatal(err)
	}
	if keys := mr.DB(1).Keys(); len(keys) != 1 || keys[0] != codexLeaseKey {
		t.Fatalf("keys = %v", keys)
	}
	if _, err := valkey.Open(valkey.Options{RedisURL: "redis://" + mr.Addr()}); err == nil {
		t.Fatal("a client without any prefix must be refused")
	}
}
