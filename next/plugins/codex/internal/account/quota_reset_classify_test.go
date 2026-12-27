package account

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type fakeResetClient struct {
	pluginv1.HostServiceClient
	lastAuxHeader string
	respHeaders   map[string]string
}

func (c *fakeResetClient) SendAccountRequest(_ context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	c.lastAuxHeader = in.GetHeaders()["x-aux-kind"]
	if strings.HasSuffix(in.GetUrl(), "/consume") {
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: c.respHeaders,
			Body:    []byte(`{"code":"reset","windows_reset":2}`),
		}, nil
	}
	return &pluginv1.ExecutionHTTPResponse{
		Status:  200,
		Headers: c.respHeaders,
		Body: []byte(`{
			"available_count": 2,
			"credits": [
				{"id":"c-open","title":"Bonus","status":"available","granted_at":"2026-06-01T00:00:00Z"},
				{"id":"c-soon","title":"Monthly","status":"available","granted_at":"2026-06-01T00:00:00Z","expires_at":"2026-07-01T00:00:00Z"}
			]
		}`),
	}, nil
}

func (c *fakeResetClient) RefreshAccountQuota(context.Context, *pluginv1.RefreshAccountQuotaRequest, ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

type fakeResetHost struct {
	pluginsdk.Host
	client   *fakeResetClient
	accounts map[int64]*pluginv1.Account
}

func (h *fakeResetHost) Client() pluginv1.HostServiceClient { return h.client }

func (h *fakeResetHost) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	a, ok := h.accounts[id]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return a, nil
}

func TestQuotaAndResetCreditsAndSummary(t *testing.T) {
	acc := testAccount(TypeOAuth, `{"access_token":"at-q","chatgpt_account_id":"acct-q"}`)
	var decoratedKind string
	qReq, err := BuildQuotaRequest(
		context.Background(),
		&pluginv1.BuildQuotaRequestRequest{Account: acc},
		DefaultChatGPTBase,
		persona.DefaultSettings(),
		func(_ context.Context, _ *pluginv1.Account, kind, _ string, h map[string]string) {
			decoratedKind = kind
			h["cookie"] = "cf_clearance=ok"
		},
	)
	if err != nil {
		t.Fatalf("BuildQuotaRequest: %v", err)
	}
	if decoratedKind != AuxKindQuota || qReq.GetHeaders()["cookie"] != "cf_clearance=ok" ||
		qReq.GetHeaders()[LunaReserveHeader] != "1" || qReq.GetHeaders()["originator"] != "" {
		t.Fatalf("unexpected BuildQuotaRequest headers: %v", qReq.GetHeaders())
	}
	linuxAcc := testAccount(TypeDevice, `{"access_token":"at-l","user_agent":"codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)","originator":"codex-tui"}`)
	linuxQuotaReq, err := BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: linuxAcc}, DefaultChatGPTBase, persona.DefaultSettings(), nil)
	if err != nil || !strings.Contains(linuxQuotaReq.GetHeaders()["user-agent"], "Ubuntu") || linuxQuotaReq.GetHeaders()[LunaReserveHeader] != "1" {
		t.Fatalf("unexpected Linux TUI BuildQuotaRequest headers: %v (err=%v)", linuxQuotaReq.GetHeaders(), err)
	}

	qOut, err := ParseQuotaResponse(&pluginv1.ParseQuotaResponseRequest{
		Account: acc,
		Status:  200,
		Body: []byte(`{
			"plan_type": "hc",
			"rate_limit": {
				"allowed": true,
				"limit_reached": false,
				"primary_window": {"used_percent": 25.5, "limit_window_seconds": 18000, "reset_at": 1800003600},
				"secondary_window": {"used_percent": 10.0, "limit_window_seconds": 604800, "reset_after_seconds": 86400}
			},
			"rate_limit_reset_credits": {"available_count": 3}
		}`),
	}, testNow)
	if err != nil {
		t.Fatalf("ParseQuotaResponse: %v", err)
	}
	if qOut.ObservedPlanType != "enterprise" || qOut.ResetCreditsCount == nil || *qOut.ResetCreditsCount != 3 {
		t.Fatalf("unexpected QuotaOutcome metadata: %+v", qOut)
	}
	if qOut.Result.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR ||
		qOut.Result.GetAutomaticState().GetClearReasonPrefix() != AutoLimitClearPrefix {
		t.Fatalf("expected LiftUsageLimit AutomaticState on recovered usage: %+v", qOut.Result.GetAutomaticState())
	}

	// Reset-credits list, summary cache, and consume via SDK harness.
	h := startAccountHarness(t, DefaultEndpoints, func(_ context.Context, _ *pluginv1.Account, kind, _ string, hdr map[string]string) {
		hdr["x-aux-kind"] = kind
	})
	rc := &fakeResetClient{
		HostServiceClient: h.svc.host().Client(),
		respHeaders:       map[string]string{"Set-Cookie": "__cflb=reset-lb; Path=/; Secure"},
	}
	var recordedCookieURLs []string
	var recordedCookies []string
	h.svc.SetAuxResponseCookieRecorder(func(_ context.Context, _ *pluginv1.Account, targetURL string, respHeaders map[string]string) {
		recordedCookieURLs = append(recordedCookieURLs, targetURL)
		recordedCookies = append(recordedCookies, codexprim.LookupHeaderCI(respHeaders, "set-cookie"))
	})
	_, err = h.svc.ParseAndCacheQuotaResponse(context.Background(), &pluginv1.ParseQuotaResponseRequest{
		Account: acc,
		Status:  200,
		Headers: map[string]string{"set-cookie": "__cflb=usage-lb; Path=/; Secure"},
		Body:    []byte(`{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false}}`),
	})
	if err != nil || len(recordedCookieURLs) != 1 || !strings.HasSuffix(recordedCookieURLs[0], UsagePath) || recordedCookies[0] != "__cflb=usage-lb; Path=/; Secure" {
		t.Fatalf("wham/usage Set-Cookie callback mismatch: urls=%v cookies=%v err=%v", recordedCookieURLs, recordedCookies, err)
	}
	// Response without Set-Cookie does NOT invoke callback.
	_, _ = h.svc.ParseAndCacheQuotaResponse(context.Background(), &pluginv1.ParseQuotaResponseRequest{
		Account: acc,
		Status:  200,
		Headers: map[string]string{"content-type": "application/json"},
		Body:    []byte(`{"plan_type":"plus"}`),
	})
	if len(recordedCookieURLs) != 1 {
		t.Fatalf("callback invoked without Set-Cookie: %v", recordedCookieURLs)
	}
	rh := &fakeResetHost{
		Host:   h.svc.host(),
		client: rc,
		accounts: map[int64]*pluginv1.Account{
			7: {
				Id:              7,
				Platform:        "openai",
				Type:            TypeOAuth,
				CredentialsJson: `{"access_token":"at-r","chatgpt_account_id":"acct-r"}`,
				Properties:      &pluginv1.AccountProperties{Status: "active"},
			},
		},
	}
	h.svc.hostFn = func() pluginsdk.Host { return rh }

	rList := h.Do("POST", "/reset-credits/list", nil, ResetCreditsRequest{AccountID: 7})
	if rList.GetStatus() != 200 || rc.lastAuxHeader != AuxKindResetList {
		t.Fatalf("reset list = %d %s (aux=%q)", rList.GetStatus(), rList.GetBody(), rc.lastAuxHeader)
	}
	if len(recordedCookieURLs) != 2 || !strings.HasSuffix(recordedCookieURLs[1], ResetCreditsPath) || recordedCookies[1] != "__cflb=reset-lb; Path=/; Secure" {
		t.Fatalf("reset-credits/list Set-Cookie callback mismatch: urls=%v cookies=%v", recordedCookieURLs, recordedCookies)
	}
	var listResp ResetCreditsResponse
	mustData(t, rList.GetBody(), &listResp)
	if listResp.AvailableCount != 2 || len(listResp.Credits) != 2 || listResp.Credits[0].ID != "c-soon" {
		t.Fatalf("credits not sorted soonest-expiry-first: %+v", listResp)
	}

	rSum := h.Do("POST", "/reset-credits/summary", nil, ResetSummaryRequest{AccountIDs: []int64{7, 7, 99}})
	if rSum.GetStatus() != 200 {
		t.Fatalf("reset summary = %d %s", rSum.GetStatus(), rSum.GetBody())
	}
	var sumResp ResetSummaryResponse
	mustData(t, rSum.GetBody(), &sumResp)
	if sumResp.Accounts["7"].AvailableCount != 2 {
		t.Fatalf("cached reset count missing: %+v", sumResp)
	}

	rCon := h.Do("POST", "/reset-credits/consume", nil, ResetConsumeRequest{AccountIDs: []int64{7}, CreditID: "c-soon"})
	if rCon.GetStatus() != 200 || rc.lastAuxHeader != AuxKindResetConsume || len(recordedCookieURLs) != 3 || !strings.HasSuffix(recordedCookieURLs[2], ResetConsumePath) {
		t.Fatalf("reset consume = %d %s (aux=%q urls=%v)", rCon.GetStatus(), rCon.GetBody(), rc.lastAuxHeader, recordedCookieURLs)
	}
	var conResp ResetConsumeResponse
	mustData(t, rCon.GetBody(), &conResp)
	if conResp.Outcome != "reset" || conResp.WindowsReset != 2 || !conResp.UsageRefreshed || !conResp.AccountRestored {
		t.Fatalf("unexpected consume response: %+v", conResp)
	}
	// Cache evicted after consume.
	rSumAfter := h.Do("POST", "/reset-credits/summary", nil, ResetSummaryRequest{AccountIDs: []int64{7}})
	var sumRespAfter ResetSummaryResponse
	mustData(t, rSumAfter.GetBody(), &sumRespAfter)
	if _, exists := sumRespAfter.Accounts["7"]; exists {
		t.Fatalf("expected reset count cache evicted after consume, got %+v", sumRespAfter)
	}
}

func TestClassifyErrorAllCategories(t *testing.T) {
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatalf("QuotaHeadersFromManifest: %v", err)
	}
	const (
		ret  = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
		fail = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
		none = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED
		cool = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
		dis  = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE
	)
	xErr := func(raw string) string { return base64.StdEncoding.EncodeToString([]byte(raw)) }

	for _, tc := range []struct {
		name         string
		status       int32
		headers      map[string]string
		body         string
		wantAction   pluginv1.ClassifyErrorResponse_Action
		wantEffect   pluginv1.ClassifyErrorResponse_AccountEffect
		wantCode     string
		wantClientSt int32
		wantLocal    bool
		wantAutoDis  bool
	}{
		{
			name:       "400 model_not_in_accessible_catalog fails over",
			status:     400,
			body:       `{"error":{"code":"model_not_found","subreason":"model_not_in_accessible_catalog","message":"no access"}}`,
			wantAction: fail, wantEffect: none, wantCode: "model_not_found",
		},
		{
			name:       "404 model_not_found fails over",
			status:     404,
			body:       `{"error":{"code":"model_not_found","message":"missing"}}`,
			wantAction: fail, wantEffect: none, wantCode: "model_not_found",
		},
		{
			name:       "401 access token rejected cools down 5m",
			status:     401,
			body:       `{"error":{"code":"invalid_api_key","message":"expired"}}`,
			wantAction: fail, wantEffect: cool, wantCode: "invalid_api_key",
		},
		{
			name:       "403 W-16 workspace denied via x-error-json detail.code permanently disables",
			status:     403,
			headers:    map[string]string{"x-error-json": xErr(`{"detail":{"code":"invalid_workspace_selected"}}`)},
			body:       `{"message":"forbidden"}`,
			wantAction: fail, wantEffect: dis, wantCode: "invalid_workspace_selected",
		},
		{
			name:       "403 request_authorization_denied in body returns to client",
			status:     403,
			body:       `{"error":{"code":"request_authorization_denied","message":"denied"}}`,
			wantAction: ret, wantEffect: none, wantCode: "request_authorization_denied",
		},
		{
			name:       "403 request_authorization_denied ONLY in x-error-json fails over",
			status:     403,
			headers:    map[string]string{"x-error-json": xErr(`{"error":{"code":"request_authorization_denied"}}`)},
			body:       `{"message":"denied"}`,
			wantAction: fail, wantEffect: none, wantCode: "request_authorization_denied",
		},
		{
			name:        "429 usage_limit_reached sets cooldown and AutomaticState ACTION_DISABLE",
			status:      429,
			body:        `{"error":{"type":"usage_limit_reached","resets_at":1800003600}}`,
			wantAction:  fail,
			wantEffect:  cool,
			wantCode:    "usage_limit_reached",
			wantAutoDis: true,
		},
		{
			name:        "429 full 5h window header sets AutomaticState ACTION_DISABLE",
			status:      429,
			headers:     map[string]string{"x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "100", "x-codex-primary-reset-at": "1800003600"},
			body:        `{"error":{"message":"slow down"}}`,
			wantAction:  fail,
			wantEffect:  cool,
			wantAutoDis: true,
		},
		{
			name:       "429 image_gen active-limit with usage_limit_reached cools down without disabling account",
			status:     429,
			headers:    map[string]string{"x-codex-active-limit": "image_gen", "x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "25"},
			body:       `{"error":{"type":"usage_limit_reached","message":"image limit reached","resets_at":1800003600,"plan_type":"plus"}}`,
			wantAction: fail, wantEffect: cool, wantCode: "usage_limit_reached", wantAutoDis: false,
		},
		{
			name:       "429 imagegen_premium body rate_limit_reached_type cools down without disabling account",
			status:     429,
			headers:    map[string]string{"x-imagegen-premium-primary-reset-at": "1800001800"},
			body:       `{"error":{"type":"usage_limit_reached","rate_limit_reached_type":"imagegen_premium","message":"premium image limit"}}`,
			wantAction: fail, wantEffect: cool, wantCode: "usage_limit_reached", wantAutoDis: false,
		},
		{
			name:       "429 image_gen body limit_id with Retry-After cools down without disabling account",
			status:     429,
			headers:    map[string]string{"retry-after": "45"},
			body:       `{"error":{"code":"rate_limit_exceeded","limit_id":"image_gen","message":"image_gen throttled"}}`,
			wantAction: fail, wantEffect: cool, wantCode: "rate_limit_exceeded", wantAutoDis: false,
		},
		{
			name:        "429 image_gen WITH exhausted 5h text quota still disables account",
			status:      429,
			headers:     map[string]string{"x-codex-active-limit": "image_gen", "x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "100", "x-codex-primary-reset-at": "1800003600"},
			body:        `{"error":{"type":"usage_limit_reached","limit_id":"image_gen","resets_at":1800003600}}`,
			wantAction:  fail,
			wantEffect:  cool,
			wantCode:    "usage_limit_reached",
			wantAutoDis: true,
		},
		{
			name:         "503 server_is_overloaded maps to client status 529",
			status:       503,
			body:         `{"error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"overloaded"}}`,
			wantAction:   fail,
			wantEffect:   cool,
			wantCode:     "server_is_overloaded",
			wantClientSt: 529,
		},
		{
			name:       "WS previous_response_not_found returns LocalFailure without cooldown",
			status:     400,
			body:       `{"type":"error","status":400,"error":{"code":"previous_response_not_found","message":"not found"}}`,
			wantAction: ret, wantEffect: none, wantCode: "previous_response_not_found", wantLocal: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := ClassifyError(&pluginv1.ClassifyErrorRequest{
				Status:     tc.status,
				Headers:    tc.headers,
				BodyPrefix: []byte(tc.body),
			}, qh, testNow)
			if err != nil {
				t.Fatalf("ClassifyError: %v", err)
			}
			if resp.GetAction() != tc.wantAction || resp.GetAccountEffect() != tc.wantEffect ||
				resp.GetClientErrorCode() != tc.wantCode || resp.GetClientStatus() != tc.wantClientSt ||
				resp.GetLocalFailure() != tc.wantLocal {
				t.Fatalf("got %+v", resp)
			}
			hasAutoDis := resp.GetAutomaticState().GetAction() == pluginv1.AccountAutomaticState_ACTION_DISABLE
			if hasAutoDis != tc.wantAutoDis {
				t.Fatalf("AutomaticState ACTION_DISABLE = %v, want %v (%+v)", hasAutoDis, tc.wantAutoDis, resp.GetAutomaticState())
			}
		})
	}
}
