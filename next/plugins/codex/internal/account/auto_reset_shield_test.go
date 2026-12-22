package account

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type autoResetTestEnv struct {
	h              *accountTestHarness
	client         *fakeAutoClient
	consumeStatus  atomic.Int32
	consumeBody    atomic.Value
	consumeCalls   atomic.Int32
	lastRedeemID   atomic.Value
	sessionRotated atomic.Int32
}

type autoResetFakeHost struct {
	pluginsdk.Host
	kv     pluginsdk.KV
	client pluginv1.HostServiceClient
	acc    *pluginv1.Account
}

func (f *autoResetFakeHost) KV() pluginsdk.KV                   { return f.kv }
func (f *autoResetFakeHost) Client() pluginv1.HostServiceClient { return f.client }
func (f *autoResetFakeHost) Account(context.Context, int64) (*pluginv1.Account, error) {
	return f.acc, nil
}

type fakeAutoClient struct {
	pluginv1.HostServiceClient
	env          *autoResetTestEnv
	consumeDelay time.Duration
	clearCalls   atomic.Int32
	quotaCalls   atomic.Int32
}

func (c *fakeAutoClient) SendAccountRequest(ctx context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	if c.consumeDelay > 0 {
		select {
		case <-time.After(c.consumeDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c.env.consumeCalls.Add(1)
	rid := gjson.GetBytes(in.GetBody(), "redeem_request_id").String()
	c.env.lastRedeemID.Store(rid)
	st := c.env.consumeStatus.Load()
	body, _ := c.env.consumeBody.Load().(string)
	return &pluginv1.ExecutionHTTPResponse{Status: st, Body: []byte(body)}, nil
}

func (c *fakeAutoClient) RefreshAccountQuota(_ context.Context, _ *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	c.quotaCalls.Add(1)
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *fakeAutoClient) SetAccountAutomaticState(_ context.Context, _ *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.clearCalls.Add(1)
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

func newAutoResetEnv(t *testing.T, settings *persona.Settings) *autoResetTestEnv {
	t.Helper()
	h := startAccountHarness(t, DefaultEndpoints, nil)
	env := &autoResetTestEnv{h: h}
	env.consumeStatus.Store(200)
	env.consumeBody.Store(`{"code":"reset","windows_reset":2}`)

	h.svc.settingsFn = func() *persona.Settings { return settings }
	h.svc.onSessionReset = func(_ context.Context, _ int64) {
		env.sessionRotated.Add(1)
	}

	baseHost := h.svc.host()
	rc := &fakeAutoClient{
		HostServiceClient: baseHost.Client(),
		env:               env,
	}
	env.client = rc
	fh := &autoResetFakeHost{
		Host:   baseHost,
		kv:     baseHost.KV(),
		client: rc,
		acc: &pluginv1.Account{
			Id:              42,
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-42","chatgpt_account_id":"acct-42"}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}
	h.svc.hostFn = func() pluginsdk.Host { return fh }
	return env
}

// falseNegativeCASKV simulates a network timeout after the KV server already applied CompareAndSwap.
type falseNegativeCASKV struct {
	pluginsdk.KV
	failOnce atomic.Bool
}

func (k *falseNegativeCASKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	res, err := pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
	if ns == KVAutoResetNamespace && k.failOnce.CompareAndSwap(true, false) {
		return pluginsdk.KVCASResult{}, errors.New("simulated RPC deadline exceeded after server swap")
	}
	return res, err
}

func TestCheckModelAvailabilityCreditsShieldAndInflight(t *testing.T) {
	st := persona.DefaultSettings()
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	nowUnix := testNow.Unix()
	t5h := nowUnix + 2*3600
	t7d := nowUnix + 5*86400

	mkCand := func(id int64, u5h float64, r5h int64, u7d float64, r7d int64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   id,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: nowUnix,
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: u5h, ResetsAtUnix: r5h},
					{Key: "7d", Utilization: u7d, ResetsAtUnix: r7d},
				},
			},
		}
	}

	// 1. Healthy candidate -> AVAILABLE.
	res, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 45, t5h, 70, t7d)},
	})
	if err != nil || res.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("healthy candidate should be AVAILABLE: %+v %v", res, err)
	}

	// 2. auto_credits=false, only 5h full -> UNAVAILABLE with RetryAtUnix = t5h.
	res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 100, t5h, 70, t7d)},
	})
	got := res.GetResults()[0]
	if got.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || got.GetReason() != "credits_disabled" || got.GetRetryAtUnix() != t5h {
		t.Fatalf("5h full shield mismatch: %+v", got)
	}

	// 3. auto_credits=false, both 5h and 7d full (auto_reset=false) -> RetryAtUnix = max(t5h, t7d) = t7d, history deduped!
	for range 6 {
		res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix:    nowUnix,
			Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(43, 100, t5h, 100, t7d)},
		})
		g := res.GetResults()[0]
		if g.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || g.GetReason() != "credits_disabled" || g.GetRetryAtUnix() != t7d {
			t.Fatalf("both full shield mismatch: %+v", g)
		}
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	hMap, err := svc.LoadAutoHistories(ctx, []int64{43})
	if err != nil || len(hMap["43"]) != 1 || hMap["43"][0].Kind != HistoryKindCreditsShielded {
		t.Fatalf("expected 1 deduped credits_shielded history entry, got %+v (err=%v)", hMap["43"], err)
	}

	// 4. Enable auto_credits on account 43 -> AVAILABLE + 1 deduped credits_active entry!
	svc.UpsertAccountSettingsJSON(43, `{"auto_credits_mode":"on"}`)
	for range 6 {
		res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix:    nowUnix,
			Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(43, 100, t5h, 100, t7d)},
		})
		if res.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
			t.Fatalf("auto_credits=on should be AVAILABLE: %+v", res.GetResults()[0])
		}
	}
	_ = svc.WaitAsync(ctx)
	hMap, _ = svc.LoadAutoHistories(ctx, []int64{43})
	if len(hMap["43"]) != 2 || hMap["43"][0].Kind != HistoryKindCreditsActive {
		t.Fatalf("expected credits_active prepended once, got %+v", hMap["43"])
	}

	// 5. Multi-candidate inflight diverts seamlessly with RetryAtUnix = now + 5.
	st.AutoResetEnabled = true
	env.client.consumeDelay = 120 * time.Millisecond
	if state := svc.MaybeTriggerAutoReset(ctx, 42, t7d); state != autoResetStateInflight {
		t.Fatalf("expected inflight, got %q", state)
	}
	multiRes, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{
			mkCand(42, 100, t5h, 100, t7d),
			mkCand(44, 10, t5h, 20, t7d),
		},
	})
	if multiRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		multiRes.GetResults()[0].GetReason() != "auto_reset_inflight" ||
		multiRes.GetResults()[0].GetRetryAtUnix() != nowUnix+5 ||
		multiRes.GetResults()[1].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("multi-candidate inflight diversion mismatch: %+v", multiRes.GetResults())
	}

	// 6. Single-candidate (e.g. wsSession.reuse) waits <= 500ms for inflight completion and bypasses stale pre-reset snapshot!
	singleRes, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 100, t5h, 100, t7d)},
	})
	if singleRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("single-candidate after fast reset completion should be AVAILABLE (stale snapshot bypassed): %+v", singleRes.GetResults()[0])
	}
	_ = svc.WaitAsync(ctx)
	env.client.consumeDelay = 0

	// 7. Single-candidate remote inflight exceeding 500ms returns UNAVAILABLE (RetryAtUnix = now + 3).
	remoteRec, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    t7d,
		State:           autoResetStateInflight,
		AttemptID:       "remote-attempt",
		RedeemRequestID: "remote-redeem",
		LeaseUntil:      nowUnix + 60,
		UpdatedAt:       nowUnix,
	})
	_ = svc.host().KV().Set(ctx, KVAutoResetNamespace, "99", remoteRec, 0)
	shortCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	timeoutRes, _ := svc.CheckModelAvailability(shortCtx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(99, 100, t5h, 100, t7d)},
	})
	if timeoutRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		timeoutRes.GetResults()[0].GetRetryAtUnix() != nowUnix+3 {
		t.Fatalf("single-candidate remote inflight timeout mismatch: %+v", timeoutRes.GetResults()[0])
	}
}

func TestAutoResetCASDedupTakeoverFalseNegativeLockAndOutcomes(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoResetThresholdDir = "gte"
	st.AutoResetDays = 3
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	nowUnix := testNow.Unix()

	// 1. 5h=100% with 7d=85% NEVER triggers auto-reset; 7d remaining < 3 days with "gte 3" does not trigger.
	svc.ObserveRateLimits(42, ObservedRateLimits{
		PrimaryWindowMinutes:   ptrInt64(300),
		PrimaryUsedPercent:     ptrFloat(100),
		PrimaryResetAt:         ptrInt64(nowUnix + 3600),
		SecondaryWindowMinutes: ptrInt64(10080),
		SecondaryUsedPercent:   ptrFloat(85),
		SecondaryResetAt:       ptrInt64(nowUnix + 5*86400),
	})
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 0 {
		t.Fatalf("5h full with 7d<100 must never consume a reset card, calls=%d", env.consumeCalls.Load())
	}
	if got := svc.MaybeTriggerAutoReset(ctx, 42, nowUnix+2*86400); got != "" || env.consumeCalls.Load() != 0 {
		t.Fatalf("remDays=2 with gte 3 must not trigger: state=%q calls=%d", got, env.consumeCalls.Load())
	}

	// 2. Two-node concurrent CAS deduplication with +-120s cycle jitter -> only 1 upstream /consume!
	zero := time.Duration(0)
	peerSvc := NewService(ServiceConfig{
		Endpoints:        DefaultEndpoints,
		Host:             svc.hostFn,
		Settings:         svc.settingsFn,
		Now:              svc.nowFn,
		UsageRetryDelays: []time.Duration{0},
		AutoResetDelay:   &zero,
	})
	defer peerSvc.Shutdown(ctx)

	svc.StoreResetCount(ctx, 42, 3)
	cycle1 := nowUnix + 5*86400
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		targetSvc := svc
		if i%2 == 1 {
			targetSvc = peerSvc
		}
		jitter := int64((i%5 - 2) * 40) // -80s .. +80s within +-120s
		go func(sv *Service, rUnix int64) {
			defer wg.Done()
			sv.MaybeTriggerAutoReset(ctx, 42, rUnix)
		}(targetSvc, cycle1+jitter)
	}
	wg.Wait()
	_ = svc.WaitAsync(ctx)
	_ = peerSvc.WaitAsync(ctx)

	if env.consumeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 /consume across concurrent multi-node jittered triggers, got %d", env.consumeCalls.Load())
	}
	if env.sessionRotated.Load() != 1 {
		t.Fatalf("expected OnSessionReset called once, got %d", env.sessionRotated.Load())
	}
	if counts, _ := svc.LoadResetCounts(ctx, []int64{42}); len(counts) != 0 {
		t.Fatalf("expected reset_count cache evicted after reset_ok, got %+v", counts)
	}
	hist, _ := svc.LoadAutoHistories(ctx, []int64{42})
	if len(hist["42"]) != 1 || hist["42"][0].Kind != HistoryKindResetOK || hist["42"][0].WindowsReset != 2 {
		t.Fatalf("expected reset_ok history entry, got %+v", hist["42"])
	}

	// 3. Crash lease takeover reuses the exact same RedeemRequestID!
	cycle2 := nowUnix + 6*86400
	expiredClaim, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    cycle2,
		State:           autoResetStateInflight,
		AttemptID:       "crashed-node-attempt",
		RedeemRequestID: "fixed-idempotent-redeem-id",
		LeaseUntil:      nowUnix - 10,
		UpdatedAt:       nowUnix - 105,
	})
	_ = svc.host().KV().Set(ctx, KVAutoResetNamespace, "42", expiredClaim, 0)
	svc.resetMu.Lock()
	delete(svc.resetStates, 42)
	svc.resetMu.Unlock()

	svc.MaybeTriggerAutoReset(ctx, 42, cycle2)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 2 || env.lastRedeemID.Load() != "fixed-idempotent-redeem-id" {
		t.Fatalf("crash takeover failed to reuse RedeemRequestID: calls=%d lastRedeemID=%v", env.consumeCalls.Load(), env.lastRedeemID.Load())
	}

	// 4. CAS network timeout false-negative read-back verification.
	fnKV := &falseNegativeCASKV{KV: svc.host().KV()}
	fnKV.failOnce.Store(true)
	origHost := svc.host()
	svc.hostFn = func() pluginsdk.Host {
		return &autoResetFakeHost{
			Host:   origHost,
			kv:     fnKV,
			client: env.client,
			acc:    &pluginv1.Account{Id: 42, Platform: "openai", Type: TypeOAuth, CredentialsJson: `{"access_token":"at-42"}`, Properties: &pluginv1.AccountProperties{Status: "active"}},
		}
	}
	cycle3 := nowUnix + 4*86400
	if stClaim := svc.MaybeTriggerAutoReset(ctx, 42, cycle3); stClaim != autoResetStateInflight {
		t.Fatalf("expected false-negative CAS read-back to recover inflight claim, got %q", stClaim)
	}
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 3 {
		t.Fatalf("expected worker to run after false-negative CAS recovery, calls=%d", env.consumeCalls.Load())
	}
	svc.hostFn = func() pluginsdk.Host { return origHost }

	// 5. Mutual exclusion with manual reset lock (codex-reset:<id>).
	manualLock, ok, err := svc.host().Locks().TryAcquire(ctx, ResetLockName(42), resetLockTTL)
	if err != nil || !ok {
		t.Fatalf("acquire manual lock: ok=%v err=%v", ok, err)
	}
	cycle4 := nowUnix + int64(3.5*86400)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4)
	_ = svc.WaitAsync(ctx)
	_ = manualLock.Release(ctx)
	if env.consumeCalls.Load() != 3 {
		t.Fatalf("auto-reset must not call /consume while manual lock is held, calls=%d", env.consumeCalls.Load())
	}
	if _, stillClaimed := svc.loadAutoResetState(ctx, 42); stillClaimed {
		t.Fatalf("expected yielded auto-reset to release inflight KV claim")
	}

	// 6. Outcome "no_credit" sets reset_count to 0 and skips repeat attempts in same cycle.
	env.consumeBody.Store(`{"code":"no_credit","windows_reset":0}`)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4)
	_ = svc.WaitAsync(ctx)
	if counts, _ := svc.LoadResetCounts(ctx, []int64{42}); counts["42"].AvailableCount != 0 {
		t.Fatalf("expected reset_count=0 after no_credit, got %+v", counts)
	}
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4+30)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 4 {
		t.Fatalf("expected no_credit cycle not to retry /consume, calls=%d", env.consumeCalls.Load())
	}

	// 7. Outcome "nothing_to_reset" & "lte" direction + upstream 502 "failed" 30s backoff.
	svc.UpsertAccountSettingsJSON(42, `{"auto_reset_mode":"on","auto_reset_threshold_dir":"lte","auto_reset_days":2}`)
	env.consumeBody.Store(`{"code":"nothing_to_reset","windows_reset":0}`)
	cycle5 := nowUnix + int64(1.5*86400)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle5)
	_ = svc.WaitAsync(ctx)
	hist, _ = svc.LoadAutoHistories(ctx, []int64{42})
	if hist["42"][0].Kind != HistoryKindResetNothing {
		t.Fatalf("expected reset_nothing, got %+v", hist["42"][0])
	}

	env.consumeStatus.Store(502)
	env.consumeBody.Store(`{"error":{"message":"bad gateway"}}`)
	cycle6 := nowUnix + 86400
	svc.MaybeTriggerAutoReset(ctx, 42, cycle6)
	_ = svc.WaitAsync(ctx)
	callsAfterFail := env.consumeCalls.Load()
	// Within 30s backoff: must not storm-retry.
	svc.MaybeTriggerAutoReset(ctx, 42, cycle6)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != callsAfterFail {
		t.Fatalf("expected 30s backoff after reset_failed, calls=%d -> %d", callsAfterFail, env.consumeCalls.Load())
	}
}

func TestClassifyErrorAntiDisableProtections(t *testing.T) {
	st := persona.DefaultSettings()
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	nowUnix := testNow.Unix()

	// 1. Protection A1: transient RPM 429 during Credits usage must NOT trigger UsedUpUntil ACTION_DISABLE.
	accCredits := &pluginv1.Account{
		Id:           51,
		Type:         TypeOAuth,
		SettingsJson: `{"auto_credits_mode":"on"}`,
	}
	fullAndCreditsHeaders := map[string]string{
		"x-codex-primary-window-minutes": "300",
		"x-codex-primary-used-percent":   "100",
		"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
		"x-codex-credits-has-credits":    "true",
		"x-codex-credits-balance":        "9.25",
	}
	rTransient, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    accCredits,
		Status:     429,
		Headers:    fullAndCreditsHeaders,
		BodyPrefix: []byte(`{"error":{"message":"Too many requests","code":"rate_limit_exceeded"}}`),
	}, qh)
	if err != nil {
		t.Fatal(err)
	}
	if rTransient.GetAutomaticState() != nil {
		t.Fatalf("transient 429 with active Credits must NOT disable account: %+v", rTransient)
	}

	// Cached KV Credits without credits headers on 429 also shields against UsedUpUntil false disable.
	svc.StoreCredits(ctx, 51, CreditsSnapshot{HasCredits: true, Balance: "5.00", UpdatedAt: nowUnix})
	rCachedCredits, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
		},
		BodyPrefix: []byte(`{"error":{"message":"slow down"}}`),
	}, qh)
	if rCachedCredits.GetAutomaticState() != nil {
		t.Fatalf("transient 429 with cached Credits must NOT disable account: %+v", rCachedCredits)
	}

	// Explicit zero balance on 429 headers DOES fall through to UsedUpUntil disable.
	rZeroBal, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-credits-has-credits":    "true",
			"x-codex-credits-balance":        "0.00",
		},
		BodyPrefix: []byte(`{"error":{"message":"slow down"}}`),
	}, qh)
	if rZeroBal.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("zero credits balance 429 should disable until reset: %+v", rZeroBal)
	}

	// 2. Protection A2: spend_limit_reached / credit_balance_exhausted unlocks at earliest free quota recovery (now+2h, NOT 24h or 20d!).
	recoverAt := nowUnix + 2*3600
	rSpend, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes":   "300",
			"x-codex-primary-used-percent":     "100",
			"x-codex-primary-reset-at":         strconv.FormatInt(recoverAt, 10),
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "40",
			"x-codex-secondary-reset-at":       strconv.FormatInt(nowUnix+5*86400, 10),
		},
		BodyPrefix: []byte(`{"error":{"code":"credit_balance_exhausted","resets_at":` + strconv.FormatInt(nowUnix+20*86400, 10) + `}}`),
	}, qh)
	if rSpend.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		rSpend.GetAutomaticState().GetUntilUnix() != recoverAt {
		t.Fatalf("credit_balance_exhausted should unlock at free window recovery %d, got %+v", recoverAt, rSpend.GetAutomaticState())
	}

	// 3. Protection B: auto_reset eligible 429 returns FAILOVER + 15s Cooldown + AutomaticState == nil, and falls back to DISABLE if no_credit.
	reset7d := nowUnix + 5*86400
	accAutoReset := &pluginv1.Account{
		Id:           42,
		Type:         TypeOAuth,
		SettingsJson: `{"auto_reset_mode":"on","auto_reset_threshold_dir":"gte","auto_reset_days":3}`,
	}
	env.consumeBody.Store(`{"code":"no_credit","windows_reset":0}`)
	rAuto, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accAutoReset,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes":   "300",
			"x-codex-primary-used-percent":     "30",
			"x-codex-primary-reset-at":         strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(reset7d, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached","message":"Weekly limit reached"}}`),
	}, qh)
	if err != nil {
		t.Fatal(err)
	}
	if rAuto.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		rAuto.GetCooldownUntilUnix() != nowUnix+15 ||
		rAuto.GetAutomaticState() != nil {
		t.Fatalf("auto-reset 429 must return FAILOVER + 15s cooldown + nil AutomaticState, got %+v", rAuto)
	}
	_ = svc.WaitAsync(ctx)

	// Now that background worker saw "no_credit" for reset7d, a subsequent 429 falls back to ACTION_DISABLE!
	rFallback, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accAutoReset,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(reset7d, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	if rFallback.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		rFallback.GetAutomaticState().GetUntilUnix() != reset7d {
		t.Fatalf("expected fallback ACTION_DISABLE after no_credit, got %+v", rFallback.GetAutomaticState())
	}
}

func ptrInt64(v int64) *int64     { return &v }
func ptrFloat(v float64) *float64 { return &v }
