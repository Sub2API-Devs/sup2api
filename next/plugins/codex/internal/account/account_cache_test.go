package account

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// kvSpy wraps the harness KV: it records the TTL of every write and can fail
// batch reads, keeping the batch and compare-and-swap sides of the real KV.
type kvSpy struct {
	pluginsdk.KV
	mu         sync.Mutex
	ttls       []time.Duration
	getManyErr error
}

func (k *kvSpy) record(ttl time.Duration) {
	k.mu.Lock()
	k.ttls = append(k.ttls, ttl)
	k.mu.Unlock()
}

func (k *kvSpy) Set(ctx context.Context, ns, key string, v []byte, ttl time.Duration) error {
	k.record(ttl)
	return k.KV.Set(ctx, ns, key, v, ttl)
}

func (k *kvSpy) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	if k.getManyErr != nil {
		return nil, k.getManyErr
	}
	return pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
}

func (k *kvSpy) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	for _, it := range items {
		k.record(it.TTL)
	}
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *kvSpy) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *kvSpy) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	if !req.Delete {
		k.record(req.TTL)
	}
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

// hostSpy serves Host.Account from accounts (counting reads per id) and the
// KV through kvSpy; onRead, when set, runs inside each account read.
type hostSpy struct {
	pluginsdk.Host
	kv       *kvSpy
	mu       sync.Mutex
	accounts map[int64]*pluginv1.Account
	failing  map[int64]bool
	reads    map[int64]int
	onRead   func(id int64)
}

func (h *hostSpy) KV() pluginsdk.KV { return h.kv }

func (h *hostSpy) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	h.mu.Lock()
	h.reads[id]++
	acc, fail, hook := h.accounts[id], h.failing[id], h.onRead
	h.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	switch {
	case fail:
		return nil, status.Error(codes.Unavailable, "core is busy")
	case acc == nil:
		return nil, status.Error(codes.NotFound, "account not found")
	}
	return acc, nil
}

func (h *hostSpy) readsOf(id int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[id]
}

func (h *hostSpy) addAccount(id int64, creds string) {
	acc := testAccount(TypeOAuth, creds)
	acc.Id = id
	h.mu.Lock()
	h.accounts[id] = acc
	h.mu.Unlock()
}

func spyHost(t *testing.T, h *accountTestHarness) *hostSpy {
	t.Helper()
	inner := h.svc.host()
	spy := &hostSpy{Host: inner, kv: &kvSpy{KV: inner.KV()}, accounts: map[int64]*pluginv1.Account{}, failing: map[int64]bool{}, reads: map[int64]int{}}
	h.svc.hostFn = func() pluginsdk.Host { return spy }
	return spy
}

func subCreds(plan string) string {
	return `{"access_token":"at","id_token":"` + subIDToken(plan, untilUTC) + `"}`
}

func subSummary(t *testing.T, h *accountTestHarness, ids ...int64) (int32, map[string]Subscription) {
	t.Helper()
	r := h.Do(http.MethodPost, "/subscription/summary", nil, map[string]any{"account_ids": ids})
	var out SubscriptionSummaryResponse
	if r.GetStatus() == http.StatusOK {
		mustData(t, r.GetBody(), &out)
	}
	return r.GetStatus(), out.Accounts
}

func TestSummaryRoutesAnswer503WhenKVReadFails(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	spy.kv.getManyErr = status.Error(codes.Unavailable, "redis is down")
	for _, path := range []string{"/subscription/summary", "/reset-credits/summary"} {
		r := h.Do(http.MethodPost, path, nil, map[string]any{"account_ids": []int64{7}})
		if r.GetStatus() != http.StatusServiceUnavailable {
			t.Errorf("%s with an unreadable KV = %d %s, want 503", path, r.GetStatus(), r.GetBody())
		}
	}
	if spy.readsOf(7) != 0 {
		t.Error("an unreadable KV must not fall back to reading the credentials")
	}
}

func TestFailedUsageQueryKeepsCachedPlan(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	ctx := context.Background()
	h.svc.StoreSubscription(ctx, 7, Subscription{Plan: "free", ActiveUntil: untilUTC})
	acc := testAccount(TypeOAuth, subCreds("pro"))
	acc.Id = 7
	for _, st := range []int32{http.StatusUnauthorized, http.StatusInternalServerError, 0} {
		if _, err := h.svc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: acc, Status: st, Body: []byte(`{"plan_type":"pro"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if st, got := subSummary(t, h, 7); st != http.StatusOK || got["7"].Plan != "free" {
		t.Fatalf("after failed usage queries = %d %+v, want the cached free plan", st, got)
	}
}

func TestCacheWritesNeverExpire(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	ctx := context.Background()
	h.svc.StoreSubscription(ctx, 7, Subscription{Plan: "plus"})
	h.svc.StoreResetCount(ctx, 7, 2)
	acc := testAccount(TypeOAuth, subCreds("plus"))
	acc.Id = 8
	if _, err := h.svc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: acc, Status: 200,
		Body: []byte(`{"plan_type":"pro","rate_limit_reset_credits":{"available_count":1}}`)}); err != nil {
		t.Fatal(err)
	}
	spy.addAccount(9, subCreds("team"))
	subSummary(t, h, 9)
	spy.kv.mu.Lock()
	defer spy.kv.mu.Unlock()
	if len(spy.kv.ttls) < 5 {
		t.Fatalf("writes = %v, want at least five", spy.kv.ttls)
	}
	for _, ttl := range spy.kv.ttls {
		if ttl != 0 {
			t.Fatalf("write TTLs = %v, want all 0 (no expiry)", spy.kv.ttls)
		}
	}
}

func TestSubscriptionBackfillReadsCredentialsOnce(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	spy.addAccount(7, subCreds("plus"))
	spy.addAccount(8, `{"access_token":"at"}`) // no plan anywhere
	for range 2 {
		st, got := subSummary(t, h, 7, 8)
		if st != http.StatusOK || got["7"].Plan != "plus" || got["7"].ActiveUntil != untilUTC {
			t.Fatalf("summary = %d %+v, want the plan read from the credentials", st, got)
		}
		if _, ok := got["8"]; ok {
			t.Fatalf("an account without plan data must stay out of the answer: %+v", got)
		}
	}
	if spy.readsOf(7) != 1 || spy.readsOf(8) != 1 {
		t.Fatalf("credential reads = %v, want one per account", spy.reads)
	}
	if len(h.fetches) != 0 {
		t.Fatal("a backfill must not reach the upstream")
	}
}

func TestSubscriptionBackfillFailureIsPerAccount(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	spy.addAccount(7, subCreds("plus"))
	spy.addAccount(10, subCreds("pro"))
	spy.failing[10] = true
	st, got := subSummary(t, h, 7, 10)
	if st != http.StatusOK || got["7"].Plan != "plus" {
		t.Fatalf("summary = %d %+v, want account 7 despite account 10 failing", st, got)
	}
	if _, ok := got["10"]; ok {
		t.Fatalf("a failed backfill must stay out of the answer: %+v", got)
	}
	spy.mu.Lock()
	spy.failing[10] = false
	spy.mu.Unlock()
	if _, got := subSummary(t, h, 7, 10); got["10"].Plan != "pro" || spy.readsOf(10) != 2 || spy.readsOf(7) != 1 {
		t.Fatalf("retry = %+v reads %v, want account 10 read again and filled", got, spy.reads)
	}
}

func TestSubscriptionBackfillKeepsConcurrentRefresh(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	ctx := context.Background()
	spy.addAccount(7, subCreds("plus"))
	// A token refresh lands while the backfill reads the old credentials.
	spy.onRead = func(id int64) {
		h.svc.StoreSubscription(ctx, id, Subscription{Plan: "pro", ActiveUntil: "2027-01-02T00:00:00Z"})
	}
	if st, got := subSummary(t, h, 7); st != http.StatusOK || got["7"].Plan != "pro" {
		t.Fatalf("answer = %d %+v, want the refreshed pro plan", st, got)
	}
	spy.onRead = nil
	if _, got := subSummary(t, h, 7); got["7"].Plan != "pro" || got["7"].ActiveUntil != "2027-01-02T00:00:00Z" {
		t.Fatalf("cached = %+v, the backfill must not overwrite the refresh", got)
	}
}

func TestSubscriptionBackfillCoalescesConcurrentReads(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	spy.addAccount(7, subCreds("plus"))
	release := make(chan struct{})
	var once sync.Once
	entered := make(chan struct{})
	spy.onRead = func(int64) {
		once.Do(func() { close(entered) })
		<-release
	}
	var wg sync.WaitGroup
	results := make([]string, 3)
	for i := range results {
		wg.Go(func() {
			_, got := subSummary(t, h, 7)
			results[i] = got["7"].Plan
		})
	}
	select {
	case <-entered:
		time.Sleep(50 * time.Millisecond) // let the other requests join the flight
	case <-time.After(5 * time.Second):
		t.Error("no request read the credentials")
	}
	close(release)
	wg.Wait()
	if spy.readsOf(7) != 1 || slices.ContainsFunc(results, func(p string) bool { return p != "plus" }) {
		t.Fatalf("reads = %d, answers = %v; want one read shared by every request", spy.readsOf(7), results)
	}
}

func TestResetCountIsNeverBackfilled(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	spy.addAccount(7, subCreds("plus"))
	r := h.Do(http.MethodPost, "/reset-credits/summary", nil, map[string]any{"account_ids": []int64{7}})
	var out ResetSummaryResponse
	mustData(t, r.GetBody(), &out)
	if r.GetStatus() != http.StatusOK || len(out.Accounts) != 0 || spy.readsOf(7) != 0 || len(h.fetches) != 0 {
		t.Fatalf("reset summary = %d %+v reads %d fetches %d", r.GetStatus(), out, spy.readsOf(7), len(h.fetches))
	}
}

func TestUndecodableEntryCountsAsMissing(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	ctx := context.Background()
	if err := spy.kv.KV.Set(ctx, KVSubscriptionNamespace, "7", []byte(`"garbage"`), 0); err != nil {
		t.Fatal(err)
	}
	spy.addAccount(7, subCreds("plus"))
	if st, got := subSummary(t, h, 7); st != http.StatusOK || got["7"].Plan != "plus" {
		t.Fatalf("summary = %d %+v, want the undecodable entry replaced by a backfill", st, got)
	}
	if _, got := subSummary(t, h, 7); got["7"].Plan != "plus" || spy.readsOf(7) != 1 {
		t.Fatalf("second summary = %+v reads %d", got, spy.readsOf(7))
	}
}

func TestLegacyEntriesBecomePermanentOnce(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	ctx := context.Background()
	// Values written by codex 0.8.4–0.8.6, with their 30-day and 7-day TTLs.
	if err := spy.kv.KV.Set(ctx, KVSubscriptionNamespace, "7", []byte(`{"plan":"plus","updated_at":1}`), 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := spy.kv.KV.Set(ctx, KVResetCountNamespace, "7", []byte(`{"available_count":3,"updated_at":1}`), 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, got := subSummary(t, h, 7); got["7"].Plan != "plus" {
			t.Fatalf("legacy subscription = %+v", got)
		}
		r := h.Do(http.MethodPost, "/reset-credits/summary", nil, map[string]any{"account_ids": []int64{7}})
		var out ResetSummaryResponse
		mustData(t, r.GetBody(), &out)
		if out.Accounts["7"].AvailableCount != 3 {
			t.Fatalf("legacy reset count = %+v", out)
		}
	}
	spy.kv.mu.Lock()
	defer spy.kv.mu.Unlock()
	if !slices.Equal(spy.kv.ttls, []time.Duration{0, 0}) || spy.readsOf(7) != 0 {
		t.Fatalf("renewals = %v reads %d, want one TTL-0 rewrite per legacy entry and no credential read", spy.kv.ttls, spy.readsOf(7))
	}
}
