package codex

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestCodexStartAndExchangeThroughCodexHub(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)

	p.host = &reauthHost{
		Host: p.host,
		accounts: map[int64]*pluginv1.Account{
			21: {
				Id:              21,
				Platform:        "openai",
				Type:            TypeOAuth,
				CredentialsJson: `{"account_api_key":"cxh_ak_reauth_21","remote_account_id":210}`,
			},
		},
	}

	hub.on(acctpkg.HubOAuthCodexStartPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Header.Get("Authorization") != "Bearer "+defaultHubAdminKey {
			replyHub(401, `{"error":{"code":"unauthorized"}}`)(w, r, body)
			return
		}
		replyHub(200, `{"data":{"session_id":"cxh-sess-1","authorize_url":"https://auth.openai.com/oauth/authorize?state=st-1&client_id=test"}}`)(w, r, body)
	})

	const customInst = "550e8400-e29b-41d4-a716-446655440000"
	rStart := h.Do("POST", "/auth/codex/start", nil, map[string]any{
		"proxy_url":             "socks5://user:pass@10.0.0.2:1080",
		"originator":            "codex-tui",
		"user_agent":            "codex-tui/0.180.0",
		"installation_id":       customInst,
		"clear_client_identity": true,
		"account_id":            21,
	})
	if rStart.GetStatus() != 200 {
		t.Fatalf("codex start = %d %s", rStart.GetStatus(), rStart.GetBody())
	}
	startSent := hub.lastBody(acctpkg.HubOAuthCodexStartPath)
	if gjson.Get(startSent, "proxy_url").Str != "socks5://user:pass@10.0.0.2:1080" ||
		gjson.Get(startSent, "originator").Str != "codex-tui" ||
		gjson.Get(startSent, "installation_id").Str != customInst ||
		!gjson.Get(startSent, "clear_client_identity").Bool() ||
		gjson.Get(startSent, "account_id").Int() != 210 ||
		gjson.Get(startSent, "account_api_key").Str != "cxh_ak_reauth_21" {
		t.Fatalf("unexpected forwarded start payload: %s", startSent)
	}
	var started CodexStartResponse
	mustData(t, rStart.GetBody(), &started)
	if started.SessionID != "cxh-sess-1" || !strings.Contains(started.AuthorizeURL, "auth.openai.com/oauth/authorize") {
		t.Fatalf("started = %+v", started)
	}

	hub.on(acctpkg.HubOAuthCodexExchangePath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if gjson.GetBytes(body, "session_id").Str != "cxh-sess-1" ||
			!strings.Contains(gjson.GetBytes(body, "callback_url").Str, "code=code-1") {
			replyHub(400, `{"error":{"code":"state_mismatch","message":"state mismatch / 状态不匹配"}}`)(w, r, body)
			return
		}
		replyHub(200, `{
			"data":{
				"account_api_key":"cxh_ak_reauth_21",
				"account":{
					"id":210,
					"email":"plus@example.com",
					"plan_type":"plus",
					"subscription_active_until":"2027-01-15T00:00:00Z",
					"chatgpt_account_id":"acct-plus-210",
					"reset_credits_available":1
				}
			}
		}`)(w, r, body)
	})

	rEx := h.Do("POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "cxh-sess-1",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=code-1&state=st-1.onboarding_entrypoint=life_sciences",
		"account_id":   21,
	})
	if rEx.GetStatus() != 200 {
		t.Fatalf("codex exchange = %d %s", rEx.GetStatus(), rEx.GetBody())
	}
	var exOut CodexExchangeResponse
	mustData(t, rEx.GetBody(), &exOut)
	if exOut.Credentials.AccountAPIKey != "cxh_ak_reauth_21" ||
		exOut.Credentials.RemoteAccountID != 210 ||
		exOut.Credentials.Email != "plus@example.com" ||
		exOut.Credentials.PlanType != "plus" ||
		exOut.Credentials.SubscriptionActiveUntil != "2027-01-15T00:00:00Z" ||
		exOut.Credentials.ChatGPTAccountID != "acct-plus-210" {
		t.Fatalf("exchange credentials = %+v", exOut.Credentials)
	}
	// [BIZ-12] Pre-save /auth/codex/exchange MUST NOT write AccountID-keyed KV caches before Save!
	if counts := p.loadResetCounts(context.Background(), []int64{21}); len(counts) != 0 {
		t.Fatalf("expected NO pre-save reset_count KV write on exchange, got %+v", counts)
	}

	// Invalid installation_id and OAuth callback error pre-checks fail locally with 400 before hitting codex-hub.
	if rBadInst := h.Do("POST", "/auth/codex/start", nil, map[string]any{"installation_id": "not-a-uuid"}); rBadInst.GetStatus() != 400 {
		t.Fatalf("bad installation_id = %d %s", rBadInst.GetStatus(), rBadInst.GetBody())
	}
	rDenied := h.Do("POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "cxh-sess-1",
		"callback_url": "?error=access_denied&error_description=user+declined&state=st-1",
	})
	if rDenied.GetStatus() != 400 || decodeError(t, rDenied).Error.Code != "access_denied" {
		t.Fatalf("access_denied callback = %d %s", rDenied.GetStatus(), rDenied.GetBody())
	}

	// Unconfigured hub_base_url or hub_api_key returns clear 400 flowError.
	stMissingKey := *p.Settings()
	stMissingKey.HubAPIKey = ""
	p.settings.Store(&stMissingKey)
	rNoKey := h.Do("POST", "/auth/codex/start", nil, nil)
	if rNoKey.GetStatus() != 400 || decodeError(t, rNoKey).Error.Code != "hub_key_not_configured" {
		t.Fatalf("missing hub_api_key = %d %s", rNoKey.GetStatus(), rNoKey.GetBody())
	}
}

func TestParseCallback(t *testing.T) {
	for _, tc := range []struct {
		in, code, state, errCode string
	}{
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&scope=openid+profile&state=s1", code: "abc", state: "s1"},
		{in: "  \"http://127.0.0.1:1455/auth/callback?code=abc&amp;state=s1\"\n", code: "abc", state: "s1"},
		{in: "127.0.0.1:1455/auth/callback?state=s1&code=a%2Fb", code: "a/b", state: "s1"},
		{in: "?code=abc&state=s1", code: "abc", state: "s1"},
		{in: "code=abc&state=s1&code=second", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback#code=abc&state=s1", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&state=s1#frag", code: "abc", state: "s1"},
		{in: "<http://127.0.0.1:1455/auth/callback?error=access_denied&state=s1>", state: "s1", errCode: "access_denied"},
	} {
		cb, err := parseCallback(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if cb.Code != tc.code || cb.State != tc.state || cb.Error != tc.errCode {
			t.Errorf("%q = %+v", tc.in, cb)
		}
	}
	for _, in := range []string{"", "   ", "http://127.0.0.1:1455/auth/callback", "http://127.0.0.1:1455/auth/callback?state=s1", "hello world", "%zz=1"} {
		if _, err := parseCallback(in); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}
