package grokbuild

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func TestValidateCredentialsAndSettingsJson(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	// API Key requires api_key.
	res, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeAPIKey,
		CredentialsJson: `{}`,
	})
	if err != nil || len(res.GetErrors()) == 0 {
		t.Fatalf("expected api_key required error, got %+v err=%v", res, err)
	}

	// Unknown keys rejected via form.Only (e.g. client_version on grok_apikey, bogus on grok_oauth).
	unknownAPIKey, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeAPIKey,
		CredentialsJson: `{"api_key":"xai-1"}`,
		SettingsJson:    `{"client_version":"1.0.45"}`,
	})
	if err != nil || len(unknownAPIKey.GetErrors()) != 1 || unknownAPIKey.GetErrors()[0].GetCode() != "unknown" {
		t.Fatalf("expected unknown field error on grok_apikey, got %+v err=%v", unknownAPIKey, err)
	}

	unknownOAuth, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"access_token":"at-1","extra_unknown":"x"}`,
	})
	if err != nil || len(unknownOAuth.GetErrors()) != 1 || unknownOAuth.GetErrors()[0].GetCode() != "unknown" {
		t.Fatalf("expected unknown field error on grok_oauth, got %+v err=%v", unknownOAuth, err)
	}

	// SettingsJson base_url is normalized via apikey.NormalizeBaseURL alongside NormalizedCredentialsJson!
	idTok := makeFakeJWT(map[string]any{"sub": "u-42", "email": "u42@example.com"})
	normRes, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeSSO,
		CredentialsJson: `{"access_token":"  tok-1  ","id_token":"` + idTok + `","sso_token":"secret-cookie","expires_at":"1800000000"}`,
		SettingsJson:    `{"base_url":"  HTTPS://API.X.AI/v1/  ","client_version":" 1.2.3 ","client_identifier":" custom-cli "}`,
	})
	if err != nil || len(normRes.GetErrors()) > 0 {
		t.Fatalf("unexpected validation error: %+v err=%v", normRes, err)
	}
	if strings.Contains(normRes.GetNormalizedCredentialsJson(), "sso_token") {
		t.Fatalf("sso_token must be stripped from persisted credentials: %s", normRes.GetNormalizedCredentialsJson())
	}
	var normCreds, normSettings map[string]any
	if err := json.Unmarshal([]byte(normRes.GetNormalizedCredentialsJson()), &normCreds); err != nil {
		t.Fatalf("unmarshal NormalizedCredentialsJson: %v", err)
	}
	if err := json.Unmarshal([]byte(normRes.GetNormalizedSettingsJson()), &normSettings); err != nil {
		t.Fatalf("unmarshal NormalizedSettingsJson: %v", err)
	}
	if normCreds["access_token"] != "tok-1" || normCreds["email"] != "u42@example.com" || normCreds["expires_at"] != float64(1800000000) {
		t.Fatalf("unexpected NormalizedCredentialsJson: %+v", normCreds)
	}
	if normSettings["base_url"] != "https://API.X.AI/v1" || normSettings["client_version"] != "1.2.3" || normSettings["client_identifier"] != "custom-cli" {
		t.Fatalf("unexpected NormalizedSettingsJson: %+v", normSettings)
	}

	// Invalid base_url in SettingsJson (query string, userinfo, non-http) is rejected.
	for _, badURL := range []string{"https://api.x.ai/v1?foo=1", "https://user:pass@api.x.ai/v1", "ftp://api.x.ai"} {
		badRes, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeAPIKey,
			CredentialsJson: `{"api_key":"xai-1"}`,
			SettingsJson:    `{"base_url":"` + badURL + `"}`,
		})
		if err != nil || len(badRes.GetErrors()) != 1 || badRes.GetErrors()[0].GetField() != "base_url" {
			t.Fatalf("expected base_url format error for %q, got %+v err=%v", badURL, badRes, err)
		}
	}

	// Control characters in SettingsJson identity headers are rejected.
	badHdr, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"access_token":"at-1"}`,
		SettingsJson:    "{\"user_agent\":\"bad\\nua\"}",
	})
	if err != nil || len(badHdr.GetErrors()) != 1 || badHdr.GetErrors()[0].GetField() != "user_agent" {
		t.Fatalf("expected user_agent control-char error, got %+v err=%v", badHdr, err)
	}

	// Plugin-level ValidateSettings rejects base_url and validates identity fields.
	if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"base_url":"https://api.x.ai/v1"}`)}); err == nil {
		t.Fatal("expected plugin-level base_url to be rejected as unknown setting")
	}
	if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage("{\"client_version\":\"1.0\\r\\n\"}")}); err == nil {
		t.Fatal("expected plugin-level control char in client_version to be rejected")
	}
	if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"client_version":"1.0.46","client_identifier":"grok-shell"}`)}); err != nil {
		t.Fatalf("unexpected ValidateSettings error: %v", err)
	}
}

func TestBuildUpstreamAllProtocols(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	oauthAcc := &pluginv1.Account{
		Id:              10,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-123","user_id":"u-99"}`,
	}
	apiAcc := &pluginv1.Account{
		Id:              11,
		Type:            TypeAPIKey,
		CredentialsJson: `{"api_key":"xai-key"}`,
	}

	cases := []struct {
		name     string
		acc      *pluginv1.Account
		proto    string
		params   map[string]string
		wantURL  string
		wantMeth string
		wantCLI  bool
	}{
		{"responses oauth", oauthAcc, ProtocolResponses, nil, DefaultCLIBaseURL + "/responses", http.MethodPost, true},
		{"chat apikey", apiAcc, ProtocolChat, nil, DefaultAPIBaseURL + "/chat/completions", http.MethodPost, false},
		{"images gen", oauthAcc, ProtocolImages, nil, DefaultCLIBaseURL + "/images/generations", http.MethodPost, true},
		{"images edit", apiAcc, ProtocolImagesEdit, nil, DefaultAPIBaseURL + "/images/edits", http.MethodPost, false},
		{"videos gen", oauthAcc, ProtocolVideosGenerations, nil, DefaultCLIBaseURL + "/videos/generations", http.MethodPost, true},
		{"videos edits", oauthAcc, ProtocolVideosEdits, nil, DefaultCLIBaseURL + "/videos/edits", http.MethodPost, true},
		{"videos extensions", apiAcc, ProtocolVideosExtensions, nil, DefaultAPIBaseURL + "/videos/extensions", http.MethodPost, false},
		{"videos status", oauthAcc, ProtocolVideosStatus, map[string]string{"id": "vid_1"}, DefaultCLIBaseURL + "/videos/vid_1", http.MethodGet, true},
		{"audio tts", apiAcc, ProtocolAudioTTS, nil, DefaultAPIBaseURL + "/tts", http.MethodPost, false},
		{"audio stt", oauthAcc, ProtocolAudioSTT, nil, DefaultCLIBaseURL + "/stt", http.MethodPost, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
				Account: tc.acc,
				Meta: &pluginv1.RequestMeta{
					Protocol:   tc.proto,
					PathParams: tc.params,
				},
				Body: []byte(`{"model":"grok-4.6"}`),
			})
			if err != nil {
				t.Fatalf("BuildUpstream failed: %v", err)
			}
			if up.GetMethod() != tc.wantMeth || up.GetUrl() != tc.wantURL {
				t.Fatalf("got %s %s, want %s %s", up.GetMethod(), up.GetUrl(), tc.wantMeth, tc.wantURL)
			}
			if up.GetHeaders()["x-grok-client-version"] != OfficialCLIVersion || up.GetHeaders()["x-grok-client-mode"] != OfficialClientMode {
				t.Fatalf("missing grok-client headers: %v", up.GetHeaders())
			}
			hasProxyAuth := up.GetHeaders()["x-xai-token-auth"] == OfficialTokenAuth &&
				up.GetHeaders()["x-authenticateresponse"] == OfficialAuthResp
			if hasProxyAuth != tc.wantCLI {
				t.Fatalf("CLI proxy auth headers mismatch: got %v want %v headers=%v", hasProxyAuth, tc.wantCLI, up.GetHeaders())
			}
		})
	}
}

func TestBuildRefreshAndParse(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err := p.BuildRefreshRequest(context.Background(), &pluginv1.BuildRefreshRequestRequest{
		Account: &pluginv1.Account{
			Id:              1,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"old","refresh_token":"rt-1"}`,
			SettingsJson:    `{"client_version":"1.2.0","client_identifier":"custom-ident","user_agent":"custom-ua/1.2.0"}`,
		},
	})
	if err != nil {
		t.Fatalf("BuildRefreshRequest: %v", err)
	}
	if req.GetUrl() != DefaultAuthBase+"/oauth2/token" {
		t.Fatalf("unexpected refresh URL: %s", req.GetUrl())
	}
	if req.GetHeaders()["x-grok-client-version"] != "1.2.0" ||
		req.GetHeaders()["x-grok-client-identifier"] != "custom-ident" ||
		req.GetHeaders()["user-agent"] != "custom-ua/1.2.0" {
		t.Fatalf("expected SettingsJson identity headers on refresh request, got %v", req.GetHeaders())
	}

	res, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 200,
		Body:   []byte(`{"access_token":"new-at","refresh_token":"new-rt","expires_in":3600}`),
	})
	if err != nil {
		t.Fatalf("ParseRefreshResponse: %v", err)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(res.GetCredentialsPatchJson()), &patch); err != nil {
		t.Fatal(err)
	}
	if patch["access_token"] != "new-at" || patch["refresh_token"] != "new-rt" {
		t.Fatalf("unexpected refresh patch: %+v", patch)
	}
}

func TestMergeBillingJSON(t *testing.T) {
	w := []byte(`{"config":{"creditUsagePercent":18.5,"prepaidBalance":{"val":"10.5"},"onDemandCap":{"val":5000},"onDemandUsed":{},"currentPeriod":{"type":"weekly"}}}`)
	m := []byte(`{"config":{"monthlyLimit":{"val":150000},"used":{}}}`)
	out := mergeBillingJSON(200, w, 200, m)
	if out["plan"] != "SuperGrok Heavy" {
		t.Fatalf("expected SuperGrok Heavy, got %v", out["plan"])
	}
	if out["usage_percent"] != 18.5 || out["prepaid_balance"] != 10.5 || out["used_cents"] != 0.0 || out["on_demand_cap"] != 5000.0 || out["on_demand_used"] != 0.0 {
		t.Fatalf("unexpected merged billing fields: %+v", out)
	}
}

func TestSettingsJsonAndCLIProxyScoping(t *testing.T) {
	// Custom test endpoints with distinct CLIBase vs APIBase must also match isCLIProxyTarget for OAuth accounts!
	p, err := NewWithEndpoints(Endpoints{
		Auth:     "http://127.0.0.1:18080/auth",
		Accounts: "http://127.0.0.1:18080/accounts",
		CLIBase:  "http://127.0.0.1:18081/v1",
		APIBase:  "http://127.0.0.1:18082/v1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	testRes, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account: &pluginv1.Account{
			Id:              77,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-test","user_id":"u-77"}`,
			SettingsJson:    `{"client_version":"1.0.99","client_identifier":"grok-custom","user_agent":"grok-custom/1.0.99"}`,
		},
		Model: "grok-4.6",
	})
	if err != nil {
		t.Fatalf("BuildTestRequest: %v", err)
	}
	if testRes.GetUrl() != "http://127.0.0.1:18081/v1/responses" {
		t.Fatalf("unexpected BuildTestRequest URL: %s", testRes.GetUrl())
	}
	for _, hdr := range []string{"x-grok-conv-id", "x-grok-session-id", "x-grok-agent-id", "x-grok-req-id", "x-grok-model-override", "x-authenticateresponse", "x-xai-token-auth"} {
		if testRes.GetHeaders()[hdr] == "" {
			t.Fatalf("BuildTestRequest missing header %q: %v", hdr, testRes.GetHeaders())
		}
	}
	if testRes.GetHeaders()["x-grok-client-version"] != "1.0.99" ||
		testRes.GetHeaders()["x-grok-client-identifier"] != "grok-custom" ||
		testRes.GetHeaders()["user-agent"] != "grok-custom/1.0.99" {
		t.Fatalf("SettingsJson identity overrides ignored: %v", testRes.GetHeaders())
	}

	// OAuth account explicitly pointing to api.x.ai via SettingsJson must NOT receive cli-chat-proxy auth headers.
	directUp, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Account: &pluginv1.Account{
			Id:              78,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-direct"}`,
			SettingsJson:    `{"base_url":"https://api.x.ai/v1"}`,
		},
		Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6"},
		Body: []byte(`{"model":"grok-4.6","input":"hi"}`),
	})
	if err != nil {
		t.Fatalf("BuildUpstream direct api.x.ai: %v", err)
	}
	if directUp.GetUrl() != "https://api.x.ai/v1/responses" {
		t.Fatalf("SettingsJson base_url ignored: got %s", directUp.GetUrl())
	}
	if directUp.GetHeaders()["x-xai-token-auth"] != "" || directUp.GetHeaders()["x-authenticateresponse"] != "" {
		t.Fatalf("proxy-only headers leaked to api.x.ai: %v", directUp.GetHeaders())
	}
	if !strings.Contains(string(directUp.GetBody()), `"store":false`) {
		t.Fatalf("expected default store:false on /responses body, got %s", string(directUp.GetBody()))
	}

	// grok_apikey account NEVER attaches x-xai-token-auth or x-authenticateresponse even if custom base_url points to cli-chat-proxy.
	apiKeyUp, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Account: &pluginv1.Account{
			Id:              79,
			Type:            TypeAPIKey,
			CredentialsJson: `{"api_key":"xai-secret"}`,
			SettingsJson:    `{"base_url":"https://cli-chat-proxy.grok.com/v1"}`,
		},
		Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6"},
		Body: []byte(`{"model":"grok-4.6","input":"hi"}`),
	})
	if err != nil {
		t.Fatalf("BuildUpstream grok_apikey: %v", err)
	}
	if apiKeyUp.GetHeaders()["x-xai-token-auth"] != "" || apiKeyUp.GetHeaders()["x-authenticateresponse"] != "" {
		t.Fatalf("grok_apikey must never attach CLI proxy auth headers: %v", apiKeyUp.GetHeaders())
	}
}

func TestClassifyErrorOfficialSemantics(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	// 403 content-safety / ZDR block returns to client without disabling account.
	safety403, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		BodyPrefix: []byte(`{"error":{"type":"permission_error","code":"content_policy_violation","message":"Prompt blocked by content safety guidelines"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if safety403.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT ||
		safety403.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED {
		t.Fatalf("403 content safety must not disable account: %+v", safety403)
	}

	// 403 explicit account suspension disables account and fails over.
	suspended403, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		BodyPrefix: []byte(`{"error":{"code":"account_suspended","message":"Your account has been suspended"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if suspended403.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		suspended403.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
		t.Fatalf("403 account_suspended must disable account: %+v", suspended403)
	}

	// 426 Upgrade Required cools down and fails over.
	upgrade426, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusUpgradeRequired,
		BodyPrefix: []byte(`{"detail":"Please upgrade Grok CLI"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if upgrade426.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		upgrade426.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN {
		t.Fatalf("426 must cooldown and failover: %+v", upgrade426)
	}

	// 429 WKE spending-limit extracts code and applies billing cooldown.
	spend429, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusTooManyRequests,
		BodyPrefix: []byte(`{"error":"Team ran out of credits [WKE=personal-team-blocked:spending-limit]"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if spend429.GetClientErrorCode() != "personal-team-blocked:spending-limit" ||
		spend429.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN {
		t.Fatalf("unexpected 429 spending-limit classification: %+v", spend429)
	}
}

func TestDeriveConvIDAndRefreshErrorClassification(t *testing.T) {
	id1 := deriveConvID(10, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	id2 := deriveConvID(10, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	id3 := deriveConvID(11, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	if id1 != id2 || len(id1) != 36 {
		t.Fatalf("expected deterministic UUID, got %q vs %q", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("different accounts must derive distinct conv IDs")
	}

	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 400,
		Body:   []byte(`{"error":"invalid_grant"}`),
	})
	if err != nil || rejected.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED {
		t.Fatalf("expected AUTH_REJECTED for invalid_grant, got %+v err=%v", rejected, err)
	}
	transient, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 503,
		Body:   []byte(`{"error":"temporarily_unavailable"}`),
	})
	if err != nil || transient.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT {
		t.Fatalf("expected TRANSIENT for 503, got %+v err=%v", transient, err)
	}
}

func TestManifestAndLifecycleWithoutExecEnv(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_GROK_CLI", "")

	manifestBytes, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	perms := map[string]manifest.HostPermission{}
	for _, hp := range m.HostPermissions {
		perms[hp.ID] = hp
	}
	if bins, ok := check.StringList(perms["exec"].Scope, "binaries"); !ok || !slices.Equal(bins, []string{"runtimes/{os}-{arch}/sub2api-grok-cli"}) {
		t.Fatalf("exec scope = %v", perms["exec"].Scope)
	}
	if nd, ok := perms["net.direct"]; !ok || len(nd.Scope) != 0 {
		t.Fatalf("net.direct = %+v, ok=%v", nd, ok)
	}
	if _, hasNet := perms["net"]; hasNet {
		t.Fatal("unexpected ordinary net permission on grok_build")
	}

	p, err := New(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	var _ pluginsdk.Initializer = p
	var _ pluginsdk.UpstreamTransportProvider = p
	var _ pluginsdk.HealthChecker = p
	var _ pluginsdk.Shutdowner = p

	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest:      manifestBytes,
		SDK:           []pluginsdk.Option{pluginsdk.WithInfo("grok_build", Version)},
		SkipHandshake: true,
	})
	initResp, err := h.Plugin.InitHost(context.Background(), &pluginv1.InitHostRequest{
		HostBrokerId: pluginsdktest.HostBrokerID,
		NodeId:       "node-1",
		BootId:       "boot-1",
		HostVersion:  "0.1.305",
	})
	if err != nil || !initResp.GetReady() {
		t.Fatalf("InitHost: resp=%v err=%v", initResp, err)
	}
	if initResp.GetUpstreamTransport() != nil || p.UpstreamTransport() != nil {
		t.Fatalf("expected nil UpstreamTransport without exec env, got resp=%v plugin=%v", initResp.GetUpstreamTransport(), p.UpstreamTransport())
	}
	if healthResp, err := h.Plugin.Health(context.Background(), &pluginv1.HealthRequest{}); err != nil || !healthResp.GetHealthy() {
		t.Fatalf("Health: resp=%v err=%v", healthResp, err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
