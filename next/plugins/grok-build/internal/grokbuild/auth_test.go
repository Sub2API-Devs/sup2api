package grokbuild

import (
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	oauthStartCall = "POST /api/v1/oauth/grok/start"
	exchangeCall   = "POST /api/v1/oauth/grok/exchange"
	deviceStartCal = "POST /api/v1/oauth/device/start"
	devicePollCall = "POST /api/v1/oauth/device/poll"
	ssoCall        = "POST /api/v1/oauth/sso/convert"
	oauthStarted   = `{"session_id":"s-1","authorize_url":"https://auth.x.ai/oauth2/authorize?x=1","redirect_uri":"http://127.0.0.1:56121/callback","expires_in":1800}`
	deviceStarted  = `{"session_id":"d-1","user_code":"ABCD","verification_uri":"https://auth.x.ai/device","verification_uri_complete":"javascript:alert(1)","interval":5,"expires_in":900}`
	callbackURL    = "http://127.0.0.1:56121/callback?code=c-1&state=st-1"
)

func (h *harness) withTickets() {
	h.Host.ProxyTickets = map[string]*pluginv1.AccountProxy{
		"proxied": {Protocol: "http", Host: "10.0.0.2", Port: 8080},
		"direct":  nil,
	}
}

func TestOAuthOfANewAccount(t *testing.T) {
	h := start(t, nil)
	h.withTickets()
	h.hub.on(oauthStartCall, ok(oauthStarted))
	h.hub.on(exchangeCall, ok(imported))
	got := data(t, h.post("/auth/oauth/start", "proxied", map[string]any{"team": true, "agent_id": testAgentID, "user_agent": ""}))
	if got.Get("session_id").Str != "s-1" {
		t.Fatalf("start = %s", got.Raw)
	}
	wantJSON(t, h.hub.last(oauthStartCall).GetBody(), `{"team":true,"agent_id":"11111111-1111-4111-8111-111111111111","user_agent":"","proxy_url":"http://10.0.0.2:8080"}`)
	exchange := map[string]any{"session_id": "s-1", "callback_url": callbackURL}
	// Another administrator, or another account, cannot finish it.
	wantStatus(t, h.postAs(2, "/auth/oauth/exchange", "", exchange), 403, "forbidden")
	wantStatus(t, h.post("/auth/oauth/exchange", "", map[string]any{"session_id": "s-1", "callback_url": callbackURL, "account_id": 7}), 403, "forbidden")
	got = data(t, h.post("/auth/oauth/exchange", "proxied", exchange))
	wantJSON(t, []byte(got.Get("credentials").Raw), thinCreds)
	if got.Get("account.email").Str != "dev@example.com" {
		t.Errorf("account = %s", got.Raw)
	}
	wantJSON(t, h.hub.last(exchangeCall).GetBody(), `{"session_id":"s-1","code":"c-1","state":"st-1","callback_url":"http://127.0.0.1:56121/callback?code=c-1&state=st-1","proxy_url":"http://10.0.0.2:8080"}`)
	wantStatus(t, h.post("/auth/oauth/exchange", "", exchange), 404, "session_expired")
}

func TestAuthorizeASavedAccountAgain(t *testing.T) {
	h := start(t, nil)
	h.withTickets()
	h.account(7, thinCreds, `{}`)
	h.hub.on(oauthStartCall, ok(oauthStarted))
	data(t, h.post("/auth/oauth/start", "direct", map[string]any{"account_id": 7}))
	wantJSON(t, h.hub.last(oauthStartCall).GetBody(), `{"team":false,"account_id":12,"account_api_key":"gkh_ak_test_account_key","clear_proxy":true}`)

	// The hub lost the account: a new one, also when the flow is finished.
	h.hub.on(oauthStartCall, refused(404, "account_not_found"), ok(oauthStarted))
	h.hub.on(exchangeCall, ok(imported))
	data(t, h.post("/auth/oauth/start", "", map[string]any{"account_id": 7}))
	// The agent_id keeps the hub from taking another account of the same login.
	wantJSON(t, h.hub.last(oauthStartCall).GetBody(), `{"team":false,"name":"acct","agent_id":"`+accountAgentID(7)+`","upsert_by_identity":true}`)
	data(t, h.post("/auth/oauth/exchange", "", map[string]any{"account_id": 7, "session_id": "s-1", "callback_url": callbackURL}))
	sent := gjson.ParseBytes(h.hub.last(exchangeCall).GetBody())
	if sent.Get("account_api_key").Exists() || sent.Get("account_id").Exists() || sent.Get("name").Str != "acct" || !sent.Get("upsert_by_identity").Bool() {
		t.Errorf("exchange = %s", sent.Raw)
	}
	if _, found, _ := h.p.hub.Bindings.Load(t.Context(), 7); found {
		t.Error("authorizing bound the account before it was saved")
	}
}

func TestAuthorizeALegacyAccountKeepsItsParameters(t *testing.T) {
	h := start(t, nil)
	h.account(7, legacyCreds, `{"base_url":"https://api.x.ai/v1","client_version":"1.0.45"}`)
	h.hub.on(ssoCall, ok(imported))
	data(t, h.post("/auth/sso/convert", "", map[string]any{"account_id": 7, "sso_token": "sso=abc", "client_version": "1.0.46"}))
	wantJSON(t, h.hub.last(ssoCall).GetBody(), `{"sso_token":"sso=abc","name":"acct","agent_id":"11111111-1111-4111-8111-111111111111","base_url":"https://api.x.ai/v1","client_version":"1.0.46","upsert_by_identity":true}`)
}

// A second account of one xAI login must not end up sharing the hub's account of the first.
func TestANewAccountIsNeverMergedIntoAnother(t *testing.T) {
	h := start(t, nil)
	h.hub.on(oauthStartCall, ok(oauthStarted))
	h.hub.on(exchangeCall, ok(imported))
	h.hub.on(deviceStartCal, ok(deviceStarted))
	h.hub.on(ssoCall, ok(imported))
	data(t, h.post("/auth/oauth/start", "", map[string]any{"account_id": 0, "agent_id": testAgentID}))
	data(t, h.post("/auth/oauth/exchange", "", map[string]any{"account_id": 0, "agent_id": testAgentID, "session_id": "s-1", "callback_url": callbackURL}))
	data(t, h.post("/auth/device/start", "", map[string]any{"account_id": 0, "agent_id": testAgentID}))
	data(t, h.post("/auth/sso/convert", "", map[string]any{"account_id": 0, "agent_id": testAgentID, "sso_token": "x"}))
	for _, call := range []string{oauthStartCall, exchangeCall, deviceStartCal, ssoCall} {
		sent := gjson.ParseBytes(h.hub.last(call).GetBody())
		if sent.Get("upsert_by_identity").Exists() || sent.Get("agent_id").Str != testAgentID {
			t.Errorf("%s = %s", call, sent.Raw)
		}
	}
}

// Nobody saves the form after the first authorization: the second one must find the account that one made.
func TestAuthorizeAnUnsavedAccountTwice(t *testing.T) {
	for name, creds := range map[string]string{"legacy": `{"access_token":"a","refresh_token":"b"}`, "deleted on the hub": thinCreds} {
		t.Run(name, func(t *testing.T) {
			h := start(t, nil)
			h.account(7, creds, `{}`)
			h.hub.on(exchangeCall, ok(imported))
			for range 2 {
				h.hub.on(oauthStartCall, ok(oauthStarted))
				if name != "legacy" {
					h.hub.on(oauthStartCall, refused(404, "account_not_found"), ok(oauthStarted))
				}
				data(t, h.post("/auth/oauth/start", "", map[string]any{"account_id": 7}))
				got := data(t, h.post("/auth/oauth/exchange", "", map[string]any{"account_id": 7, "session_id": "s-1", "callback_url": callbackURL}))
				wantJSON(t, []byte(got.Get("credentials").Raw), thinCreds)
				sent := gjson.ParseBytes(h.hub.last(exchangeCall).GetBody())
				if !sent.Get("upsert_by_identity").Bool() || sent.Get("agent_id").Str != accountAgentID(7) {
					t.Errorf("exchange = %s", sent.Raw)
				}
			}
		})
	}
}

// The first authorization went through a proxy and nobody saved it. The second one names none: the hub must not keep
// the proxy on the account it updates.
func TestAuthorizeAnUnsavedAccountWithoutItsFormerProxy(t *testing.T) {
	for name, creds := range map[string]string{"legacy": legacyCreds, "deleted on the hub": thinCreds} {
		t.Run(name, func(t *testing.T) {
			h := start(t, nil)
			h.withTickets()
			h.account(7, creds, `{}`)
			convert := func(account int64, ticket string) gjson.Result {
				h.hub.on(ssoCall, ok(imported))
				if name != "legacy" {
					h.hub.on(ssoCall, refused(404, "account_not_found"), ok(imported))
				}
				data(t, h.post("/auth/sso/convert", ticket, map[string]any{"account_id": account, "sso_token": "x"}))
				return gjson.ParseBytes(h.hub.last(ssoCall).GetBody())
			}
			if sent := convert(7, "proxied"); sent.Get("proxy_url").Str != "http://10.0.0.2:8080" || sent.Get("clear_proxy").Exists() {
				t.Errorf("with a proxy: %s", sent.Raw)
			}
			if sent := convert(7, "direct"); !sent.Get("clear_proxy").Bool() || sent.Get("proxy_url").Exists() || !sent.Get("upsert_by_identity").Bool() || !sent.Get("agent_id").Exists() {
				t.Errorf("without a proxy: %s", sent.Raw)
			}
			// No ticket says nothing about the proxy.
			if sent := convert(7, ""); sent.Get("clear_proxy").Exists() {
				t.Errorf("without a ticket: %s", sent.Raw)
			}
		})
	}
	h := start(t, nil)
	h.withTickets()
	h.hub.on(ssoCall, ok(imported))
	data(t, h.post("/auth/sso/convert", "direct", map[string]any{"sso_token": "x"}))
	wantJSON(t, h.hub.last(ssoCall).GetBody(), `{"sso_token":"x"}`)
}

func TestAuthorizationRefuses(t *testing.T) {
	h := start(t, nil)
	h.withTickets()
	h.hub.on(ssoCall, hubReply{status: 401, body: `{"error":{"code":"sso_rejected","message":"cookie abcdef refused"}}`})
	h.account(9, thinCreds, `{}`)
	h.Host.AccountScope = func(int64, string, []int64) (bool, []int64, error) { return false, nil, nil }
	for name, tc := range map[string]struct {
		body   map[string]any
		ticket string
		status int32
		code   string
	}{
		"plain proxy":     {map[string]any{"proxy_url": "http://u:p@x:1"}, "", 400, "proxy_ticket_required"},
		"ticket in body":  {map[string]any{"proxy_ticket": "proxied"}, "", 400, "proxy_ticket_required"},
		"unknown ticket":  {map[string]any{}, "nope", 400, "invalid_proxy_ticket"},
		"no key":          {map[string]any{"remote_account_id": 12}, "", 403, "account_key_required"},
		"foreign account": {map[string]any{"account_id": 9}, "", 404, "not_found"},
		"agent id":        {map[string]any{"agent_id": "x"}, "", 400, "invalid_argument"},
		"rejected cookie": {map[string]any{}, "", 400, "sso_rejected"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.body["sso_token"] = "abcdef"
			resp := h.post("/auth/sso/convert", tc.ticket, tc.body)
			wantStatus(t, resp, tc.status, tc.code)
			if strings.Contains(string(resp.GetBody()), "abcdef") {
				t.Errorf("the cookie is in the answer: %s", resp.GetBody())
			}
		})
	}
	off := start(t, map[string]any{"hub_base_url": testHubURL})
	wantStatus(t, off.post("/auth/oauth/start", "", nil), 400, "hub_key_not_configured")
}

func TestDeviceFlow(t *testing.T) {
	h := start(t, nil)
	h.hub.on(deviceStartCal, ok(deviceStarted))
	h.hub.on(devicePollCall, ok(`{"status":"pending","interval":10}`), hubReply{status: 502, body: `{}`},
		ok(`{"status":"done",`+imported[1:]))
	got := data(t, h.post("/auth/device/start", "", nil))
	if got.Get("user_code").Str != "ABCD" || got.Get("verification_uri_complete").Exists() {
		t.Fatalf("start = %s", got.Raw)
	}
	poll := map[string]any{"session_id": "d-1"}
	if got := data(t, h.post("/auth/device/poll", "", poll)); got.Get("status").Str != "pending" || got.Get("interval").Int() != 10 {
		t.Fatalf("poll = %s", got.Raw)
	}
	if got := data(t, h.post("/auth/device/poll", "", poll)); got.Get("status").Str != "pending" {
		t.Fatalf("poll while the hub is away = %s", got.Raw)
	}
	got = data(t, h.post("/auth/device/poll", "", poll))
	if got.Get("status").Str != "done" {
		t.Fatalf("poll = %s", got.Raw)
	}
	wantJSON(t, []byte(got.Get("credentials").Raw), thinCreds)
	wantStatus(t, h.post("/auth/device/poll", "", poll), 404, "session_expired")

	const reason = "The device was not authorized / 设备码授权失败: HTTP 400: access_denied"
	for answer, want := range map[string][2]string{
		`{"status":"expired"}`:                          {"expired", "the device code expired; start again / 设备码已过期，请重新开始"},
		`{"status":"error"}`:                            {"denied", "the authorization was denied / 授权被拒绝"},
		`{"status":"error","message":"` + reason + `"}`: {"denied", reason}, // what grok-hub answers
		`{"status":"denied"}`:                           {"denied", "the authorization was denied / 授权被拒绝"},
	} {
		h.hub.on(devicePollCall, ok(answer))
		data(t, h.post("/auth/device/start", "", nil))
		if got := data(t, h.post("/auth/device/poll", "", poll)); got.Get("status").Str != want[0] || got.Get("message").Str != want[1] {
			t.Fatalf("poll %s = %s", answer, got.Raw)
		}
		wantStatus(t, h.post("/auth/device/poll", "", poll), 404, "session_expired")
	}
}

func TestDevicePollRunsOnce(t *testing.T) {
	h := start(t, nil)
	h.hub.on(deviceStartCal, ok(deviceStarted))
	data(t, h.post("/auth/device/start", "", nil))
	lock, held, err := h.p.host().Locks().TryAcquire(t.Context(), subhubclient.PollLockName("d-1"), time.Minute)
	if err != nil || !held {
		t.Fatal(held, err)
	}
	if got := data(t, h.post("/auth/device/poll", "", map[string]any{"session_id": "d-1"})); got.Get("status").Str != "pending" {
		t.Fatalf("poll = %s", got.Raw)
	}
	_ = lock.Release(t.Context())
}

func TestExchangeNeedsCodeAndState(t *testing.T) {
	h := start(t, nil)
	h.hub.on(oauthStartCall, ok(oauthStarted))
	h.hub.on(exchangeCall, ok(imported))
	data(t, h.post("/auth/oauth/start", "", nil))
	for callback, code := range map[string]string{
		"": "invalid_argument", "http://x/cb?code=c": "invalid_argument", "http://x/cb?error=access_denied&state=": "access_denied",
		"http://x/cb?error=x&error_description=y": "authorization_failed",
	} {
		wantStatus(t, h.post("/auth/oauth/exchange", "", map[string]any{"session_id": "s-1", "callback_url": callback}), 400, code)
	}
	data(t, h.post("/auth/oauth/exchange", "", map[string]any{"session_id": "s-1", "code": " c ", "state": "s"}))
	wantJSON(t, h.hub.last(exchangeCall).GetBody(), `{"session_id":"s-1","code":"c","state":"s"}`)
}

func TestKeyVerify(t *testing.T) {
	h := start(t, map[string]any{"hub_base_url": testHubURL}) // no management key needed
	h.hub.on(getSelf, ok(selfData), refused(403, "account_banned"))
	got := data(t, h.post("/auth/key/verify", "", map[string]any{"account_api_key": testAcctKey}))
	wantJSON(t, []byte(got.Get("credentials").Raw), thinCreds)
	if strings.Contains(got.Raw, "never-shown") {
		t.Errorf("tokens in the answer: %s", got.Raw)
	}
	wantStatus(t, h.post("/auth/key/verify", "", map[string]any{"account_api_key": testAcctKey}), 400, "invalid_account_key")
	wantStatus(t, h.post("/auth/key/verify", "", map[string]any{"account_api_key": "******"}), 400, "invalid_argument")
	wantStatus(t, h.post("/auth/key/verify", "", map[string]any{"account_api_key": testAdminKey}), 400, "invalid_argument")
}
