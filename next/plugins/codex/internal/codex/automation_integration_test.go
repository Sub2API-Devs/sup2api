package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

type autoIntegrationClient struct {
	pluginv1.HostServiceClient
	consumeCalls atomic.Int32
}

func (c *autoIntegrationClient) SendAccountRequest(_ context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	if strings.HasSuffix(in.GetUrl(), acctpkg.HubResetConsumePath) {
		c.consumeCalls.Add(1)
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"outcome":"reset","windows_reset":2}}`)}, nil
	}
	return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
}

func (c *autoIntegrationClient) SendPluginRequest(_ context.Context, in *pluginv1.SendPluginRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	switch {
	case strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath) && in.GetMethod() == http.MethodGet:
		return &pluginv1.ExecutionHTTPResponse{
			Status: 200,
			Body:   []byte(`{"data":{"auto_reset_enabled":false,"auto_reset_threshold_dir":"gte","auto_reset_days":3,"auto_credits_enabled":false}}`),
		}, nil
	case strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountsSummariesPath) && in.GetMethod() == http.MethodPost:
		return &pluginv1.ExecutionHTTPResponse{
			Status: 200,
			Body: []byte(`{"data":{"by_id":{"188":{
				"account_id":188,
				"auto_reset_mode":"on",
				"auto_reset_threshold_dir":"gte",
				"auto_reset_days":3,
				"auto_credits_mode":"on"
			}}}}`),
		}, nil
	case strings.HasSuffix(in.GetUrl(), acctpkg.HubResetConsumePath):
		c.consumeCalls.Add(1)
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"outcome":"reset","windows_reset":2}}`)}, nil
	default:
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
	}
}

func (c *autoIntegrationClient) RefreshAccountQuota(_ context.Context, _ *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *autoIntegrationClient) SetAccountAutomaticState(_ context.Context, _ *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

type autoIntegrationHost struct {
	pluginsdk.Host
	client *autoIntegrationClient
	acc    *pluginv1.Account
	kv     pluginsdk.KV
}

func (h *autoIntegrationHost) Client() pluginv1.HostServiceClient { return h.client }

func (h *autoIntegrationHost) KV() pluginsdk.KV {
	if h.kv != nil {
		return h.kv
	}
	return h.Host.KV()
}

func (h *autoIntegrationHost) Account(_ context.Context, _ int64) (*pluginv1.Account, error) {
	return h.acc, nil
}

func (h *autoIntegrationHost) ListAccounts(_ context.Context, _ pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return []pluginsdk.AccountSummary{{
		ID:           h.acc.GetId(),
		Type:         h.acc.GetType(),
		Status:       "active",
		Enabled:      true,
		SettingsJSON: h.acc.GetSettingsJson(),
	}}, "", nil
}

type rpcCountingKV struct {
	pluginsdk.KV
	getCalls     atomic.Int64
	getManyCalls atomic.Int64
	setCalls     atomic.Int64
	casCalls     atomic.Int64
	mu           sync.Mutex
	getKeys      []string
}

func (k *rpcCountingKV) reset() {
	k.getCalls.Store(0)
	k.getManyCalls.Store(0)
	k.setCalls.Store(0)
	k.casCalls.Store(0)
	k.mu.Lock()
	k.getKeys = nil
	k.mu.Unlock()
}

func (k *rpcCountingKV) total() int64 {
	return k.getCalls.Load() + k.getManyCalls.Load() + k.setCalls.Load() + k.casCalls.Load()
}

func (k *rpcCountingKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	k.getCalls.Add(1)
	k.mu.Lock()
	k.getKeys = append(k.getKeys, ns+":"+key)
	k.mu.Unlock()
	return k.KV.Get(ctx, ns, key)
}

func (k *rpcCountingKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	k.getManyCalls.Add(1)
	return pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
}

func (k *rpcCountingKV) Set(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error {
	k.setCalls.Add(1)
	return k.KV.Set(ctx, ns, key, val, ttl)
}

func (k *rpcCountingKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	k.setCalls.Add(1)
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *rpcCountingKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *rpcCountingKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.casCalls.Add(1)
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

func TestQuotaAutoResetRoutesAndZeroKVBuildUpstream(t *testing.T) {
	p := mustPlugin(defaultHubURL)
	p.fixedNowUnixNano.Store(testNow.UnixNano())
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest: testManifest,
		Config:   map[string]any{"hub_base_url": defaultHubURL, "hub_api_key": defaultHubAdminKey},
	})
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })

	ctx := context.Background()
	acc := &pluginv1.Account{
		Id:              88,
		Platform:        PlatformID,
		Type:            TypeOAuth,
		CredentialsJson: `{"account_api_key":"cxh_ak_88","remote_account_id":188}`,
		SettingsJson:    `{}`,
		Properties:      &pluginv1.AccountProperties{Status: "active"},
	}

	ckv := &rpcCountingKV{KV: p.Host().KV()}
	ic := &autoIntegrationClient{HostServiceClient: p.Host().Client()}
	ih := &autoIntegrationHost{Host: p.Host(), client: ic, acc: acc, kv: ckv}
	p.acct.SetHost(ih)
	p.acct.SyncAccountPolicies(ctx)

	// 1. BuildUpstream asks the KV at most once whether the hub refused the account's proxy, and
	// remembers it: normally the selection of the account has already asked.
	execReq := &pluginv1.ExecuteRequest{
		Account: acc,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, ApiKeyId: 9, SessionFingerprint: "sess-a"},
		Body:    []byte(`{"model":"gpt-6.3-astra","input":"hello"}`),
	}
	for i, most := range []int64{1, 0} {
		ckv.reset()
		if _, err := p.BuildUpstream(ctx, execReq); err != nil {
			t.Fatalf("BuildUpstream: %v", err)
		}
		if int64(ckv.total()) > most {
			t.Fatalf("request %d: %d KV RPCs, want at most %d (keys=%v)", i, ckv.total(), most, ckv.getKeys)
		}
	}

	// 2. ParseQuotaResponse with 7d = 100% (5 days left) and Credits "19.90" updates caches WITHOUT duplicate plugin auto-reset /consume!
	reset7d := testNow.Unix() + 5*86400
	_, err := p.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{
		Account: acc,
		Status:  200,
		Body: []byte(`{
			"plan_type":"pro",
			"rate_limit":{
				"allowed":false,
				"limit_reached":true,
				"primary_window":{"used_percent":45,"limit_window_seconds":18000,"reset_at":` + strconv.FormatInt(testNow.Unix()+3600, 10) + `},
				"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":` + strconv.FormatInt(reset7d, 10) + `}
			},
			"credits":{"has_credits":true,"unlimited":false,"balance":"19.90"}
		}`),
	})
	if err != nil {
		t.Fatalf("ParseQuotaResponse: %v", err)
	}
	if ic.consumeCalls.Load() != 0 {
		t.Fatalf("thin plugin must never run duplicate background auto-reset /consume (owned solely by codex-hub), got %d", ic.consumeCalls.Load())
	}

	// 2b. Manual reset consume MUST NOT append "manual" to auto_history.
	manResp, err := h.HTTP.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodPost,
		Path:      "/reset-credits/consume",
		RoutePath: "/reset-credits/consume",
		Caller:    &pluginv1.Caller{UserId: 1},
		Body:      []byte(`{"account_ids":[88]}`),
	})
	if err != nil || manResp.GetStatus() != http.StatusOK || ic.consumeCalls.Load() != 1 {
		t.Fatalf("manual POST /reset-credits/consume = %d %s (%v) calls=%d", manResp.GetStatus(), manResp.GetBody(), err, ic.consumeCalls.Load())
	}

	// 3. CheckModelAvailability L1 cache takes 0 KV RPCs on warm hit.
	cand := &pluginv1.ModelAvailabilityCandidate{
		AccountId:   88,
		AccountType: TypeOAuth,
		Model:       "gpt-6.3-astra",
		Quota: &pluginv1.AccountQuotaSnapshot{
			UpdatedAtUnix: testNow.Unix(),
			Windows: []*pluginv1.QuotaWindow{
				{Key: "5h", Utilization: 15, ResetsAtUnix: testNow.Unix() + 3600},
				{Key: "7d", Utilization: 20, ResetsAtUnix: reset7d},
			},
		},
	}
	_, _ = p.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: testNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	})
	ckv.reset()
	if _, err := p.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: testNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	}); err != nil {
		t.Fatal(err)
	}
	if ckv.total() != 0 {
		t.Fatalf("expected 0 KV RPCs on warm CheckModelAvailability, got %d", ckv.total())
	}

	// 4. Verify GET /automation/defaults and POST /automation/summary via gRPC router.
	defHTTP, err := h.HTTP.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodGet,
		Path:      AutomationDefaultsPath,
		RoutePath: AutomationDefaultsPath,
		Caller:    &pluginv1.Caller{UserId: 1},
	})
	if err != nil || defHTTP.GetStatus() != http.StatusOK {
		t.Fatalf("GET /automation/defaults = %d %s (%v)", defHTTP.GetStatus(), defHTTP.GetBody(), err)
	}

	sumHTTP, err := h.HTTP.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodPost,
		Path:      AutomationSummaryPath,
		RoutePath: AutomationSummaryPath,
		Caller:    &pluginv1.Caller{UserId: 1},
		Body:      []byte(`{"account_ids":[88],"include_history":true}`),
	})
	if err != nil || sumHTTP.GetStatus() != http.StatusOK {
		t.Fatalf("POST /automation/summary = %d %s (%v)", sumHTTP.GetStatus(), sumHTTP.GetBody(), err)
	}
	var sumEnv struct {
		Data AutomationSummaryResponse `json:"data"`
	}
	if err := json.Unmarshal(sumHTTP.GetBody(), &sumEnv); err != nil {
		t.Fatal(err)
	}
	s88 := sumEnv.Data.Accounts["88"]
	if !s88.Policy.EffectiveAutoReset || !s88.Policy.EffectiveAutoCredits ||
		s88.Credits == nil || s88.Credits.Balance != "19.90" ||
		s88.LastEvent != nil || len(s88.History) != 0 {
		t.Fatalf("unexpected automation summary for 88 (manual reset must not pollute auto_history): %+v", s88)
	}
}
