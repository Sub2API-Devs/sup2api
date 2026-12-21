package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const initBootTUIUA = "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"

type initBootFixture struct {
	t   *testing.T
	ch  *clusterHarness
	svc *Service
	ctx context.Context
	tok string
}

func newInitBootFixture(t *testing.T) *initBootFixture {
	t.Helper()
	ch := newClusterHarness(t)
	ch.onReq = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(req.GetUrl(), "/wham/accounts/check") {
			return &pluginv1.ExecutionHTTPResponse{
				Status:  200,
				Headers: map[string]string{"set-cookie": "__cf_bm=boot_bm; Path=/; Secure; HttpOnly"},
				Body:    []byte(`{"accounts":[{"id":"org_7","plan_type":"enterprise"}]}`),
			}, nil
		}
		return nil, nil
	}
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })
	return &initBootFixture{t: t, ch: ch, svc: svc, ctx: context.Background(), tok: makeJWT(1700000100, 1900000100)}
}

func (f *initBootFixture) auth() TurnAuthInput {
	return TurnAuthInput{AccessToken: f.tok, ChatGPTAccountID: "org_7", PlanType: "enterprise", UserAgent: initBootTUIUA, Originator: "codex-tui"}
}

func (f *initBootFixture) quota() {
	f.t.Helper()
	f.svc.OnQuotaAccountTouch(f.ctx, 7, f.auth(), "") // BuildQuotaRequest
	f.svc.OnQuotaAccountTouch(f.ctx, 7, f.auth(), "") // ParseQuotaResponse (2xx)
	f.settle()
}

func (f *initBootFixture) settle() {
	f.t.Helper()
	if err := f.svc.WaitAsync(f.ctx); err != nil {
		f.t.Fatalf("WaitAsync: %v", err)
	}
	f.svc.TriggerOwnerTick(f.ctx)
	_ = f.svc.WaitAsync(f.ctx)
}

func (f *initBootFixture) countPaths() map[string]int {
	got := map[string]int{}
	for _, r := range f.ch.snapshotReqs() {
		for _, p := range []string{"/wham/accounts/check", "/wham/config/bundle", "/codex/models", "/wham/settings/user", "/wham/security-setup"} {
			if strings.Contains(r.URL, p) {
				got[p]++
			}
		}
	}
	return got
}

func (f *initBootFixture) assertColdBooted() {
	f.t.Helper()
	got := f.countPaths()
	for _, want := range []string{"/wham/accounts/check", "/wham/config/bundle", "/codex/models", "/wham/settings/user", "/wham/security-setup"} {
		if got[want] == 0 {
			f.t.Fatalf("missing async cold-boot step %q (seen=%v)", want, got)
		}
	}
	raw, _ := f.svc.store.GetFresh(f.ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var st ClientState
	if json.Unmarshal(raw, &st) != nil || !st.BootCompleted || !st.ProcessStartRecorded {
		f.t.Fatalf("cold boot did not record codex.process.start: %s", raw)
	}
	cookie, _ := f.svc.CookieHeaderForAccount(f.ctx, 7, "", "https://chatgpt.com/backend-api/codex/responses")
	if !strings.Contains(cookie, "__cf_bm=boot_bm") {
		f.t.Fatalf("cold boot did not cache __cf_bm cookie: %q", cookie)
	}
}

func (f *initBootFixture) assertNoBoot() {
	f.t.Helper()
	if n := f.countPaths()["/wham/accounts/check"]; n != 0 || f.svc.owners.HasLocalOwner(7) {
		f.t.Fatalf("unarmed quota read woke the owner: accounts/check=%d owner=%v", n, f.svc.owners.HasLocalOwner(7))
	}
}

func (f *initBootFixture) assertPendingKeys(wantBoot, wantAuth bool) {
	f.t.Helper()
	_, gotBoot := f.svc.store.ReadBackendOnly(f.ctx, KeyPendingInitialBoot(7))
	_, gotAuth := f.svc.store.ReadBackendOnly(f.ctx, KeyPendingBootAuth(7))
	if gotBoot != wantBoot || gotAuth != wantAuth {
		f.t.Fatalf("pending keys: initboot=%v bootauth=%v, want %v/%v", gotBoot, gotAuth, wantBoot, wantAuth)
	}
	if _, inL1 := f.svc.store.PeekL1(KeyPendingBootAuth(7)); inL1 {
		f.t.Fatal("cli:bootauth must stay BackendOnly (never cached in L1)")
	}
}

func TestInitialBootEventBeforeQuotaColdBoots(t *testing.T) {
	f := newInitBootFixture(t)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, f.ch.clock().UnixMilli())
	f.assertPendingKeys(true, false)
	f.settle()
	f.assertNoBoot()

	f.quota()
	f.assertColdBooted()
	f.assertPendingKeys(false, false)
}

func TestInitialBootQuotaBeforeEventColdBoots(t *testing.T) {
	f := newInitBootFixture(t)
	eventAt := f.ch.clock().UnixMilli()
	f.quota()
	f.assertNoBoot()
	f.assertPendingKeys(false, true)

	f.ch.advance(300 * time.Millisecond)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, eventAt)
	f.settle()
	f.assertColdBooted()
	f.assertPendingKeys(false, false)
}

func TestInitialBootIgnoresStashOlderThanEvent(t *testing.T) {
	f := newInitBootFixture(t)
	f.quota() // pre-save credentials
	f.ch.advance(time.Minute)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, f.ch.clock().UnixMilli())
	f.settle()
	f.assertNoBoot()
	f.assertPendingKeys(true, false)
}

func TestInitialBootIdleQuotaNeverWakesOwner(t *testing.T) {
	f := newInitBootFixture(t)
	// No cli:state at all (idle > 24h): quota reads only stash, which expires unused.
	f.quota()
	f.assertNoBoot()
	f.ch.advance(TTLPendingBootAuth + time.Second)
	f.quota()
	f.assertNoBoot()

	// Just parked after 16m idle: quota reads neither wake nor stash.
	f.svc.ClearPendingInitialBoot(f.ctx, 7)
	f.svc.TouchAccountOnRequest(f.ctx, 7, f.tok, "org_7", "", "enterprise", "", initBootTUIUA, "codex-tui", false, false)
	f.settle()
	f.ch.advance(16 * time.Minute)
	f.svc.TriggerOwnerTick(f.ctx)
	if f.svc.owners.HasLocalOwner(7) {
		t.Fatal("expected owner to park after 16m idle")
	}
	before := f.countPaths()
	f.quota()
	if after := f.countPaths(); after["/wham/accounts/check"] != before["/wham/accounts/check"] || f.svc.owners.HasLocalOwner(7) {
		t.Fatalf("quota read woke a parked account: before=%v after=%v", before, after)
	}
	f.assertPendingKeys(false, false)
}

func TestInitialBootClearOnDisableOrDelete(t *testing.T) {
	f := newInitBootFixture(t)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, f.ch.clock().UnixMilli())
	f.svc.ClearPendingInitialBoot(f.ctx, 7)
	f.assertPendingKeys(false, false)
	f.quota()
	f.assertNoBoot()

	f.svc.ClearPendingInitialBoot(f.ctx, 7)
	f.assertPendingKeys(false, false)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, 0)
	f.settle()
	f.assertNoBoot()
}

func TestWakeAccountProcessColdBootsWithoutPoolState(t *testing.T) {
	f := newInitBootFixture(t)
	f.svc.ArmInitialAccountBoot(f.ctx, 7, 0)
	f.svc.WakeAccountProcess(f.ctx, 7, f.auth(), "")
	f.assertPendingKeys(false, false)
	f.settle()
	f.assertColdBooted()
	if _, ok := f.svc.store.ReadBackendOnly(f.ctx, simstate.KeyPool(7)); ok {
		t.Fatal("WakeAccountProcess must not touch the session pool")
	}
}
