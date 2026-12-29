package account

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

var (
	testNow = time.Unix(1_800_000_000, 0)

	testManifest = func() []byte {
		b, err := os.ReadFile("../../manifest.json")
		if err != nil {
			panic(err)
		}
		return b
	}()
)

type harnessPlugin struct {
	*pluginsdk.Router
	svc *Service
}

func (p *harnessPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.svc.SetHost(h)
	return nil
}

func (p *harnessPlugin) ValidateCredentials(ctx context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return p.svc.ValidateAndPushCredentials(ctx, in), nil
}

func (p *harnessPlugin) BuildTestRequest(_ context.Context, _ *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	return &pluginv1.BuildTestRequestResponse{}, nil
}

func (p *harnessPlugin) BuildUpstream(_ context.Context, _ *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	return &pluginv1.UpstreamRequest{}, nil
}

func (p *harnessPlugin) ClassifyError(_ context.Context, _ *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return &pluginv1.ClassifyErrorResponse{}, nil
}

// Account events as the core sends them.
type AccountEvent = subhubclient.AccountEvent

const (
	EventAccountCreated = subhubclient.EventAccountCreated
	EventAccountUpdated = subhubclient.EventAccountUpdated
	EventAccountDeleted = subhubclient.EventAccountDeleted
)

// handleEvents delivers events one batch at a time and fails the test when one is not done.
func (h *accountTestHarness) handleEvents(events ...AccountEvent) {
	h.t.Helper()
	raw := make([]*pluginv1.Event, len(events))
	for i, e := range events {
		payload, _ := json.Marshal(map[string]any{"plugin_key": "codex", "account_id": e.AccountID, "changed_fields": e.ChangedFields})
		raw[i] = &pluginv1.Event{Id: int64(i + 1), Type: e.Type, PayloadJson: string(payload)}
	}
	if _, err := h.svc.ProcessRawEvents(context.Background(), raw); err != nil {
		h.t.Fatalf("ProcessRawEvents: %v", err)
	}
}

// ClassifyError classifies in without an account's automation state.
func ClassifyError(in *pluginv1.ClassifyErrorRequest, quotaHeaders []manifest.QuotaHeader, now time.Time) (*pluginv1.ClassifyErrorResponse, error) {
	svc := NewService(ServiceConfig{Now: func() time.Time { return now }, QuotaHeaders: quotaHeaders})
	return svc.ClassifyError(context.Background(), in)
}

func testQuotaHeaders() []manifest.QuotaHeader {
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		panic(err)
	}
	return qh
}

type accountTestHarness struct {
	mu       sync.Mutex // of fetches
	t        *testing.T
	svc      *Service
	sdk      *pluginsdktest.Harness
	now      time.Time
	settings *persona.Settings
	fetches  []*pluginv1.ExecutionHTTPRequest
	fetchFn  func(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error)
}

func startAccountHarness(t *testing.T) *accountTestHarness {
	t.Helper()
	st := persona.DefaultSettings()
	st.HubBaseURL = "https://hub.codex.test"
	zero := time.Duration(0)
	ah := &accountTestHarness{
		t:        t,
		now:      testNow,
		settings: st,
	}
	svc := NewService(ServiceConfig{
		Settings:           func() *persona.Settings { return ah.settings },
		Now:                func() time.Time { return ah.now },
		QuotaHeaders:       testQuotaHeaders(),
		UsageRetryDelays:   []time.Duration{0},
		ShieldRefreshDelay: &zero,
	})
	router := pluginsdk.NewRouter()
	router.Handle(http.MethodPost, HubTestPath, svc.HandleHubTest)
	router.Handle(http.MethodGet, HubSettingsRoutePath, svc.HandleGetHubSettings)
	router.Handle(http.MethodPut, HubSettingsRoutePath, svc.HandlePutHubSettings)
	router.Handle(http.MethodGet, DefaultAgentPath, svc.HandleDefaultAgent)
	router.Handle(http.MethodPost, AccountRemotePath, svc.HandleAccountRemote)
	router.Handle(http.MethodPost, "/auth/device/start", svc.HandleDeviceStart)
	router.Handle(http.MethodPost, "/auth/device/poll", svc.HandleDevicePoll)
	router.Handle(http.MethodPost, "/auth/codex/start", svc.HandleCodexStart)
	router.Handle(http.MethodPost, "/auth/codex/exchange", svc.HandleCodexExchange)
	router.Handle(http.MethodPost, KeyVerifyPath, svc.HandleKeyVerify)
	router.Handle(http.MethodPost, "/reset-credits/list", svc.HandleResetList)
	router.Handle(http.MethodPost, "/reset-credits/consume", svc.HandleResetConsume)
	router.Handle(http.MethodPost, "/reset-credits/summary", svc.HandleResetSummary)
	router.Handle(http.MethodPost, "/subscription/summary", svc.HandleSubscriptionSummary)
	router.Handle(http.MethodGet, AutomationDefaultsPath, svc.HandleAutomationDefaults)
	router.Handle(http.MethodPost, AutomationSummaryPath, svc.HandleAutomationSummary)

	hp := &harnessPlugin{Router: router, svc: svc}
	sdkH := pluginsdktest.Start(t, hp, pluginsdktest.Options{
		Manifest: testManifest,
		Config:   map[string]any{"hub_base_url": st.HubBaseURL},
	})
	handleFetch := func(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		ah.mu.Lock()
		ah.fetches = append(ah.fetches, in)
		ah.mu.Unlock()
		if ah.fetchFn != nil {
			return ah.fetchFn(ctx, in)
		}
		return &pluginv1.ExecutionHTTPResponse{Status: http.StatusNotFound, Body: []byte(`{}`)}, nil
	}
	sdkH.Host.ExecuteHTTPFunc = handleFetch
	sdkH.Host.SendPluginRequestFunc = func(ctx context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return handleFetch(ctx, &pluginv1.ExecutionHTTPRequest{
			Method:  in.GetMethod(),
			Url:     in.GetUrl(),
			Headers: in.GetHeaders(),
			Body:    in.GetBody(),
		})
	}
	ah.svc = svc
	ah.sdk = sdkH
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	return ah
}

func (h *accountTestHarness) Do(method, path string, query map[string]string, body any) *pluginv1.HTTPResponse {
	return h.sdk.Do(method, path, query, body)
}

func (h *accountTestHarness) DoHeaders(method, path string, headers map[string]string, body any) *pluginv1.HTTPResponse {
	h.t.Helper()
	req := &pluginv1.HTTPRequest{
		Caller:    &pluginv1.Caller{UserId: 1, RequestId: "test", Locale: "en"},
		Method:    method,
		Path:      path,
		RoutePath: path,
		Headers:   map[string]*pluginv1.HeaderValues{},
	}
	for k, v := range headers {
		req.Headers[k] = &pluginv1.HeaderValues{Values: []string{v}}
	}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal body: %v", err)
		}
		req.Body = raw
	}
	defer h.sdk.Host.Serve(1)()
	e := h.sdk.Host.BeginRoute()
	defer e.End()
	req.ExecutionToken = e.Token()
	resp, err := h.sdk.HTTP.HandleHTTP(context.Background(), req)
	if err != nil {
		h.t.Fatalf("HandleHTTP %s %s: %v", method, path, err)
	}
	return resp
}

func (h *accountTestHarness) DoAs(userID int64, method, path string, headers map[string]string, body any) *pluginv1.HTTPResponse {
	return h.sdk.DoAs(userID, method, path, headers, body)
}

func testAccount(typ, creds string) *pluginv1.Account {
	return &pluginv1.Account{
		Id:              7,
		Platform:        "openai",
		Type:            typ,
		CredentialsJson: creds,
	}
}

func mustJSON(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}

func mustData(t *testing.T, raw []byte, v any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	mustJSON(t, raw, &env)
	if len(env.Data) == 0 {
		t.Fatalf("no data in %s", raw)
	}
	mustJSON(t, env.Data, v)
}

// ValidateCredentials checks submitted credentials and settings without a hub.
func ValidateCredentials(in *pluginv1.ValidateCredentialsRequest) *pluginv1.ValidateCredentialsResponse {
	return (*Service)(nil).ValidateAndPushCredentials(context.Background(), in)
}
