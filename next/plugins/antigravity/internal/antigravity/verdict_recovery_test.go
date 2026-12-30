package antigravity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

type autoStateHostClient struct {
	pluginv1.HostServiceClient
	env *pluginTestEnv
}

func (c *autoStateHostClient) SetAccountAutomaticState(
	_ context.Context,
	in *pluginv1.SetAccountAutomaticStateRequest,
	_ ...grpc.CallOption,
) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	return c.env.applyAutomaticState(in), nil
}

type wrappedHost struct {
	pluginsdk.Host
	client pluginv1.HostServiceClient
}

func (w wrappedHost) Client() pluginv1.HostServiceClient { return w.client }

type accountStateRecord struct {
	status string
	reason string
}

type pluginTestEnv struct {
	t       *testing.T
	plg     *Plugin
	harness *pluginsdktest.Harness

	mu          sync.Mutex
	states      map[int64]accountStateRecord
	clearCalls  []*pluginv1.SetAccountAutomaticStateRequest
	hubHandler  func(method, path, auth string, headers map[string]string, body []byte) (int32, []byte)
	sentToHub   []*pluginv1.SendPluginRequestRequest
	currentTime time.Time
}

func newPluginTestEnv(t *testing.T) *pluginTestEnv {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	plg := mustTestPlugin(defaultHubURL)
	env := &pluginTestEnv{
		t:           t,
		plg:         plg,
		states:      map[int64]accountStateRecord{},
		currentTime: now,
	}
	plg.now = func() time.Time {
		env.mu.Lock()
		defer env.mu.Unlock()
		return env.currentTime
	}
	h := pluginsdktest.Start(t, plg, pluginsdktest.Options{
		Manifest: testManifest,
		Config:   map[string]any{"hub_base_url": defaultHubURL, "hub_api_key": defaultHubAdminKey},
		SDK:      []pluginsdk.Option{pluginsdk.WithInfo("antigravity", Version)},
	})
	h.Host.Accounts = map[int64]*pluginv1.Account{}
	h.Host.ProxyTickets = map[string]*pluginv1.AccountProxy{
		"ticket-socks": {
			Protocol: "socks5h",
			Host:     "198.51.100.10",
			Port:     1080,
			Username: "u1",
			Password: "p1",
		},
	}
	h.Host.SendPluginRequestFunc = func(_ context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		env.mu.Lock()
		env.sentToHub = append(env.sentToHub, in)
		fn := env.hubHandler
		env.mu.Unlock()
		if fn == nil {
			return &pluginv1.ExecutionHTTPResponse{Status: http.StatusNotFound, Body: []byte(`{"error":{"code":"not_found","message":"not mocked"}}`)}, nil
		}
		u, err := url.Parse(in.GetUrl())
		if err != nil {
			return &pluginv1.ExecutionHTTPResponse{TransportError: err.Error()}, nil
		}
		auth := strings.TrimPrefix(hubcfg.LookupHeaderCI(in.GetHeaders(), "Authorization"), "Bearer ")
		st, body := fn(in.GetMethod(), u.Path, strings.TrimSpace(auth), in.GetHeaders(), in.GetBody())
		return &pluginv1.ExecutionHTTPResponse{Status: st, Body: body}, nil
	}
	started := plg.Host()
	var wrapped pluginsdk.Host = wrappedHost{
		Host:   started,
		client: &autoStateHostClient{HostServiceClient: started.Client(), env: env},
	}
	plg.acct.SetHost(wrapped)
	env.harness = h
	return env
}

func (e *pluginTestEnv) putAccount(id int64, credsJSON, status, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.states[id] = accountStateRecord{status: status, reason: reason}
	e.harness.Host.Accounts[id] = &pluginv1.Account{
		Id:              id,
		Name:            "acc-" + jsonNumber(id),
		Type:            TypeOAuth,
		CredentialsJson: credsJSON,
		Properties:      &pluginv1.AccountProperties{Status: status},
	}
}

func (e *pluginTestEnv) applyAutomaticState(in *pluginv1.SetAccountAutomaticStateRequest) *pluginv1.SetAccountAutomaticStateResponse {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clearCalls = append(e.clearCalls, in)
	id := in.GetAccountId()
	rec, ok := e.states[id]
	if !ok {
		rec = accountStateRecord{status: "active"}
	}
	st := in.GetState()
	switch st.GetAction() {
	case pluginv1.AccountAutomaticState_ACTION_DISABLE:
		if rec.status != "disabled" {
			rec.status = "auto_disabled"
			rec.reason = st.GetReason()
		}
	case pluginv1.AccountAutomaticState_ACTION_CLEAR:
		pfx := st.GetClearReasonPrefix()
		if pfx == "" {
			e.t.Errorf("SetAccountAutomaticState ACTION_CLEAR called with empty ClearReasonPrefix for account %d", id)
		}
		// Matches core server/internal/account/automatic_state.go: only lifts auto_disabled
		// when reason starts with pfx; manual "disabled" is never lifted.
		if rec.status == "auto_disabled" && strings.HasPrefix(rec.reason, pfx) {
			rec.status = "active"
			rec.reason = ""
		}
	}
	e.states[id] = rec
	if acc := e.harness.Host.Accounts[id]; acc != nil && acc.Properties != nil {
		acc.Properties.Status = rec.status
	}
	return &pluginv1.SetAccountAutomaticStateResponse{Status: rec.status}
}

func (e *pluginTestEnv) callAdminRoute(userID int64, method, path string, headers map[string]string, payload any) *pluginv1.HTTPResponse {
	e.t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			e.t.Fatalf("marshal payload: %v", err)
		}
	}
	var protoHdrs map[string]*pluginv1.HeaderValues
	if len(headers) > 0 {
		protoHdrs = make(map[string]*pluginv1.HeaderValues, len(headers))
		for k, v := range headers {
			protoHdrs[k] = &pluginv1.HeaderValues{Values: []string{v}}
		}
	}
	done := e.harness.Host.Serve(userID)
	defer done()
	routeExec := e.harness.Host.BeginRoute()
	defer routeExec.End()
	resp, err := e.harness.HTTP.HandleHTTP(context.Background(), &pluginv1.HTTPRequest{
		Method:         method,
		Path:           path,
		RoutePath:      path,
		Headers:        protoHdrs,
		Body:           body,
		Caller:         &pluginv1.Caller{UserId: userID},
		ExecutionToken: routeExec.Token(),
	})
	if err != nil {
		e.t.Fatalf("HandleHTTP(%s %s): %v", method, path, err)
	}
	return resp
}

func jsonNumber(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestVerificationRequiredAndProbeRecoveryLoop(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()
	env.putAccount(10, `{"account_api_key":"agh_ak_verify_10","remote_account_id":501}`, "active", "")

	// Step 1: Data-plane 403 verification_required disables account for 30d, fails over, and saves verify_url.
	verdict, err := env.plg.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		Account:    env.harness.Host.Accounts[10],
		Meta:       &pluginv1.RequestMeta{AccountId: 10, Model: "gemini-4-carbon"},
		BodyPrefix: []byte(`{"error":{"code":"verification_required","message":"Verify your Google account","verify_url":"https://accounts.google.com/signin/continue?sarp=1"}}`),
	})
	if err != nil {
		t.Fatalf("ClassifyError: %v", err)
	}
	if verdict.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER {
		t.Fatalf("action = %v, want ACTION_FAILOVER", verdict.GetAction())
	}
	auto := verdict.GetAutomaticState()
	if auto == nil || auto.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		!strings.HasPrefix(auto.GetReason(), subhubclient.ReasonVerificationRequired) {
		t.Fatalf("automaticState = %+v", auto)
	}
	if gotDays := auto.GetDurationSeconds() / 86400; gotDays != 30 {
		t.Fatalf("disable days = %d, want 30", gotDays)
	}
	// Simulate core applying the returned automatic disable.
	env.applyAutomaticState(&pluginv1.SetAccountAutomaticStateRequest{AccountId: 10, State: auto})

	// Step 2: POST /issue/summary returns the saved verify_url.
	sumResp := env.callAdminRoute(1, http.MethodPost, IssueSummaryPath, nil, map[string]any{"account_ids": []int64{10}})
	if sumResp.GetStatus() != http.StatusOK {
		t.Fatalf("issue/summary status = %d: %s", sumResp.GetStatus(), sumResp.GetBody())
	}
	issJSON := gjson.ParseBytes(sumResp.GetBody()).Get("data.accounts.10")
	if issJSON.Get("code").Str != "verification_required" ||
		issJSON.Get("verify_url").Str != "https://accounts.google.com/signin/continue?sarp=1" {
		t.Fatalf("issue/summary = %s", sumResp.GetBody())
	}

	// Step 3: Probe while user has NOT finished verification yet -> Hub returns HTTP 200 with ok=false, new verify_url.
	probeMode := "still_unverified"
	env.hubHandler = func(method, path, auth string, _ map[string]string, _ []byte) (int32, []byte) {
		if method != http.MethodPost || path != "/api/v1/account/test" || auth != "agh_ak_verify_10" {
			t.Errorf("unexpected hub call: %s %s auth=%q", method, path, auth)
		}
		switch probeMode {
		case "still_unverified":
			return http.StatusOK, []byte(`{"data":{"ok":false,"status":"error","status_code":403,"error_code":"verification_required","message":"Still needs verification","verify_url":"https://accounts.google.com/signin/continue?sarp=2"}}`)
		case "proxy_transient":
			return http.StatusOK, []byte(`{"data":{"ok":false,"status":"error","status_code":502,"error_code":"proxy_error","message":"SOCKS5 proxy timeout"}}`)
		default:
			return http.StatusOK, []byte(`{"data":{"ok":true,"status":"ok","status_code":200,"transport":"acp","model":"gemini-2.5-flash","latency_ms":65,"output_text":"OK","plan_type":"g1-ultra-tier","plan_label":"Google AI Ultra","project_id":"proj-10"}}`)
		}
	}

	p1 := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 10})
	if p1.GetStatus() != http.StatusOK {
		t.Fatalf("probe 1 status = %d: %s", p1.GetStatus(), p1.GetBody())
	}
	p1Data := gjson.ParseBytes(p1.GetBody()).Get("data")
	if p1Data.Get("restored").Bool() || p1Data.Get("status").Str != "auto_disabled" ||
		p1Data.Get("issue.verify_url").Str != "https://accounts.google.com/signin/continue?sarp=2" {
		t.Fatalf("probe 1 data = %s", p1.GetBody())
	}

	// Step 4: Transient proxy failure during probe keeps existing issue & auto_disabled state intact.
	probeMode = "proxy_transient"
	p2 := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 10})
	p2Data := gjson.ParseBytes(p2.GetBody()).Get("data")
	if p2Data.Get("restored").Bool() || p2Data.Get("issue.verify_url").Str != "https://accounts.google.com/signin/continue?sarp=2" {
		t.Fatalf("probe 2 data = %s", p2.GetBody())
	}

	// Step 5: User finishes verification -> Hub returns HTTP 200 with ok=true -> ACTION_CLEAR restores active & deletes issue.
	probeMode = "verified_ok"
	p3 := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 10})
	p3Data := gjson.ParseBytes(p3.GetBody()).Get("data")
	if !p3Data.Get("restored").Bool() || p3Data.Get("status").Str != "active" || p3Data.Get("issue").Type != gjson.Null {
		t.Fatalf("probe 3 data = %s", p3.GetBody())
	}

	sumAfter := env.callAdminRoute(1, http.MethodPost, IssueSummaryPath, nil, map[string]any{"account_ids": []int64{10}})
	if gjson.ParseBytes(sumAfter.GetBody()).Get("data.accounts.10").Exists() {
		t.Fatalf("expected issue to be cleared after restore, got: %s", sumAfter.GetBody())
	}
}

func TestManualDisabledNotRestoredAndMissingKeyReturns409(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()

	// Manually disabled account by administrator ("disabled").
	env.putAccount(20, `{"account_api_key":"agh_ak_manual_20","remote_account_id":520}`, "disabled", "manual operator pause")
	if err := env.plg.AccountService().IssueStore().SaveIssue(ctx, 20, subhubclient.AccountIssue{
		Code:      subhubclient.CodeVerificationRequired,
		Message:   "Needs verification",
		VerifyURL: "https://accounts.google.com/verify",
	}); err != nil {
		t.Fatalf("SaveIssue: %v", err)
	}
	env.hubHandler = func(_, path, _ string, _ map[string]string, _ []byte) (int32, []byte) {
		if path == "/api/v1/account/test" {
			return http.StatusOK, []byte(`{"data":{"ok":true,"status":"ok","status_code":200,"output_text":"OK"}}`)
		}
		return http.StatusNotFound, nil
	}

	resp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 20})
	if resp.GetStatus() != http.StatusOK {
		t.Fatalf("probe status = %d: %s", resp.GetStatus(), resp.GetBody())
	}
	data := gjson.ParseBytes(resp.GetBody()).Get("data")
	if data.Get("restored").Bool() || data.Get("status").Str != "disabled" {
		t.Fatalf("manual disabled account must not report restored=true: %s", resp.GetBody())
	}

	// Account without account_api_key -> HTTP 409 Conflict.
	env.putAccount(21, `{}`, "auto_disabled", subhubclient.ReasonVerificationRequired)
	noKeyResp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 21})
	if noKeyResp.GetStatus() != http.StatusConflict {
		t.Fatalf("missing key status = %d, want 409: %s", noKeyResp.GetStatus(), noKeyResp.GetBody())
	}
}

func TestAccountBannedAppealAndProxyErrorNoLock(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()
	env.putAccount(30, `{"account_api_key":"agh_ak_ban_30","remote_account_id":530}`, "active", "")

	// 1) 403 account_banned -> 365d disable + appeal_url stored + probe uses ReasonAccountBanned prefix.
	banVerdict, err := env.plg.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		Account:    env.harness.Host.Accounts[30],
		Meta:       &pluginv1.RequestMeta{AccountId: 30, Model: "gemini-4-carbon"},
		BodyPrefix: []byte(`{"error":{"code":"account_banned","message":"Terms violation","appeal_url":"https://support.google.com/accounts/contact/disabled2"}}`),
	})
	if err != nil {
		t.Fatalf("ClassifyError ban: %v", err)
	}
	auto := banVerdict.GetAutomaticState()
	if auto == nil || !strings.HasPrefix(auto.GetReason(), subhubclient.ReasonAccountBanned) || auto.GetDurationSeconds()/86400 != 365 {
		t.Fatalf("ban automaticState = %+v", auto)
	}
	env.applyAutomaticState(&pluginv1.SetAccountAutomaticStateRequest{AccountId: 30, State: auto})

	iss, ok, _ := env.plg.AccountService().IssueStore().GetIssue(ctx, 30)
	if !ok || iss.Code != subhubclient.CodeAccountBanned || iss.AppealURL != "https://support.google.com/accounts/contact/disabled2" {
		t.Fatalf("stored ban issue = %+v (ok=%v)", iss, ok)
	}

	env.hubHandler = func(_, path, _ string, _ map[string]string, _ []byte) (int32, []byte) {
		if path == "/api/v1/account/test" {
			return http.StatusOK, []byte(`{"data":{"ok":true,"status":"ok","status_code":200}}`)
		}
		return http.StatusNotFound, nil
	}
	probeResp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 30})
	if !gjson.ParseBytes(probeResp.GetBody()).Get("data.restored").Bool() {
		t.Fatalf("expected ban appeal recovery to restore account: %s", probeResp.GetBody())
	}

	// 2) 502 proxy_error -> failover + short cooldown + LocalFailure=true + NEVER disables account.
	proxyVerdict, err := env.plg.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusBadGateway,
		Account:    env.harness.Host.Accounts[30],
		Meta:       &pluginv1.RequestMeta{AccountId: 30, Model: "gemini-4-carbon"},
		BodyPrefix: []byte(`{"error":{"code":"proxy_error","message":"upstream proxy returned HTML 403"}}`),
	})
	if err != nil {
		t.Fatalf("ClassifyError proxy_error: %v", err)
	}
	if proxyVerdict.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		!proxyVerdict.GetLocalFailure() ||
		proxyVerdict.GetAutomaticState() != nil ||
		proxyVerdict.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN {
		t.Fatalf("proxyVerdict = %+v", proxyVerdict)
	}
}

func TestPerModelQuotaCooldownWithModelMapping(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()

	mappedAcc := &pluginv1.Account{
		Id:              40,
		Type:            TypeOAuth,
		CredentialsJson: `{"account_api_key":"agh_ak_40"}`,
		Properties: &pluginv1.AccountProperties{
			Status:       "active",
			ModelMapping: map[string]string{"gemini-pro-alias": "gemini-4-carbon-high"},
		},
	}
	env.harness.Host.Accounts[40] = mappedAcc

	verdict, err := env.plg.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusTooManyRequests,
		Headers:    map[string]string{"Retry-After": "180"},
		Account:    mappedAcc,
		Meta:       &pluginv1.RequestMeta{AccountId: 40, Model: "gemini-pro-alias"},
		BodyPrefix: []byte(`{"error":{"code":"model_quota_exhausted","model":"gemini-4-carbon-high","message":"Model quota exhausted"}}`),
	})
	if err != nil {
		t.Fatalf("ClassifyError model_quota_exhausted: %v", err)
	}
	if verdict.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		!verdict.GetLocalFailure() ||
		verdict.GetAutomaticState() != nil ||
		verdict.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED {
		t.Fatalf("model_quota_exhausted verdict = %+v", verdict)
	}

	avail, err := env.plg.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: env.currentTime.Unix() + 10,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{
			{AccountId: 40, Model: "gemini-4-carbon-high"},
			{AccountId: 40, Model: "gemini-2.5-flash"},
			{AccountId: 41, Model: "gemini-4-carbon-high"},
		},
	})
	if err != nil {
		t.Fatalf("CheckModelAvailability: %v", err)
	}
	res := avail.GetResults()
	if len(res) != 3 ||
		res[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		res[1].GetState() != pluginv1.ModelAvailability_AVAILABLE ||
		res[2].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("availability results = %+v", res)
	}
}

func TestQueryQuotaAndSubscriptionSummaryCache(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()
	env.putAccount(50, `{"account_api_key":"agh_ak_50","remote_account_id":550}`, "active", "")

	qReq, err := env.plg.BuildQuotaRequest(ctx, &pluginv1.BuildQuotaRequestRequest{
		Account: env.harness.Host.Accounts[50],
	})
	if err != nil {
		t.Fatalf("BuildQuotaRequest: %v", err)
	}
	if qReq.GetMethod() != http.MethodGet || qReq.GetUrl() != defaultHubURL+"/api/v1/account/usage" ||
		qReq.GetHeaders()["authorization"] != "Bearer agh_ak_50" {
		t.Fatalf("quota request = %+v", qReq)
	}

	qRes, err := env.plg.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{
		Account: env.harness.Host.Accounts[50],
		Status:  http.StatusOK,
		Headers: map[string]string{
			"X-Antigravity-Hub-Remote-Account-Id": "550",
			"X-Antigravity-Hub-Email":             "ultra@example.com",
			"X-Antigravity-Hub-Plan-Type":         "g1-ultra-tier",
		},
		Body: []byte(`{
			"windows":[
				{"key":"5h","used_percent":12.5,"resets_at":"2026-12-29T18:00:00Z"},
				{"key":"7d","used_percent":37.0,"resets_at":"2027-01-05T00:00:00Z"}
			],
			"plan_type":"g1-ultra-tier",
			"plan_label":"Google AI Ultra",
			"project_id":"cloud-comp-550",
			"fetched_at":"2026-12-29T14:00:00Z"
		}`),
	})
	if err != nil {
		t.Fatalf("ParseQuotaResponse: %v", err)
	}
	if qRes.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED || len(qRes.GetWindows()) != 2 {
		t.Fatalf("quota result = %+v", qRes)
	}
	if qRes.GetWindows()[0].GetKey() != "5h" || qRes.GetWindows()[0].GetUtilization() != 12.5 ||
		qRes.GetWindows()[1].GetKey() != "7d" || qRes.GetWindows()[1].GetUtilization() != 37.0 {
		t.Fatalf("quota windows = %+v", qRes.GetWindows())
	}

	sumResp := env.callAdminRoute(1, http.MethodPost, SubscriptionSummaryPath, nil, map[string]any{"account_ids": []int64{50}})
	sumJSON := gjson.ParseBytes(sumResp.GetBody()).Get("data.accounts.50")
	if sumJSON.Get("plan_type").Str != "g1-ultra-tier" ||
		sumJSON.Get("plan_label").Str != "Google AI Ultra" ||
		sumJSON.Get("project_id").Str != "cloud-comp-550" ||
		sumJSON.Get("email").Str != "ultra@example.com" {
		t.Fatalf("subscription summary after quota = %s", sumResp.GetBody())
	}
}

func TestAuthFlowsRemoteSettingsAndLifecycleEvents(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()

	var seenStartProxy, seenImportProxy string
	remoteSettingsJSON := `{"agy_bin":"/usr/local/bin/agy","session_idle_timeout_sec":900,"max_active_sessions":16,"session_recycle_turns":250,"require_proxy":true,"block_datacenter_asn":true,"block_same_subnet24":false,"block_tainted_ip":true,"block_shared_egress":false,"high_risk_proxy_hosts":["isp.decodo.com","accel.ipflygates.com"],"quota_gate_enabled":true,"min_remaining_fraction":0.05,"block_banned_family_group":true,"normalize_requests":true,"strip_billing_headers":true}`

	env.hubHandler = func(method, path, auth string, _ map[string]string, body []byte) (int32, []byte) {
		switch {
		case method == http.MethodGet && path == "/healthz":
			return http.StatusOK, []byte(`{"status":"ok","bridge_healthy":true,"db_healthy":true,"valkey_healthy":true}`)
		case method == http.MethodGet && path == "/api/v1/overview" && auth == defaultHubAdminKey:
			return http.StatusOK, []byte(`{"data":{"total_accounts":3,"active":2}}`)
		case method == http.MethodGet && path == "/api/v1/settings" && auth == defaultHubAdminKey:
			return http.StatusOK, []byte(`{"data":` + remoteSettingsJSON + `}`)
		case method == http.MethodPut && path == "/api/v1/settings" && auth == defaultHubAdminKey:
			return http.StatusOK, []byte(`{"data":` + string(body) + `}`)
		case method == http.MethodPost && path == "/api/v1/oauth/google/start" && auth == defaultHubAdminKey:
			seenStartProxy = gjson.GetBytes(body, "proxy_url").Str
			return http.StatusOK, []byte(`{"data":{"session_id":"sess-g1","authorize_url":"https://accounts.google.com/o/oauth2/v2/auth?client_id=x","redirect_uri":"http://localhost:8085/callback","expires_in":600}}`)
		case method == http.MethodPost && path == "/api/v1/oauth/google/exchange" && auth == defaultHubAdminKey:
			return http.StatusOK, []byte(`{"data":{"account":{"id":77,"account_id":77,"email":"guser@example.com","plan_type":"g1-pro-tier","plan_label":"Google AI Pro","project_id":"proj-77"},"account_api_key":"agh_ak_exchanged_77"}}`)
		case method == http.MethodPost && path == "/api/v1/accounts/import" && auth == defaultHubAdminKey:
			seenImportProxy = gjson.GetBytes(body, "proxy_url").Str
			return http.StatusOK, []byte(`{"data":{"account":{"id":78,"account_id":78,"email":"imp@example.com","plan_type":"free","verify_url":"https://accounts.google.com/verify-import"},"account_api_key":"agh_ak_imported_78"}}`)
		case method == http.MethodGet && path == "/api/v1/account/self" && auth == "agh_ak_direct_79":
			return http.StatusOK, []byte(`{"data":{"id":79,"account_id":79,"email":"direct@example.com","plan_type":"g1-ultra-tier","plan_label":"Google AI Ultra","project_id":"proj-79"}}`)
		case method == http.MethodPatch && strings.HasPrefix(path, "/api/v1/accounts/"):
			return http.StatusOK, []byte(`{"data":{"id":79,"account_id":79}}`)
		case method == http.MethodDelete && strings.HasPrefix(path, "/api/v1/accounts/"):
			return http.StatusOK, []byte(`{"data":{"deleted":true}}`)
		}
		return http.StatusNotFound, []byte(`{"error":{"code":"not_found","message":"unknown"}}`)
	}

	// 1) /hub/test, GET /hub/settings, PUT /hub/settings (upper bounds & out-of-range rejection)
	testConn := env.callAdminRoute(1, http.MethodPost, HubTestPath, nil, map[string]any{})
	if testConn.GetStatus() != http.StatusOK || !gjson.ParseBytes(testConn.GetBody()).Get("data.auth_ok").Bool() {
		t.Fatalf("hub/test = %d %s", testConn.GetStatus(), testConn.GetBody())
	}
	getSet := env.callAdminRoute(1, http.MethodGet, HubSettingsRoutePath, nil, nil)
	if getSet.GetStatus() != http.StatusOK || !gjson.ParseBytes(getSet.GetBody()).Get("data.reachable").Bool() {
		t.Fatalf("GET hub/settings = %d %s", getSet.GetStatus(), getSet.GetBody())
	}
	changedJSON := strings.Replace(remoteSettingsJSON, `"max_active_sessions":16`, `"max_active_sessions":10000`, 1)
	changedJSON = strings.Replace(changedJSON, `"session_recycle_turns":250`, `"session_recycle_turns":20`, 1)
	putSet := env.callAdminRoute(1, http.MethodPut, HubSettingsRoutePath, nil, json.RawMessage(changedJSON))
	if putSet.GetStatus() != http.StatusOK ||
		gjson.ParseBytes(putSet.GetBody()).Get("data.settings.max_active_sessions").Int() != 10000 ||
		gjson.ParseBytes(putSet.GetBody()).Get("data.settings.session_recycle_turns").Int() != 20 {
		t.Fatalf("PUT hub/settings = %d %s", putSet.GetStatus(), putSet.GetBody())
	}
	for _, badPayload := range []string{
		`{"max_active_sessions":10001}`,
		`{"session_idle_timeout_sec":30}`,
		`{"session_recycle_turns":10}`,
	} {
		badResp := env.callAdminRoute(1, http.MethodPut, HubSettingsRoutePath, nil, json.RawMessage(badPayload))
		if badResp.GetStatus() != http.StatusBadRequest {
			t.Fatalf("PUT hub/settings(%s) status = %d, want 400: %s", badPayload, badResp.GetStatus(), badResp.GetBody())
		}
	}

	// 2) Google OAuth start + IDOR check + callback exchange with proxy ticket
	proxyHdr := map[string]string{subhubclient.HeaderProxyTicket: "ticket-socks"}
	startResp := env.callAdminRoute(1, http.MethodPost, GoogleStartPath, proxyHdr, map[string]any{"name": "acc-oauth"})
	if startResp.GetStatus() != http.StatusOK || seenStartProxy != "socks5h://u1:p1@198.51.100.10:1080" {
		t.Fatalf("google/start = %d %s (proxy=%q)", startResp.GetStatus(), startResp.GetBody(), seenStartProxy)
	}
	// Another user (#2) attempting to exchange user #1's session must be blocked (403 Forbidden).
	idorResp := env.callAdminRoute(2, http.MethodPost, GoogleExchangePath, proxyHdr, map[string]any{
		"session_id":   "sess-g1",
		"callback_url": "http://localhost:8085/callback?code=4/0AanRRrtExample&state=st1",
	})
	if idorResp.GetStatus() != http.StatusForbidden {
		t.Fatalf("expected 403 IDOR rejection, got %d: %s", idorResp.GetStatus(), idorResp.GetBody())
	}
	// The code without its state proves nothing: antigravity-hub is not even asked.
	bareResp := env.callAdminRoute(1, http.MethodPost, GoogleExchangePath, proxyHdr, map[string]any{
		"session_id":   "sess-g1",
		"callback_url": "4/0AanRRrtExample",
	})
	if bareResp.GetStatus() != http.StatusBadRequest || gjson.GetBytes(bareResp.GetBody(), "error.code").Str != "invalid_callback" {
		t.Fatalf("a bare code: %d %s", bareResp.GetStatus(), bareResp.GetBody())
	}
	exResp := env.callAdminRoute(1, http.MethodPost, GoogleExchangePath, proxyHdr, map[string]any{
		"session_id":   "sess-g1",
		"callback_url": "http://localhost:8085/callback?code=4/0AanRRrtExample&state=st1",
	})
	if exResp.GetStatus() != http.StatusOK ||
		gjson.ParseBytes(exResp.GetBody()).Get("data.credentials.account_api_key").Str != "agh_ak_exchanged_77" {
		t.Fatalf("google/exchange = %d %s", exResp.GetStatus(), exResp.GetBody())
	}

	// 3) Refresh token import + Direct key verify + ValidateCredentials thin normalization
	impResp := env.callAdminRoute(1, http.MethodPost, TokenImportPath, proxyHdr, map[string]any{"raw_input": "1//0gRefreshTokenSample"})
	if impResp.GetStatus() != http.StatusOK || seenImportProxy != "socks5h://u1:p1@198.51.100.10:1080" ||
		gjson.ParseBytes(impResp.GetBody()).Get("data.account.verify_url").Str != "https://accounts.google.com/verify-import" {
		t.Fatalf("token/import = %d %s", impResp.GetStatus(), impResp.GetBody())
	}
	kvResp := env.callAdminRoute(1, http.MethodPost, KeyVerifyPath, nil, map[string]any{"account_api_key": "agh_ak_direct_79"})
	if kvResp.GetStatus() != http.StatusOK || gjson.ParseBytes(kvResp.GetBody()).Get("data.credentials.remote_account_id").Int() != 79 {
		t.Fatalf("key/verify = %d %s", kvResp.GetStatus(), kvResp.GetBody())
	}
	valCreds, err := env.plg.ValidateCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"account_api_key":"agh_ak_direct_79","email":"direct@example.com","plan_type":"g1-ultra-tier"}`,
		SettingsJson:    `{"unused":1}`,
	})
	if err != nil || len(valCreds.GetErrors()) > 0 ||
		valCreds.GetNormalizedCredentialsJson() != `{"account_api_key":"agh_ak_direct_79","remote_account_id":79}` ||
		valCreds.GetNormalizedSettingsJson() != `{}` {
		t.Fatalf("ValidateCredentials = %+v, %v", valCreds, err)
	}

	// 4) Lifecycle OnEvents: credential replacement clears ModelGate, deletes AccountIssueStore, and runs ACTION_CLEAR.
	env.putAccount(79, `{"account_api_key":"agh_ak_direct_79","remote_account_id":79}`, "auto_disabled", subhubclient.ReasonAuthRejected+" (HTTP 401): token revoked")
	env.plg.AccountService().ModelGate().RecordCooldown(ctx, 79, "gemini-4-carbon", env.currentTime.Add(10*time.Minute), "exhausted")
	_ = env.plg.AccountService().IssueStore().SaveIssue(ctx, 79, subhubclient.AccountIssue{
		Code:      subhubclient.CodeVerificationRequired,
		VerifyURL: "https://accounts.google.com/old",
	})

	evResp, err := env.plg.OnEvents(ctx, &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{
			{
				Id:          101,
				Type:        subhubclient.EventAccountUpdated,
				PayloadJson: `{"plugin_key":"antigravity","account_id":79,"changed_fields":["credentials"]}`,
			},
		},
	})
	if err != nil || evResp.GetAckedThroughId() != 101 {
		t.Fatalf("OnEvents updated = %+v, %v", evResp, err)
	}
	if blocked, _, _ := env.plg.AccountService().ModelGate().Check(ctx, 79, "gemini-4-carbon", env.currentTime.Unix()); blocked {
		t.Fatal("expected ModelGate cooldown cleared after credentials update")
	}
	if _, hasIss, _ := env.plg.AccountService().IssueStore().GetIssue(ctx, 79); hasIss {
		t.Fatal("expected AccountIssue cleared after credentials update")
	}
	if env.states[79].status != "active" {
		t.Fatalf("expected ACTION_CLEAR to restore account 79 after credential change, got %+v", env.states[79])
	}

	// Account deletion event
	delResp, err := env.plg.OnEvents(ctx, &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{
			{
				Id:          102,
				Type:        subhubclient.EventAccountDeleted,
				PayloadJson: `{"plugin_key":"antigravity","account_id":79}`,
			},
		},
	})
	if err != nil || delResp.GetAckedThroughId() != 102 {
		t.Fatalf("OnEvents deleted = %+v, %v", delResp, err)
	}
}

func TestIssueProbeMultiPrefixFallbackAndManualDisableGuard(t *testing.T) {
	env := newPluginTestEnv(t)
	ctx := context.Background()
	env.hubHandler = func(_, path, _ string, _ map[string]string, _ []byte) (int32, []byte) {
		if path == "/api/v1/account/test" {
			return http.StatusOK, []byte(`{"data":{"ok":true,"status":"ok","status_code":200,"model":"gemini-2.5-flash","output_text":"OK"}}`)
		}
		return http.StatusNotFound, nil
	}

	// 1) KV has NO issue record (expired/cleared) and no cached summary. Probe ok=true must try both
	// issue prefixes, and never lift a disable it says nothing about (CONTRACTS §181.5).
	for i, tc := range []struct{ reasonPrefix, wantStatus string }{
		{subhubclient.ReasonVerificationRequired, "active"},
		{subhubclient.ReasonAccountBanned, "active"},
		{subhubclient.ReasonAuthRejected, "auto_disabled"},
		{subhubclient.ReasonCredentialRejected, "auto_disabled"},
		{subhubclient.ReasonAccountQuota, "auto_disabled"},
	} {
		accID := int64(200 + i)
		env.putAccount(accID, `{"account_api_key":"agh_ak_fallback","remote_account_id":700}`, "auto_disabled", tc.reasonPrefix+": upstream block")
		if _, hasIss, _ := env.plg.AccountService().IssueStore().GetIssue(ctx, accID); hasIss {
			t.Fatalf("precondition failed: account %d should have no KV issue", accID)
		}
		resp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": accID})
		if resp.GetStatus() != http.StatusOK {
			t.Fatalf("probe(%s) status = %d: %s", tc.reasonPrefix, resp.GetStatus(), resp.GetBody())
		}
		data := gjson.ParseBytes(resp.GetBody()).Get("data")
		if data.Get("status").Str != tc.wantStatus || data.Get("restored").Bool() != (tc.wantStatus == "active") {
			t.Fatalf("probe(%s) = %s, want status %q", tc.reasonPrefix, resp.GetBody(), tc.wantStatus)
		}
	}

	// 2) Administrator manual "disabled" account (even without KV issue and with ban-like reason string)
	// must stay "disabled" with restored=false and stop after the primary clear attempt.
	env.putAccount(250, `{"account_api_key":"agh_ak_manual_250","remote_account_id":750}`, "disabled", subhubclient.ReasonAccountBanned+": admin locked")
	env.mu.Lock()
	env.clearCalls = nil
	env.mu.Unlock()

	manualResp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 250})
	if manualResp.GetStatus() != http.StatusOK {
		t.Fatalf("manual disabled probe status = %d: %s", manualResp.GetStatus(), manualResp.GetBody())
	}
	manualData := gjson.ParseBytes(manualResp.GetBody()).Get("data")
	if manualData.Get("restored").Bool() || manualData.Get("status").Str != "disabled" {
		t.Fatalf("manual disabled account must remain disabled with restored=false: %s", manualResp.GetBody())
	}
	env.mu.Lock()
	manualCallCount := len(env.clearCalls)
	env.mu.Unlock()
	if manualCallCount != 1 {
		t.Fatalf("manual disabled account should not trigger auto_disabled fallback loop, got %d calls", manualCallCount)
	}

	// 3) An external/non-plugin auto_disabled reason is never cleared because empty prefix is never sent.
	env.putAccount(260, `{"account_api_key":"agh_ak_ext_260","remote_account_id":760}`, "auto_disabled", "External failure policy: 5xx threshold")
	env.mu.Lock()
	env.clearCalls = nil
	env.mu.Unlock()

	extResp := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 260})
	extData := gjson.ParseBytes(extResp.GetBody()).Get("data")
	if extData.Get("restored").Bool() || extData.Get("status").Str != "auto_disabled" {
		t.Fatalf("external auto_disabled reason must not be cleared by non-empty plugin prefixes: %s", extResp.GetBody())
	}
	env.mu.Lock()
	extCalls := len(env.clearCalls)
	env.mu.Unlock()
	if extCalls != 2 {
		t.Fatalf("expected both issue prefixes tried once, got %d", extCalls)
	}
}

// While the hub refuses the account's proxy nothing is sent for it, not even a
// recovery probe, and the next proxy the hub takes ends that.
func TestRefusedProxyHoldsRequestsBack(t *testing.T) {
	env := newPluginTestEnv(t)
	env.putAccount(70, `{"account_api_key":"agh_ak_70","remote_account_id":701}`, "active", "")
	acc := env.harness.Host.Accounts[70]
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "http", Host: "10.0.0.1", Port: 80, Username: "u", Password: "hidden"}
	status := int32(http.StatusUnprocessableEntity)
	env.hubHandler = func(_, _, _ string, _ map[string]string, _ []byte) (int32, []byte) {
		return status, []byte(`{"error":{"code":"invalid_proxy","message":"bad http://u:hidden@10.0.0.1:80"},"data":{"account_id":701}}`)
	}
	proxyChanged := func(id int64) {
		t.Helper()
		resp, err := env.plg.OnEvents(t.Context(), &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{{
			Id: id, Type: subhubclient.EventAccountUpdated, PayloadJson: `{"account_id":70,"plugin_key":"antigravity","changed_fields":["proxy_id"]}`,
		}}})
		if err != nil || resp.GetAckedThroughId() != id {
			t.Fatalf("OnEvents = %v, %v", resp, err)
		}
	}
	proxyChanged(1)
	in := &pluginv1.ExecuteRequest{
		Account: acc, Meta: &pluginv1.RequestMeta{Protocol: ProtocolGenerate, Model: "gemini-4-carbon"},
		Body: []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	out, err := pluginsdk.ExecuteDefault(t.Context(), env.plg, in)
	if err != nil {
		t.Fatal(err)
	}
	c := out.GetClassification()
	if c.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || strings.Contains(c.String(), "hidden") ||
		!strings.HasPrefix(c.GetAutomaticState().GetReason(), subhubclient.ReasonProxySyncRejected) {
		t.Errorf("classification = %v", c)
	}
	avail, err := env.plg.CheckModelAvailability(t.Context(), &pluginv1.CheckModelAvailabilityRequest{
		Candidates: []*pluginv1.ModelAvailabilityCandidate{{AccountId: 70, Model: "gemini-4-carbon"}},
	})
	if err != nil || avail.GetResults()[0].GetReason() != subhubclient.CodeProxySyncRejected {
		t.Errorf("availability = %v, %v", avail, err)
	}
	before := len(env.sentToHub)
	probe := env.callAdminRoute(1, http.MethodPost, IssueProbePath, nil, map[string]any{"account_id": 70})
	if probe.GetStatus() != http.StatusConflict || gjson.GetBytes(probe.GetBody(), "error.code").Str != subhubclient.CodeProxySyncRejected ||
		len(env.sentToHub) != before || strings.Contains(string(probe.GetBody()), "hidden") {
		t.Errorf("probe = %d %s", probe.GetStatus(), probe.GetBody())
	}
	stateCalls := len(env.clearCalls)
	buildProbes := func() map[string]error {
		_, testErr := env.plg.BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{Account: acc, Protocols: []string{ProtocolGenerate}})
		_, quotaErr := env.plg.BuildQuotaRequest(t.Context(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
		return map[string]error{"test": testErr, "quota": quotaErr}
	}
	for name, err := range buildProbes() {
		if grpcstatus.Code(err) != codes.FailedPrecondition || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s request: %v, want FailedPrecondition", name, err)
		}
	}
	if n := len(env.clearCalls) - stateCalls; n != 0 {
		t.Errorf("refusing the test and quota requests set the account state %d times", n)
	}
	status = http.StatusOK
	proxyChanged(2)
	if _, err := env.plg.BuildUpstream(t.Context(), in); err != nil {
		t.Errorf("still held back: %v", err)
	}
	for name, err := range buildProbes() {
		if err != nil {
			t.Errorf("%s request still held back: %v", name, err)
		}
	}
}

func TestAuthorizationTakesTheProxyOnlyAsATicket(t *testing.T) {
	env := newPluginTestEnv(t)
	resp := env.callAdminRoute(1, http.MethodPost, "/auth/google/start", nil, map[string]any{"proxy_url": "http://u:hidden@10.0.0.1:80"})
	if resp.GetStatus() != http.StatusBadRequest || gjson.GetBytes(resp.GetBody(), "error.code").Str != "proxy_ticket_required" ||
		strings.Contains(string(resp.GetBody()), "hidden") || len(env.sentToHub) != 0 {
		t.Errorf("start = %d %s", resp.GetStatus(), resp.GetBody())
	}
}
