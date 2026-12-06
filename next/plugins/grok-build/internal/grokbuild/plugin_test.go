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
	"time"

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

	// Removed grok_apikey account type is rejected cleanly as unsupported.
	removedAPIKey, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     "grok_apikey",
		CredentialsJson: `{"api_key":"xai-1"}`,
	})
	if err != nil || len(removedAPIKey.GetErrors()) != 1 || removedAPIKey.GetErrors()[0].GetCode() != "unsupported" {
		t.Fatalf("expected grok_apikey unsupported error, got %+v err=%v", removedAPIKey, err)
	}

	// Unknown keys rejected via form.Only.
	unknownOAuth, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"access_token":"at-1","extra_unknown":"x"}`,
	})
	if err != nil || len(unknownOAuth.GetErrors()) != 1 || unknownOAuth.GetErrors()[0].GetCode() != "unknown" {
		t.Fatalf("expected unknown field error on grok_oauth, got %+v err=%v", unknownOAuth, err)
	}

	// SettingsJson base_url is normalized, sso_token stripped, and a UUIDv4 agent_id generated when absent!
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
	genAgent, _ := normCreds["agent_id"].(string)
	if normCreds["access_token"] != "tok-1" || normCreds["email"] != "u42@example.com" || normCreds["expires_at"] != float64(1800000000) || !isUUIDv4(genAgent) {
		t.Fatalf("unexpected NormalizedCredentialsJson: %+v", normCreds)
	}
	if normSettings["base_url"] != "https://API.X.AI/v1" || normSettings["client_version"] != "1.2.3" || normSettings["client_identifier"] != "custom-cli" {
		t.Fatalf("unexpected NormalizedSettingsJson: %+v", normSettings)
	}

	// Existing valid UUIDv4 agent_id is preserved; invalid agent_id is rejected.
	const fixedAgent = "550e8400-e29b-41d4-a716-446655440000"
	keptRes, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"access_token":"at-1","agent_id":"` + fixedAgent + `"}`,
	})
	if err != nil || len(keptRes.GetErrors()) > 0 {
		t.Fatalf("expected valid agent_id to pass: %+v err=%v", keptRes, err)
	}
	var keptCreds map[string]any
	_ = json.Unmarshal([]byte(keptRes.GetNormalizedCredentialsJson()), &keptCreds)
	if keptCreds != nil && keptCreds["agent_id"] != fixedAgent {
		t.Fatalf("agent_id overwritten: %+v", keptCreds)
	}

	badAgentRes, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"access_token":"at-1","agent_id":"not-a-uuid"}`,
	})
	if err != nil || len(badAgentRes.GetErrors()) != 1 || badAgentRes.GetErrors()[0].GetField() != "agent_id" {
		t.Fatalf("expected agent_id validation error, got %+v err=%v", badAgentRes, err)
	}

	// Invalid base_url in SettingsJson (query string, userinfo, non-http) is rejected.
	for _, badURL := range []string{"https://api.x.ai/v1?foo=1", "https://user:pass@api.x.ai/v1", "ftp://api.x.ai"} {
		badRes, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeOAuth,
			CredentialsJson: `{"access_token":"at-1"}`,
			SettingsJson:    `{"base_url":"` + badURL + `"}`,
		})
		if err != nil || len(badRes.GetErrors()) != 1 || badRes.GetErrors()[0].GetField() != "base_url" {
			t.Fatalf("expected base_url format error for %q, got %+v err=%v", badURL, badRes, err)
		}
	}

	// Control characters in SettingsJson identity headers AND user_id are rejected.
	for _, tc := range []struct {
		creds, settings, field string
	}{
		{`{"access_token":"at-1"}`, `{"user_agent":"bad\nua"}`, "user_agent"},
		{`{"access_token":"at-1","user_id":"bad\ruid"}`, `{}`, "user_id"},
	} {
		badHdr, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeOAuth,
			CredentialsJson: tc.creds,
			SettingsJson:    tc.settings,
		})
		if err != nil || len(badHdr.GetErrors()) != 1 || badHdr.GetErrors()[0].GetField() != tc.field {
			t.Fatalf("expected %s control-char error, got %+v err=%v", tc.field, badHdr, err)
		}
	}

	// defaultUserAgent matches grok-cli/src/env_info.rs (uses clientVer on both tokens).
	uaCustom := defaultUserAgent("grok-pager", "1.2.9")
	if !strings.HasPrefix(uaCustom, "grok-pager/1.2.9 grok-shell/1.2.9 (") {
		t.Fatalf("defaultUserAgent mismatch: %q", uaCustom)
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
	for _, bad := range []string{
		`{"session_pool_size":-1}`,
		`{"session_pool_size":65}`,
		`{"session_pool_size":1.5}`,
		`{"session_ttl_minutes":4}`,
		`{"session_ttl_minutes":1441}`,
	} {
		if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage(bad)}); err == nil {
			t.Fatalf("expected invalid pool settings %s to be rejected", bad)
		}
	}
	if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"session_pool_size":0,"session_ttl_minutes":5}`)}); err != nil {
		t.Fatalf("unexpected ValidateSettings error on valid min pool: %v", err)
	}
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"session_pool_size":8,"session_ttl_minutes":120}`)}); err != nil {
		t.Fatalf("Configure custom pool settings: %v", err)
	}
	if sz, ttl := p.settings.Load().sessionPoolValues(); sz != 8 || ttl != 120 {
		t.Fatalf("custom sessionPoolValues = (%d, %d), want (8, 120)", sz, ttl)
	}
	upPool, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Account: &pluginv1.Account{Id: 10, Type: TypeOAuth, CredentialsJson: `{"access_token":"at-10"}`},
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6"},
		Body:    []byte(`{"model":"grok-4.6","input":"hi"}`),
	})
	if err != nil {
		t.Fatalf("BuildUpstream custom pool: %v", err)
	}
	if upPool.GetHeaders()["x-sub2api-grok-pool-size"] != "8" || upPool.GetHeaders()["x-sub2api-grok-pool-ttl-min"] != "120" {
		t.Fatalf("missing bridge pool headers: %v", upPool.GetHeaders())
	}
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"session_pool_size":0}`)}); err != nil {
		t.Fatalf("Configure disabled pool: %v", err)
	}
	if sz, ttl := p.settings.Load().sessionPoolValues(); sz != 0 || ttl != 240 {
		t.Fatalf("disabled sessionPoolValues = (%d, %d), want (0, 240)", sz, ttl)
	}
}

func TestBuildUpstreamAllProtocolsAndAcceptHeaders(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	oauthAcc := &pluginv1.Account{
		Id:              10,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-123","user_id":"u-99","agent_id":"11111111-1111-4111-8111-111111111111"}`,
	}
	directAcc := &pluginv1.Account{
		Id:              11,
		Type:            TypeDevice,
		CredentialsJson: `{"access_token":"at-direct"}`,
		SettingsJson:    `{"base_url":"https://api.x.ai/v1"}`,
	}

	cases := []struct {
		name            string
		acc             *pluginv1.Account
		proto, endpoint string
		stream          bool
		body            string
		params          map[string]string
		wantURL         string
		wantMeth        string
		wantCLI         bool
		wantAccept      string
	}{
		{"responses oauth", oauthAcc, ProtocolResponses, "", true, `{"model":"grok-4.6","stream":true}`, nil, DefaultCLIBaseURL + "/responses", http.MethodPost, true, "text/event-stream"},
		{"chat direct", directAcc, ProtocolChat, "", false, `{"model":"grok-4.6"}`, nil, "https://api.x.ai/v1/chat/completions", http.MethodPost, false, ""},
		{"images gen non-stream", oauthAcc, ProtocolImages, "images_generations", false, `{"model":"grok-imagine-image"}`, nil, DefaultCLIBaseURL + "/images/generations", http.MethodPost, true, "application/json"},
		{"images gen stream", oauthAcc, ProtocolImages, "images_generations", true, `{"model":"grok-imagine-image","stream":true}`, nil, DefaultCLIBaseURL + "/images/generations", http.MethodPost, true, "text/event-stream"},
		{"images edit non-stream", directAcc, ProtocolImages, "images_edits", false, `{"model":"grok-imagine-image"}`, nil, "https://api.x.ai/v1/images/edits", http.MethodPost, false, "application/json"},
		{"images edit stream", oauthAcc, ProtocolImages, "images_edits", true, `{"model":"grok-imagine-image","stream":true}`, nil, DefaultCLIBaseURL + "/images/edits", http.MethodPost, true, "text/event-stream"},
		{"videos gen", oauthAcc, ProtocolVideosGenerations, "", false, `{"model":"grok-imagine-video"}`, nil, DefaultCLIBaseURL + "/videos/generations", http.MethodPost, true, "application/json"},
		{"videos edits", oauthAcc, ProtocolVideosEdits, "", false, `{"model":"grok-imagine-video"}`, nil, DefaultCLIBaseURL + "/videos/edits", http.MethodPost, true, "application/json"},
		{"videos extensions", directAcc, ProtocolVideosExtensions, "", false, `{"model":"grok-imagine-video"}`, nil, "https://api.x.ai/v1/videos/extensions", http.MethodPost, false, "application/json"},
		{"videos status", oauthAcc, ProtocolVideosStatus, "", false, `{}`, map[string]string{"id": "vid_1"}, DefaultCLIBaseURL + "/videos/vid_1", http.MethodGet, true, "application/json"},
		{"audio tts without model", oauthAcc, ProtocolAudioTTS, "", false, `{"input":"hello","voice":"ara"}`, nil, DefaultCLIBaseURL + "/tts", http.MethodPost, true, "application/json, audio/*"},
		{"audio stt", oauthAcc, ProtocolAudioSTT, "", false, `{"audio":"base64"}`, nil, DefaultCLIBaseURL + "/stt", http.MethodPost, true, "application/json"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
				Account: tc.acc,
				Meta: &pluginv1.RequestMeta{Protocol: tc.proto, UpstreamEndpoint: tc.endpoint, Stream: tc.stream,
					Model: "grok-voice", PathParams: tc.params},
				Body: []byte(tc.body),
			})
			if err != nil {
				t.Fatalf("BuildUpstream failed: %v", err)
			}
			if up.GetMethod() != tc.wantMeth || up.GetUrl() != tc.wantURL {
				t.Fatalf("got %s %s, want %s %s", up.GetMethod(), up.GetUrl(), tc.wantMeth, tc.wantURL)
			}
			if up.GetHeaders()["accept"] != tc.wantAccept {
				t.Fatalf("accept = %q, want %q", up.GetHeaders()["accept"], tc.wantAccept)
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

	// ResolveModel returns grok-voice for both audio_tts and audio_stt.
	for _, proto := range []string{ProtocolAudioTTS, ProtocolAudioSTT} {
		rm, err := p.ResolveModel(context.Background(), &pluginv1.ResolveModelRequest{
			Meta: &pluginv1.RequestMeta{Protocol: proto},
		})
		if err != nil || rm.GetModel() != "grok-voice" {
			t.Fatalf("ResolveModel(%s) = %+v, err=%v; want grok-voice", proto, rm, err)
		}
	}
}

func TestAgentSessionAndReqIDAntiCorrelation(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return fixedNow }

	// Account 10 (without stored agent_id) serving 50 downstream API keys MUST emit
	// 1 consistent x-grok-agent-id and 1 consistent x-grok-session-id across all 50 keys,
	// while never colliding on x-grok-req-id even with >4096-byte identical prefixes!
	acc10 := &pluginv1.Account{Id: 10, Type: TypeOAuth, CredentialsJson: `{"access_token":"at-10"}`}
	acc20 := &pluginv1.Account{Id: 20, Type: TypeOAuth, CredentialsJson: `{"access_token":"at-20"}`}
	longPrefix := strings.Repeat("S", 5000)

	seenReqIDs := make(map[string]bool, 50)
	var acc10Agent, acc10Session string
	for keyID := int64(1); keyID <= 50; keyID++ {
		up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
			Account: acc10,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", ApiKeyId: keyID},
			Body:    []byte(`{"model":"grok-4.6","input":"` + longPrefix + `"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		h := up.GetHeaders()
		if keyID == 1 {
			acc10Agent = h["x-grok-agent-id"]
			acc10Session = h["x-grok-session-id"]
			if acc10Agent != accountAgentID(10) || !isUUIDv4(acc10Agent) || !isUUIDv4(acc10Session) {
				t.Fatalf("unexpected acc10 agent/session UUIDs: agent=%q session=%q", acc10Agent, acc10Session)
			}
		} else if h["x-grok-agent-id"] != acc10Agent || h["x-grok-session-id"] != acc10Session {
			t.Fatalf("key %d changed account-scoped agent/session ID: got (%q, %q) want (%q, %q)",
				keyID, h["x-grok-agent-id"], h["x-grok-session-id"], acc10Agent, acc10Session)
		}
		reqID := h["x-grok-req-id"]
		if !isUUIDv4(reqID) || seenReqIDs[reqID] {
			t.Fatalf("duplicate or invalid x-grok-req-id %q on key %d", reqID, keyID)
		}
		seenReqIDs[reqID] = true
	}

	// Account 20 NEVER shares x-grok-agent-id or x-grok-session-id with Account 10!
	up20, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Account: acc20,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", ApiKeyId: 1},
		Body:    []byte(`{"model":"grok-4.6","input":"` + longPrefix + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if up20.GetHeaders()["x-grok-agent-id"] == acc10Agent || up20.GetHeaders()["x-grok-session-id"] == acc10Session {
		t.Fatalf("two Grok accounts shared agent/session ID: acc10=(%q,%q) acc20=%v",
			acc10Agent, acc10Session, up20.GetHeaders())
	}

	// First refresh of acc10 (without stored agent_id) persists accountAgentID(10) so upstream sees zero change!
	refRes, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Account: acc10,
		Status:  200,
		Body:    []byte(`{"access_token":"new-at","refresh_token":"new-rt","expires_in":3600}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(refRes.GetCredentialsPatchJson()), &patch); err != nil {
		t.Fatal(err)
	}
	if patch["agent_id"] != acc10Agent {
		t.Fatalf("refresh patch agent_id = %v, want %q", patch["agent_id"], acc10Agent)
	}

	// Refresh of an account WITH stored agent_id leaves its agent_id untouched!
	accStored := &pluginv1.Account{
		Id:              10,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-10","refresh_token":"rt-10","agent_id":"550e8400-e29b-41d4-a716-446655440000"}`,
	}
	refStored, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Account: accStored,
		Status:  200,
		Body:    []byte(`{"access_token":"new-at","refresh_token":"new-rt","expires_in":3600}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var storedPatch map[string]any
	_ = json.Unmarshal([]byte(refStored.GetCredentialsPatchJson()), &storedPatch)
	if _, overwrote := storedPatch["agent_id"]; overwrote {
		t.Fatalf("refresh must not overwrite existing stored agent_id: %+v", storedPatch)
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
}

func TestMergeBillingJSON(t *testing.T) {
	// Weekly has null period start/end -> falls back cleanly to monthly billingPeriodStart/End!
	w := []byte(`{"config":{"creditUsagePercent":18.5,"prepaidBalance":{"val":"10.5"},"onDemandCap":{"val":5000},"onDemandUsed":{},"currentPeriod":{"type":"weekly","start":null,"end":""}}}`)
	m := []byte(`{"config":{"monthlyLimit":{"val":150000},"used":{},"billingPeriodStart":"2026-11-01","billingPeriodEnd":"2026-12-01"}}`)
	out := mergeBillingJSON(200, w, 200, m)
	if out["plan"] != "SuperGrok Heavy" {
		t.Fatalf("expected SuperGrok Heavy, got %v", out["plan"])
	}
	if out["usage_percent"] != 18.5 || out["prepaid_balance"] != 10.5 || out["used_cents"] != 0.0 ||
		out["on_demand_cap"] != 5000.0 || out["on_demand_used"] != 0.0 ||
		out["period_start"] != "2026-11-01" || out["period_end"] != "2026-12-01" {
		t.Fatalf("unexpected merged billing fields: %+v", out)
	}

	// Non-2xx weekly/monthly error bodies must NOT be parsed into billing summary!
	errOut := mergeBillingJSON(500, w, 403, m)
	if _, hasPlan := errOut["plan"]; hasPlan {
		t.Fatalf("non-2xx monthly body should be ignored: %+v", errOut)
	}
	if _, hasUsage := errOut["usage_percent"]; hasUsage {
		t.Fatalf("non-2xx weekly body should be ignored: %+v", errOut)
	}
}

func TestSettingsJsonAndCLIProxyScoping(t *testing.T) {
	p, err := NewWithEndpoints(Endpoints{
		Auth:     "http://127.0.0.1:18080/auth",
		Accounts: "http://127.0.0.1:18080/accounts",
		CLIBase:  "http://127.0.0.1:18081/v1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	testRes, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account: &pluginv1.Account{
			Id:              77,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-test","user_id":"u-77","agent_id":"550e8400-e29b-41d4-a716-446655440000"}`,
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
	if testRes.GetHeaders()["x-grok-agent-id"] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("expected stored agent_id on BuildTestRequest, got %q", testRes.GetHeaders()["x-grok-agent-id"])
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

	// 403 personal-team-blocked:spending-limit cools down account and fails over cleanly!
	spend403, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		BodyPrefix: []byte(`{"error":"Team ran out of credits [WKE=personal-team-blocked:spending-limit]"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if spend403.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		spend403.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN ||
		spend403.GetClientErrorCode() != "personal-team-blocked:spending-limit" {
		t.Fatalf("403 personal-team-blocked:spending-limit must cooldown and failover: %+v", spend403)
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
