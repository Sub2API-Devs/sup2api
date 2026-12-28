package account

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type shieldFakeClient struct {
	pluginv1.HostServiceClient
	quotaCalls atomic.Int32
	clearCalls atomic.Int32
}

func (c *shieldFakeClient) RefreshAccountQuota(_ context.Context, _ *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	c.quotaCalls.Add(1)
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *shieldFakeClient) SetAccountAutomaticState(_ context.Context, _ *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.clearCalls.Add(1)
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

type shieldFakeHost struct {
	pluginsdk.Host
	client *shieldFakeClient
	acc    *pluginv1.Account
}

func (f *shieldFakeHost) Client() pluginv1.HostServiceClient { return f.client }
func (f *shieldFakeHost) Account(context.Context, int64) (*pluginv1.Account, error) {
	return f.acc, nil
}

func newShieldEnv(t *testing.T, delay time.Duration) (*accountTestHarness, *shieldFakeClient) {
	t.Helper()
	h := startAccountHarness(t)
	h.svc.shieldRefreshDelay = delay
	baseHost := h.svc.host()
	sc := &shieldFakeClient{HostServiceClient: baseHost.Client()}
	fh := &shieldFakeHost{
		Host:   baseHost,
		client: sc,
		acc: &pluginv1.Account{
			Id:              42,
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_42"}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}
	h.svc.hostFn = func() pluginsdk.Host { return fh }
	return h, sc
}

func TestHubRateLimitShieldAndCreditsExhaustedAvailability(t *testing.T) {
	h, sc := newShieldEnv(t, 15*time.Millisecond)
	svc := h.svc
	ctx := context.Background()
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	nowUnix := testNow.Unix()
	t5h := nowUnix + 2*3600
	t7d := nowUnix + 5*86400

	mkCand := func(id int64, u5h float64, u7d float64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   id,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: nowUnix,
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: u5h, ResetsAtUnix: t5h},
					{Key: "7d", Utilization: u7d, ResetsAtUnix: t7d},
				},
			},
		}
	}

	// 1. Concurrent 429s carrying X-Codex-Hub-Rate-Limit-Shield: auto_reset_inflight
	// MUST return ACTION_FAILOVER with 15s cooldown (NEVER ACTION_DISABLE!) and
	// coalesce into a single background RefreshUsage + restoreAccount refresh!
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			resp, cErr := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
				Account: &pluginv1.Account{Id: 42, Type: TypeOAuth},
				Status:  http.StatusTooManyRequests,
				Headers: map[string]string{
					HeaderHubRateLimitShield:         RateLimitShieldAutoReset,
					"x-codex-primary-window-minutes": "10080",
					"x-codex-primary-used-percent":   "100",
					"x-codex-primary-reset-at":       strconv.FormatInt(t7d, 10),
				},
				BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached","resets_at":` + strconv.FormatInt(t7d, 10) + `}}`),
			}, qh)
			if cErr != nil {
				t.Errorf("ClassifyError: %v", cErr)
				return
			}
			if resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
				resp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN ||
				resp.GetCooldownUntilUnix() != nowUnix+15 ||
				resp.GetAutomaticState() != nil {
				t.Errorf("shielded 429 must fail over 15s without AutomaticState disable: %+v", resp)
			}
		})
	}
	wg.Wait()
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	if sc.quotaCalls.Load() != 1 || sc.clearCalls.Load() != 1 {
		t.Fatalf("expected single coalesced background RefreshUsage+restoreAccount, got quota=%d clear=%d", sc.quotaCalls.Load(), sc.clearCalls.Load())
	}

	// 2. CheckModelAvailability: auto_credits=false shields at 100%, auto_credits=true allows when spendable,
	// and unshielded 429 usage_limit_reached immediately marks Credits exhausted!
	resOff, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(55, 100, 70)},
	})
	if got := resOff.GetResults()[0]; got.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || got.GetReason() != "credits_disabled" || got.GetRetryAtUnix() != t5h {
		t.Fatalf("auto_credits=off shield mismatch: %+v", got)
	}

	svc.UpsertAccountSettingsJSON(55, `{"auto_credits_mode":"on"}`)
	svc.StoreCredits(ctx, 55, CreditsSnapshot{HasCredits: true, Balance: "10.00", UpdatedAt: nowUnix})
	resOn, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(55, 100, 70)},
	})
	if resOn.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("auto_credits=on with positive credits must be AVAILABLE: %+v", resOn.GetResults()[0])
	}

	// Transient 429 without usage_limit_reached does not auto-disable when auto_credits=on and credits usable.
	rTransient, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: &pluginv1.Account{Id: 55, Type: TypeOAuth, SettingsJson: `{"auto_credits_mode":"on"}`},
		Status:  http.StatusTooManyRequests,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(t5h, 10),
		},
		BodyPrefix: []byte(`{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`),
	}, qh)
	if err != nil || rTransient.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT || rTransient.GetAutomaticState() != nil {
		t.Fatalf("transient 429 with usable credits must not auto-disable: %+v err=%v", rTransient, err)
	}

	// Unshielded 429 usage_limit_reached marks Credits exhausted in memory + KV so CheckModelAvailability immediately returns credits_exhausted!
	rExhausted, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    &pluginv1.Account{Id: 55, Type: TypeOAuth, SettingsJson: `{"auto_credits_mode":"on"}`},
		Status:     http.StatusTooManyRequests,
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached","resets_at":` + strconv.FormatInt(t5h, 10) + `}}`),
	}, qh)
	if err != nil || rExhausted.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("unshielded usage_limit_reached must auto-disable: %+v err=%v", rExhausted, err)
	}
	resAfterExhaust, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(55, 100, 70)},
	})
	if got := resAfterExhaust.GetResults()[0]; got.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || got.GetReason() != "credits_exhausted" {
		t.Fatalf("expected credits_exhausted after unshielded 429 usage_limit_reached, got %+v", got)
	}

	// Credential update event clears in-memory creditsMemo as well as KV caches!
	svc.HandleAccountEvents(ctx, []AccountEvent{{
		Type:          EventAccountUpdated,
		AccountID:     55,
		ChangedFields: []string{"credentials"},
	}})
	resAfterCredSwap, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(55, 100, 70)},
	})
	if resAfterCredSwap.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("expected stale exhausted creditsMemo cleared on credential update, got %+v", resAfterCredSwap.GetResults()[0])
	}
	_ = svc.WaitAsync(ctx)
}

func TestHandleHubTestRouteAndPrivateIPSSRFHint(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_saved"

	// 0. [S4-06] Modified hub_base_url (including https -> http downgrade) refuses to reuse stored st.HubAPIKey
	// when hub_api_key is omitted or masked ("******").
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"downgrade omitted key", map[string]any{"hub_base_url": "http://hub.codex.test"}},
		{"downgrade masked key", map[string]any{"hub_base_url": "http://hub.codex.test:80", "hub_api_key": MaskedSecret}},
		{"different host omitted key", map[string]any{"hub_base_url": "10.0.0.8:18900"}},
		{"different host masked key", map[string]any{"hub_base_url": "https://evil.example.com", "hub_api_key": MaskedSecret}},
	} {
		fetchesBefore := len(h.fetches)
		r := h.Do(http.MethodPost, HubTestPath, nil, tc.body)
		if r.GetStatus() != http.StatusBadRequest || !strings.Contains(string(r.GetBody()), `"field":"hub_api_key"`) || len(h.fetches) != fetchesBefore {
			t.Fatalf("%s: expected 400 hub_api_key required with 0 outbound fetches, got %d %s (fetches %d->%d)",
				tc.name, r.GetStatus(), r.GetBody(), fetchesBefore, len(h.fetches))
		}
	}

	// Unsaved different host with explicit empty or fresh key returns actionable hub_url_not_saved hint.
	rUnsavedHost := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{
		"hub_base_url": "10.0.0.8:18900",
		"hub_api_key":  "",
	})
	if rUnsavedHost.GetStatus() != http.StatusBadRequest || !strings.Contains(string(rUnsavedHost.GetBody()), "hub_url_not_saved") {
		t.Fatalf("expected hub_url_not_saved hint, got %d %s", rUnsavedHost.GetStatus(), rUnsavedHost.GetBody())
	}

	// 1. Private-IP SSRF block returns explicit SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true hint.
	h.fetchFn = func(_ context.Context, _ *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{
			Status:         0,
			TransportError: "dial tcp: address 10.0.0.8:18900 is private, loopback or otherwise non-public and not allowed",
		}, nil
	}
	rSSRF := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{
		"hub_base_url": "https://hub.codex.test",
	})
	if rSSRF.GetStatus() != http.StatusBadRequest || !strings.Contains(string(rSSRF.GetBody()), "SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true") {
		t.Fatalf("expected SSRF private-IP hint, got %d %s", rSSRF.GetStatus(), rSSRF.GetBody())
	}

	// 2. [S4-06] Healthy /healthz + masked hub_api_key on the saved URL falls back to saved hub_api_key
	// and probes /api/v1/overview as a strictly read-only check (NEVER mutates PUT /api/v1/settings!).
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch in.GetUrl() {
		case "https://hub.codex.test/healthz":
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"status":"ok"}`)}, nil
		case "https://hub.codex.test/api/v1/overview":
			if in.GetHeaders()["Authorization"] != "Bearer cxh_adm_saved" {
				return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"error":{"code":"unauthorized"}}`)}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"total":5,"active":4}}`)}, nil
		case "https://hub.codex.test/api/v1/settings":
			t.Fatalf("/hub/test must be read-only and never call PUT /api/v1/settings")
			return nil, nil
		default:
			t.Fatalf("unexpected probe URL %s", in.GetUrl())
			return nil, nil
		}
	}
	rOK := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{
		"hub_base_url": "https://hub.codex.test",
		"hub_api_key":  MaskedSecret,
	})
	if rOK.GetStatus() != http.StatusOK {
		t.Fatalf("hub test = %d %s", rOK.GetStatus(), rOK.GetBody())
	}
	var out HubTestResponse
	mustData(t, rOK.GetBody(), &out)
	if !out.HealthOK || !out.AuthChecked || !out.AuthOK || out.NormalizedURL != "https://hub.codex.test" ||
		out.TotalAccounts == nil || *out.TotalAccounts != 5 || out.ActiveAccounts == nil || *out.ActiveAccounts != 4 {
		t.Fatalf("unexpected HubTestResponse: %+v", out)
	}

	// 3. Explicit blank hub_api_key tests /healthz only without failing auth.
	rNoKey := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{
		"hub_base_url": "https://hub.codex.test",
		"hub_api_key":  "",
	})
	var outNoKey HubTestResponse
	mustData(t, rNoKey.GetBody(), &outNoKey)
	if !outNoKey.HealthOK || outNoKey.AuthChecked || outNoKey.AuthOK {
		t.Fatalf("unexpected HubTestResponse without key: %+v", outNoKey)
	}
}
