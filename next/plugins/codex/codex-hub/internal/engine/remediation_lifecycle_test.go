package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type fakeDistributedLocker struct {
	mu          sync.Mutex
	held        map[string]string
	calls       int
	acquireCnt  int
	renewCnt    int
	releaseCnt  int
	nextAutoSeq int
}

func newFakeDistributedLocker() *fakeDistributedLocker {
	return &fakeDistributedLocker{held: make(map[string]string)}
}

func (l *fakeDistributedLocker) TryLock(ctx context.Context, name string, ttl time.Duration) (func(context.Context), bool, error) {
	l.mu.Lock()
	l.nextAutoSeq++
	owner := fmt.Sprintf("try-%d", l.nextAutoSeq)
	l.mu.Unlock()
	ok, err := l.AcquireLock(ctx, name, owner, ttl)
	if err != nil || !ok {
		return nil, false, err
	}
	return func(uCtx context.Context) {
		_ = l.ReleaseLock(uCtx, name, owner)
	}, true, nil
}

func (l *fakeDistributedLocker) AcquireLock(_ context.Context, name, owner string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.acquireCnt++
	if _, exists := l.held[name]; exists {
		return false, nil
	}
	l.held[name] = owner
	return true, nil
}

func (l *fakeDistributedLocker) RenewLock(_ context.Context, name, owner string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.renewCnt++
	if cur, exists := l.held[name]; exists && cur == owner {
		return true, nil
	}
	return false, nil
}

func (l *fakeDistributedLocker) ReleaseLock(_ context.Context, name, owner string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releaseCnt++
	if cur, exists := l.held[name]; exists && cur == owner {
		delete(l.held, name)
	}
	return nil
}

func TestProactiveRefreshPassExpiringAccountsAndDistributedLock(t *testing.T) {
	now := time.Unix(1_770_400_000, 0).UTC()
	var transientFail atomic.Bool
	transientFail.Store(true)

	freshJWT := makeTestJWT("exp@openai.com", "acct-exp", "plus", "2027-08-01T00:00:00Z", now.Unix(), now.Add(2*time.Hour).Unix())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var req refreshWireBody
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.RefreshToken {
		case "rt-good":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  freshJWT,
				"refresh_token": "rt-good-2",
				"id_token":      freshJWT,
				"expires_in":    7200,
			})
		case "rt-revoked":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"refresh_token_invalidated"}`))
		case "rt-flaky":
			if transientFail.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  freshJWT,
				"refresh_token": "rt-flaky-2",
				"id_token":      freshJWT,
				"expires_in":    7200,
			})
		default:
			t.Errorf("unexpected refresh for non-expiring token %q", req.RefreshToken)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	// Account 1: expiring in 5m -> refreshed.
	mem.Put(AccountRuntimeInfo{
		ID: 1, Status: "active",
		Credentials: AccountCredentials{AccessToken: "at-1", RefreshToken: "rt-good", ExpiresAt: now.Add(5 * time.Minute).Unix()},
	})
	// Account 2: expiring in 3m, refresh token revoked -> MarkRefreshRejected.
	mem.Put(AccountRuntimeInfo{
		ID: 2, Status: "rate_limited",
		Credentials: AccountCredentials{AccessToken: "at-2", RefreshToken: "rt-revoked", ExpiresAt: now.Add(3 * time.Minute).Unix()},
	})
	// Account 3: expiring in 4m, transient 503 -> stays active for retry on next tick.
	mem.Put(AccountRuntimeInfo{
		ID: 3, Status: "cooldown",
		Credentials: AccountCredentials{AccessToken: "at-3", RefreshToken: "rt-flaky", ExpiresAt: now.Add(4 * time.Minute).Unix()},
	})
	// Account 4: expires in 2h -> skipped by ListExpiringAccounts!
	mem.Put(AccountRuntimeInfo{
		ID: 4, Status: "active",
		Credentials: AccountCredentials{AccessToken: "at-4", RefreshToken: "rt-never-called", ExpiresAt: now.Add(2 * time.Hour).Unix()},
	})

	locker := newFakeDistributedLocker()
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		Locker:               locker,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// While proactive-refresh-pass lock is held externally, RunProactiveRefreshPass skips cleanly.
	unlockHold, _, _ := locker.TryLock(context.Background(), proactiveRefreshPassLockKey, time.Minute)
	if n := eng.RunProactiveRefreshPass(context.Background()); n != 0 {
		t.Fatalf("expected 0 refreshes when distributed lock is held, got %d", n)
	}
	unlockHold(context.Background())

	if n := eng.RunProactiveRefreshPass(context.Background()); n != 1 {
		t.Fatalf("expected 1 refreshed account on pass 1, got %d", n)
	}
	if mem.RejectedReason(2) == "" {
		t.Fatal("expected account 2 to be marked AUTH_REJECTED")
	}
	if mem.RejectedReason(3) != "" {
		t.Fatalf("transient failure must NOT mark account 3 rejected, got %q", mem.RejectedReason(3))
	}

	// Next pass succeeds for account 3 once transient outage clears.
	transientFail.Store(false)
	if n := eng.RunProactiveRefreshPass(context.Background()); n != 1 {
		t.Fatalf("expected account 3 to refresh on pass 2, got %d", n)
	}
}

func TestPreExecAuthRejectedReactive401TransientAndFreeDowngrade(t *testing.T) {
	now := time.Unix(1_770_500_000, 0).UTC()
	var upstreamHits atomic.Int32
	var refreshMode atomic.Value
	refreshMode.Store("reject")

	freeJWT := makeTestJWT("free@openai.com", "acct-free", "free", "", now.Unix(), now.Add(2*time.Hour).Unix())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			switch refreshMode.Load().(string) {
			case "reject":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			case "transient":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`upstream gateway timeout`))
			case "free_downgrade":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  freeJWT,
					"refresh_token": "rt-free-next",
					"id_token":      freeJWT,
					"expires_in":    7200,
				})
			}
		case "/backend-api/codex/responses":
			upstreamHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+freeJWT {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"expired token"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// 1. BIZ-09: Pre-exec refresh of an expired token fails with AUTH_REJECTED -> abort before hitting upstream!
	acc1 := AccountRuntimeInfo{
		ID: 11, AuthType: TypeOAuth, Status: "active",
		Credentials: AccountCredentials{AccessToken: "at-exp", RefreshToken: "rt-dead", ExpiresAt: now.Add(-time.Minute).Unix()},
	}
	mem.Put(acc1)
	_, err = eng.ExecuteResponsesHTTP(context.Background(), acc1, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if !IsAuthRejected(err) || upstreamHits.Load() != 0 {
		t.Fatalf("BIZ-09 failed: expected pre-exec AUTH_REJECTED with 0 upstream hits, got err=%v hits=%d", err, upstreamHits.Load())
	}

	// The same refusal while the token is only inside the early-refresh window never blocks the call.
	accEarly := acc1
	accEarly.ID, accEarly.Status = 15, "auth_expired"
	accEarly.Credentials.AccessToken, accEarly.Credentials.ExpiresAt = freeJWT, now.Add(time.Minute).Unix()
	mem.Put(accEarly)
	early, err := eng.ExecuteResponsesHTTP(context.Background(), accEarly, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if err != nil || early.StatusCode != http.StatusOK || upstreamHits.Load() != 1 {
		t.Fatalf("still valid token must reach upstream after a refused refresh, got res=%+v err=%v hits=%d", early, err, upstreamHits.Load())
	}
	early.Close()

	// 2. BIZ-07: Reactive 401 refresh fails transiently while RefreshToken != "" -> returns transient *RefreshError without MarkRefreshRejected!
	refreshMode.Store("transient")
	acc2 := AccountRuntimeInfo{
		ID: 12, AuthType: TypeOAuth, Status: "active",
		PlanType:                "plus",
		SubscriptionActiveUntil: "2027-05-01T00:00:00Z",
		Credentials: AccountCredentials{
			AccessToken:             "at-looks-valid-locally",
			RefreshToken:            "rt-live",
			PlanType:                "plus",
			SubscriptionActiveUntil: "2027-05-01T00:00:00Z",
			ExpiresAt:               now.Add(30 * time.Minute).Unix(),
		},
	}
	mem.Put(acc2)
	_, err = eng.ExecuteResponsesHTTP(context.Background(), acc2, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if !IsTransientRefreshError(err) || mem.RejectedReason(12) != "" {
		t.Fatalf("BIZ-07 failed: expected transient *RefreshError and empty RejectedReason, got err=%v rejected=%q", err, mem.RejectedReason(12))
	}

	// 3. BIZ-08: Reactive 401 refresh succeeds with downgraded "free" ID token (no subscription_active_until) -> clears SubscriptionActiveUntil to ""!
	refreshMode.Store("free_downgrade")
	res, err := eng.ExecuteResponsesHTTP(context.Background(), acc2, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after free downgrade refresh, got res=%+v err=%v", res, err)
	}
	_ = res.Close()
	saved, _ := mem.GetAccount(context.Background(), 12)
	if saved.PlanType != "free" || saved.SubscriptionActiveUntil != "" || saved.ResolvedCredentials().SubscriptionActiveUntil != "" {
		t.Fatalf("BIZ-08 failed: expected SubscriptionActiveUntil cleared to empty, got %+v", saved)
	}
}

func TestSingleOwnerAutoResetFiveSecondUsageCacheAndShield(t *testing.T) {
	// Background workers read the clock while the test advances it.
	var clock atomic.Int64
	clock.Store(time.Unix(1_770_600_000, 0).UnixNano())
	var consumeCalls, usageCalls atomic.Int32
	var resetDone atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/codex/responses":
			reset7d := time.Unix(0, clock.Load()).Add(5 * 24 * time.Hour).Unix()
			w.Header().Set("x-codex-secondary-window-minutes", "10080")
			w.Header().Set("x-codex-secondary-used-percent", "100")
			w.Header().Set("x-codex-secondary-reset-at", fmt.Sprintf("%d", reset7d))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"code":"usage_limit_reached","resets_at":%d}}`, reset7d)))
		case "/backend-api/wham/rate-limit-reset-credits/consume":
			consumeCalls.Add(1)
			resetDone.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "reset", "windows_reset": 2})
		case "/backend-api/wham/usage":
			usageCalls.Add(1)
			used := 100.0
			lim := true
			if resetDone.Load() {
				used, lim = 0.0, false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plan_type": "pro",
				"rate_limit": map[string]any{
					"allowed":       !lim,
					"limit_reached": lim,
					"secondary_window": map[string]any{
						"used_percent":         used,
						"limit_window_seconds": 604800,
						"reset_at":             time.Unix(0, clock.Load()).Add(5 * 24 * time.Hour).Unix(),
					},
				},
				"rate_limit_reset_credits": map[string]any{"available_count": 1},
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	persist := newFakePersistenceKV()
	zeroDelay := time.Duration(0)
	acc := AccountRuntimeInfo{
		ID:            707,
		AuthType:      TypeOAuth,
		Status:        "rate_limited",
		AutoResetMode: "on",
		Credentials:   AccountCredentials{AccessToken: "at-707", ChatGPTAccountID: "acct-707"},
	}
	mem.Put(acc)

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		Persistence:          persist,
		DisableProactiveLoop: true,
		AutoResetDelay:       &zeroDelay,
		Clock:                func() time.Time { return time.Unix(0, clock.Load()).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	res, err := eng.ExecuteResponsesHTTP(context.Background(), acc, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"trigger"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Close()

	// Wait for single-owner auto_reset worker to finish consume + 1x /wham/usage refresh.
	deadline := time.Now().Add(3 * time.Second)
	for usageCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = eng.acctSvc.WaitAsync(context.Background())
	eng.FlushQuotaSnapshots(context.Background())

	if consumeCalls.Load() != 1 || usageCalls.Load() != 1 {
		t.Fatalf("expected consume=1 and usage=1 from single-owner auto_reset, got consume=%d usage=%d", consumeCalls.Load(), usageCalls.Load())
	}
	updatedAcc, _ := mem.GetAccount(context.Background(), 707)
	if updatedAcc.Status != "active" {
		t.Fatalf("expected ClearAutoLimitReason to transition rate_limited -> active, got %q", updatedAcc.Status)
	}
	if !persist.Has(account.KVAutoResetNamespace, "707") || !persist.Has(account.KVAutoHistoryNamespace, "707") {
		t.Fatal("expected auto_reset and auto_history records persisted in durable KV")
	}
	if !eng.ShouldShieldRateLimit429(context.Background(), 707) {
		t.Fatal("expected ShouldShieldRateLimit429=true within 15s post-done grace window")
	}

	// Follow-up QueryUsage within 5s serves cached snapshot with ZERO extra /wham/usage upstream calls!
	clock.Add(int64(3 * time.Second))
	uCached, err := eng.QueryUsage(context.Background(), *updatedAcc)
	if err != nil || uCached.Quota7dPercent == nil || *uCached.Quota7dPercent != 0.0 || usageCalls.Load() != 1 {
		t.Fatalf("expected 5s cached QueryUsage hit (usageCalls=1), got calls=%d res=%+v err=%v", usageCalls.Load(), uCached, err)
	}

	// After 5s cache TTL expires (at +6s), QueryUsage hits upstream again; after +16s shield expires.
	clock.Add(int64(3 * time.Second))
	if _, err := eng.QueryUsage(context.Background(), *updatedAcc); err != nil || usageCalls.Load() != 2 {
		t.Fatalf("expected QueryUsage after 5s TTL to hit upstream (usageCalls=2), got calls=%d err=%v", usageCalls.Load(), err)
	}
	clock.Add(int64(11 * time.Second))
	if eng.ShouldShieldRateLimit429(context.Background(), 707) {
		t.Fatal("expected ShouldShieldRateLimit429=false after 15s grace window")
	}
}

func TestDurableKVPrefixesPreloadExpirySweepAndResidency(t *testing.T) {
	now := time.Unix(1_770_700_000, 0).UTC()

	for _, tc := range []struct {
		ns, key string
		want    bool
	}{
		{"telemetry", "cli:auth:1", false},
		{"telemetry", "cli:ws:1", false},
		{"telemetry", "cli:cookies:1", true},
		{"telemetry", "thr:slot:1", true},
		{"telemetry", "tel:statsig:1", true},
		{"telemetry", bgtelemetry.KeyTelemetryDisabledCutoff, true},
		{"telemetry", "otel:shard:1:29500000:node-a", true},
		{"telemetry", "otel:node:1:node-a", true},
		{"telemetry", "resp:turn:1", true},
		{"auto_reset", "1", true},
		{"auto_history", "1", true},
		{"codex_session", "s1", false},
	} {
		if got := IsDurableKVEntry(tc.ns, tc.key); got != tc.want {
			t.Fatalf("IsDurableKVEntry(%q, %q) = %v, want %v", tc.ns, tc.key, got, tc.want)
		}
	}

	persist := newFakePersistenceKV()
	persist.records[persist.key("telemetry", "cli:expired")] = DurableKVEntry{
		Namespace: "telemetry", Key: "cli:expired", Value: []byte("old"), ExpiresAt: now.Add(-time.Second),
	}
	persist.records[persist.key("telemetry", "cli:live")] = DurableKVEntry{
		Namespace: "telemetry", Key: "cli:live", Value: []byte("ok"), ExpiresAt: now.Add(10 * time.Second),
	}

	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{ID: 1, AuthType: TypeOAuth, Status: "rate_limited"})
	mem.Put(AccountRuntimeInfo{ID: 2, AuthType: TypeDevice, Status: "cooldown"})
	mem.Put(AccountRuntimeInfo{ID: 3, AuthType: TypeOAuth, Status: "auth_expired"})

	host, err := NewLocalHost(LocalHostConfig{
		Accounts:    mem,
		Persistence: persist,
		Clock:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	if err := host.Preload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := host.KV().Get(context.Background(), "telemetry", "cli:expired"); found {
		t.Fatal("Preload must skip already-expired DurableKVEntry")
	}
	if val, found, _ := host.KV().Get(context.Background(), "telemetry", "cli:live"); !found || string(val) != "ok" {
		t.Fatalf("Preload missed live DurableKVEntry: found=%v val=%q", found, val)
	}

	// Rate-limited and cooldown accounts stay active/enabled for residency!
	summaries, _, err := host.ListAccounts(context.Background(), pluginsdk.AccountQuery{IncludeInactive: false})
	if err != nil || len(summaries) != 2 || !summaries[0].Enabled || summaries[0].Status != "active" ||
		!summaries[1].Enabled || summaries[1].Status != "active" {
		t.Fatalf("expected rate_limited and cooldown accounts to remain active/enabled, got %+v err=%v", summaries, err)
	}

	// SweepExpired evicts expired entries and deletes empty namespace maps.
	evicted := host.SweepExpired(now.Add(20 * time.Second))
	if evicted != 1 || host.kv.NamespaceCount() != 0 {
		t.Fatalf("expected SweepExpired to evict 1 key and prune empty namespace map, got evicted=%d nsCount=%d", evicted, host.kv.NamespaceCount())
	}
}

func TestAsyncCoalescedQuotaWriterAndProbeSkip(t *testing.T) {
	now := time.Unix(1_770_800_000, 0).UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.WriteHeader(http.StatusUpgradeRequired)
			return
		}
		w.Header().Set("x-codex-primary-window-minutes", "300")
		w.Header().Set("x-codex-primary-used-percent", "22.5")
		w.Header().Set("x-codex-primary-reset-at", "1770810000")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	acc := AccountRuntimeInfo{
		ID:          808,
		AuthType:    TypeOAuth,
		Status:      "active",
		Credentials: AccountCredentials{AccessToken: "at-808", ChatGPTAccountID: "acct-808"},
	}
	mem.Put(acc)

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	// 1. Probe requests (x-codex-hub-is-probe, probe-* fingerprint, RelayMeta{IsProbe: true}) MUST skip quota snapshot updates.
	for _, hdrs := range []map[string]string{
		{"x-codex-hub-is-probe": "1"},
		{"x-codex-hub-session-fp": "probe-check-123"},
	} {
		res, eErr := eng.ExecuteResponsesHTTP(context.Background(), acc, RelayMeta{}, hdrs, []byte(`{"model":"gpt-6-sol","input":"ping"}`))
		if eErr != nil {
			t.Fatal(eErr)
		}
		_ = res.Close()
	}
	probeRes, pErr := eng.ExecuteResponsesHTTP(context.Background(), acc, RelayMeta{IsProbe: true}, nil, []byte(`{"model":"gpt-6-sol","input":"ping"}`))
	if pErr != nil {
		t.Fatal(pErr)
	}
	_ = probeRes.Close()
	eng.FlushQuotaSnapshots(context.Background())
	if calls := mem.QuotaUpdateCalls(); calls != 0 {
		t.Fatalf("expected 0 quota updates from probe requests, got %d", calls)
	}

	// 2. Real native traffic (including native TestAccount + ExecuteResponsesHTTP) with identical rate-limit headers deduplicates into 1 store write!
	testRes, tErr := eng.TestAccount(context.Background(), acc, "")
	if tErr != nil || !testRes.OK {
		t.Fatalf("native TestAccount failed: res=%+v err=%v", testRes, tErr)
	}
	for range 5 {
		res, eErr := eng.ExecuteResponsesHTTP(context.Background(), acc, RelayMeta{}, nil, []byte(`{"model":"gpt-6-sol","input":"real"}`))
		if eErr != nil {
			t.Fatal(eErr)
		}
		_ = res.Close()
	}
	eng.FlushQuotaSnapshots(context.Background())
	if calls := mem.QuotaUpdateCalls(); calls != 1 {
		t.Fatalf("expected native TestAccount + 5 identical rate-limit observations to deduplicate into 1 store write, got %d", calls)
	}
}

func TestDirectLockAdapterAtomicRenewAndUsageCookieSync(t *testing.T) {
	now := time.Unix(1_770_900_000, 0).UTC()
	locker := newFakeDistributedLocker()
	host, err := NewLocalHost(LocalHostConfig{
		Locker: locker,
		Clock:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	ctx := context.Background()
	lh, ok, err := host.Locks().TryAcquire(ctx, "telemetry:owner:42", 15*time.Second)
	if err != nil || !ok || lh == nil {
		t.Fatalf("TryAcquire = (%v, %v, %v)", lh, ok, err)
	}
	if held, err := lh.Renew(ctx); err != nil || !held {
		t.Fatalf("Renew = (%v, %v)", held, err)
	}
	locker.mu.Lock()
	acqCnt, renCnt, relCnt := locker.acquireCnt, locker.renewCnt, locker.releaseCnt
	// Simulate distributed lock stolen in Valkey: next Renew must fail cleanly without a DEL+SET window!
	locker.held["telemetry:owner:42"] = "foreign-owner"
	locker.mu.Unlock()
	if acqCnt != 1 || renCnt != 1 || relCnt != 0 {
		t.Fatalf("expected atomic RenewLock (1 acquire, 1 renew, 0 release), got acquire=%d renew=%d release=%d", acqCnt, renCnt, relCnt)
	}
	if held, err := lh.Renew(ctx); err != nil || held {
		t.Fatalf("expected Renew=(false, nil) when distributed lock owner changed, got (%v, %v)", held, err)
	}

	// [A6-P2-2] Verify /wham/usage Set-Cookie headers sync into the account's simstate cookie jar.
	var lastResponsesCookie atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			w.Header().Add("Set-Cookie", "__cf_bm=usage_cookie_tok_1; Path=/; HttpOnly")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":10,"limit_window_seconds":18000,"reset_at":1770918000}}}`))
		case "/backend-api/codex/responses":
			lastResponsesCookie.Store(r.Header.Get("Cookie"))
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	acc := AccountRuntimeInfo{
		ID:          909,
		AuthType:    TypeOAuth,
		Status:      "active",
		Credentials: AccountCredentials{AccessToken: "at-909", ChatGPTAccountID: "acct-909"},
	}
	mem := NewMemoryAccountBackend()
	mem.Put(acc)
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(ctx)

	if _, err := eng.QueryUsage(ctx, acc); err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	res, err := eng.ExecuteResponsesHTTP(ctx, acc, RelayMeta{}, nil, []byte(`{"model":"gpt-5.4-codex","input":"hello"}`))
	if err != nil {
		t.Fatalf("ExecuteResponsesHTTP: %v", err)
	}
	_ = res.Close()
	gotCookie, _ := lastResponsesCookie.Load().(string)
	if !strings.Contains(gotCookie, "__cf_bm=usage_cookie_tok_1") {
		t.Fatalf("expected /wham/usage Set-Cookie to be synced and replayed on /codex/responses, got Cookie=%q", gotCookie)
	}
}

func TestDurableTelemetryCutoffPersistsAcrossLocalHostPreloadRebuild(t *testing.T) {
	if !IsDurableKVEntry(simstate.Namespace, bgtelemetry.KeyTelemetryDisabledCutoff) {
		t.Fatalf("IsDurableKVEntry(%q, %q) = false, want true", simstate.Namespace, bgtelemetry.KeyTelemetryDisabledCutoff)
	}

	ctx := context.Background()
	var clockMu sync.Mutex
	curNow := time.Now().UTC().Truncate(time.Minute)
	clockFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	type capturedReq struct {
		path string
		body string
	}
	var reqMu sync.Mutex
	var captured []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf []byte
		if r.Body != nil {
			defer r.Body.Close()
			buf, _ = io.ReadAll(r.Body)
		}
		reqMu.Lock()
		captured = append(captured, capturedReq{path: r.URL.Path, body: string(buf)})
		reqMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/wham/accounts/check"):
			_, _ = w.Write([]byte(`{"accounts":[{"id":"org_lh_1","plan_type":"plus"}]}`))
		case strings.Contains(r.URL.Path, "/codex/models"):
			w.Header().Set("ETag", `"etag-lh-1"`)
			_, _ = w.Write([]byte(`{"models":[]}`))
		case strings.Contains(r.URL.Path, "/statsig/bootstrap"):
			_, _ = w.Write([]byte(`{"statsigPayload":"{\"has_updates\":false,\"time\":1767225600000}"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	br, err := bridge.Start(ctx, bridge.Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatalf("bridge.Start: %v", err)
	}
	defer br.Close()

	const acctID int64 = 11
	tok := makeTestJWT("lh@example.com", "org_lh_1", "plus", "2027-06-01T00:00:00Z", curNow.Unix(), curNow.Add(2*time.Hour).Unix())
	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{
		ID:               acctID,
		AuthType:         TypeOAuth,
		Status:           "active",
		ChatGPTAccountID: "org_lh_1",
		PlanType:         "plus",
		Credentials:      AccountCredentials{AccessToken: tok, ChatGPTAccountID: "org_lh_1"},
	})
	persist := newFakePersistenceKV()

	// 1. Process 1: LocalHost #1 writes PendingTurn (thr:meta) + OtelMinuteShard (otel:shard) through to PersistenceKV,
	//    then toggles SetTelemetryEnabled(false) -> SetTelemetryEnabled(true) -> Shutdown & Close.
	host1, err := NewLocalHost(LocalHostConfig{
		NodeID:      "lh-node",
		Bridge:      br,
		Accounts:    mem,
		Persistence: persist,
		Clock:       clockFn,
	})
	if err != nil {
		t.Fatalf("NewLocalHost #1: %v", err)
	}
	if err := host1.Preload(ctx); err != nil {
		t.Fatalf("host1.Preload: %v", err)
	}
	ep := bgtelemetry.Endpoints{
		ChatGPT:     srv.URL,
		StatsigAPI:  srv.URL,
		StatsigOTLP: srv.URL + "/otlp/v1/metrics",
	}
	svc1 := bgtelemetry.New(bgtelemetry.Config{
		Host:      host1,
		Endpoints: ep,
		Clock:     clockFn,
		NodeID:    "lh-node",
	})

	thrID := simstate.MintUUIDv7WithMinTs(clockFn().UnixMilli())
	turn1 := simstate.MintUUIDv7WithMinTs(clockFn().UnixMilli() + 10)
	authIn := bgtelemetry.TurnAuthInput{
		AccountType:      "codex",
		AccessToken:      tok,
		ChatGPTAccountID: "org_lh_1",
		InstallationID:   "33333333-3333-4333-8333-333333333333",
		PlanType:         "plus",
		UserAgent:        "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color",
		Originator:       "codex-tui",
	}
	prep1, err := svc1.PrepareRequest(ctx, bgtelemetry.PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turn1, RootTurnID: turn1, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.1-lh-pre-cutoff"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("svc1.PrepareRequest turn1: %v", err)
	}
	ttft1, dur1 := int64(25), int64(60)
	obs1, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep1.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prep1.PoolDecision.TurnID,
		ResponseID:      "resp_lh_pre_1",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{TTFTMs: &ttft1, DurationMs: &dur1},
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []bgtelemetry.ObservedToolCall{{Kind: "command", CallID: "call_lh_pre_1", Name: "exec_command"}},
			Usage:               &simstate.UsageObservation{InputTokens: 333, OutputTokens: 111, TotalTokens: 444},
		},
	})
	svc1.OnStdoutLine(obs1)
	if err := svc1.Flush(ctx); err != nil {
		t.Fatalf("svc1.Flush: %v", err)
	}
	kMeta := simstate.KeyThreadMeta(acctID, thrID)
	kShard := bgtelemetry.KeyOtelShard(acctID, clockFn().Unix()/60, "lh-node")
	if !persist.Has(simstate.Namespace, kMeta) || !persist.Has(simstate.Namespace, kShard) {
		t.Fatalf("expected PendingTurn (%v) and OtelMinuteShard (%v) written through to PersistenceKV",
			persist.Has(simstate.Namespace, kMeta), persist.Has(simstate.Namespace, kShard))
	}

	advance(50 * time.Millisecond)
	svc1.SetTelemetryEnabled(false)
	cutoffNano := svc1.TelemetryDisabledCutoffNano()
	if !persist.Has(simstate.Namespace, bgtelemetry.KeyTelemetryDisabledCutoff) {
		t.Fatal("expected KeyTelemetryDisabledCutoff written through to PersistenceKV on SetTelemetryEnabled(false)")
	}
	advance(50 * time.Millisecond)
	svc1.SetTelemetryEnabled(true)
	_ = svc1.Shutdown(ctx)
	host1.Close()

	// 2. Process 2: Brand-new LocalHost #2 preloads ONLY from PersistenceKV (no shared in-memory LocalHost!),
	//    initializes svc2 + SetTelemetryEnabled(true), supersedes PendingTurn, and triggers owner harvest.
	advance(65 * time.Second)
	host2, err := NewLocalHost(LocalHostConfig{
		NodeID:      "lh-node",
		Bridge:      br,
		Accounts:    mem,
		Persistence: persist,
		Clock:       clockFn,
	})
	if err != nil {
		t.Fatalf("NewLocalHost #2: %v", err)
	}
	defer host2.Close()
	if err := host2.Preload(ctx); err != nil {
		t.Fatalf("host2.Preload: %v", err)
	}

	svc2 := bgtelemetry.New(bgtelemetry.Config{
		Host:      host2,
		Endpoints: ep,
		Clock:     clockFn,
		NodeID:    "lh-node",
	})
	defer func() { _ = svc2.Shutdown(context.Background()) }()
	svc2.SetTelemetryEnabled(true)
	if got := svc2.TelemetryDisabledCutoffNano(); got != cutoffNano {
		t.Fatalf("rebuilt svc2.TelemetryDisabledCutoffNano() = %d, want preloaded %d", got, cutoffNano)
	}

	reqMu.Lock()
	captured = nil
	reqMu.Unlock()

	turn2 := simstate.MintUUIDv7WithMinTs(clockFn().UnixMilli() + 10)
	prep2, err := svc2.PrepareRequest(ctx, bgtelemetry.PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turn2, RootTurnID: turn2, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-lh-post-enable"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("svc2.PrepareRequest turn2: %v", err)
	}
	if prep2.Meta.SupersededPending == nil {
		t.Fatal("expected preloaded PendingTurn to be superseded on first post-rebuild turn")
	}
	dur2 := int64(40)
	obs2, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep2.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prep2.PoolDecision.TurnID,
		ResponseID:      "resp_lh_post_2",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &dur2},
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 55, OutputTokens: 22, TotalTokens: 77},
		},
	})
	svc2.OnStdoutLine(obs2)
	if err := svc2.Flush(ctx); err != nil {
		t.Fatalf("svc2.Flush turn2: %v", err)
	}
	advance(2 * time.Minute)
	svc2.TriggerOwnerTick(ctx)

	if persist.Has(simstate.Namespace, kShard) {
		t.Fatalf("expected pre-cutoff OtelMinuteShard %s purged from PersistenceKV after owner harvest", kShard)
	}

	reqMu.Lock()
	reqs := append([]capturedReq(nil), captured...)
	reqMu.Unlock()

	var sawPostTurnAnalytics, sawPostOTLP bool
	for _, r := range reqs {
		if strings.Contains(r.path, "/analytics-events/events") {
			if strings.Contains(r.body, prep1.PoolDecision.TurnID) ||
				strings.Contains(r.body, "call_lh_pre_1") ||
				strings.Contains(r.body, "gpt-5.1-lh-pre-cutoff") {
				t.Fatalf("pre-cutoff PendingTurn leaked analytics after LocalHost Preload rebuild: %s", r.body)
			}
			if strings.Contains(r.body, prep2.PoolDecision.TurnID) {
				sawPostTurnAnalytics = true
			}
		}
		if strings.Contains(r.path, "/otlp/v1/metrics") {
			if strings.Contains(r.body, "gpt-5.1-lh-pre-cutoff") {
				t.Fatalf("pre-cutoff OTLP shard leaked metrics after LocalHost Preload rebuild: %s", r.body)
			}
			if strings.Contains(r.body, "gpt-5.3-lh-post-enable") {
				sawPostOTLP = true
			}
		}
	}
	if !sawPostTurnAnalytics {
		t.Fatal("expected post-rebuild Turn 2 analytics event after LocalHost Preload rebuild")
	}
	if !sawPostOTLP {
		t.Fatal("expected post-rebuild Turn 2 OTLP metrics after LocalHost Preload rebuild")
	}
}
