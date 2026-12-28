package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// Codex 0.9.0 logins delegate OAuth PKCE, device-code login, and account API
// key verification to the configured single codex-hub endpoint (plugin setting
// hub_base_url, declared in ui.settings.upstreamFields) via ticketless direct
// route fetches, forwarding optional proxy_url and identity hints in the JSON
// payload without creating core proxy records.

// codexDeviceLogin runs the device-code login against /p/codex/auth/device/*
// and returns the resulting credentials (account_api_key = cxh_ak_...).
func codexDeviceLogin(t testing.TB, admin *Session, opts map[string]any) gjson.Result {
	t.Helper()
	start := admin.OK(t, http.MethodPost, "/p/codex/auth/device/start", opts)
	sid, interval := start.Get("session_id").String(), start.Get("interval").Int()
	if sid == "" {
		t.Fatalf("device start missing session_id: %s", start.Raw)
	}
	for {
		time.Sleep(time.Duration(max(interval, 1)) * time.Second)
		pollBody := map[string]any{"session_id": sid}
		for k, v := range opts {
			pollBody[k] = v
		}
		p := admin.OK(t, http.MethodPost, "/p/codex/auth/device/poll", pollBody)
		switch p.Get("status").String() {
		case "pending":
			if n := p.Get("interval").Int(); n > 0 {
				interval = n
			}
		case "done":
			return p.Get("credentials")
		default:
			t.Fatalf("device code poll: %s", p.Raw)
		}
	}
}

// expectHubAuthCalls requires the requests to codex-hub's /api/v1/oauth/* or
// /api/v1/account/* paths since mark to match paths in order.
func expectHubAuthCalls(t testing.TB, m *Mock, mark int64, bearer string, paths ...string) []MockRequest {
	t.Helper()
	wantSet := map[string]bool{}
	for _, p := range paths {
		wantSet[p] = true
	}
	var calls []MockRequest
	for _, r := range m.Since(t, mark) {
		if wantSet[r.Path] {
			calls = append(calls, r)
		}
	}
	if len(calls) != len(paths) {
		t.Fatalf("codex-hub auth requests = %d, want %v: %+v", len(calls), paths, calls)
	}
	for i, r := range calls {
		if r.Path != paths[i] || r.Header("authorization") != "Bearer "+bearer {
			t.Fatalf("codex-hub auth request %d: %s %s auth=%q, want %s Bearer %s",
				i, r.Method, r.Path, r.Header("authorization"), paths[i], bearer)
		}
	}
	return calls
}

// createMockProxy saves the mock as an http proxy record.
func createMockProxy(t testing.TB, e *Env, admin *Session) int64 {
	t.Helper()
	u, err := url.Parse(e.MockInternalURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("mock address %s has no port", e.MockInternalURL)
	}
	id := admin.OK(t, http.MethodPost, "/proxies", map[string]any{
		"name": e.Name("mock-proxy"), "protocol": "http", "host": u.Hostname(), "port": port}).Get("id").Int()
	if id == 0 {
		t.Fatal("POST /proxies returned no id")
	}
	return id
}

var hubDeviceLoginPaths = []string{"/api/v1/oauth/device/start", "/api/v1/oauth/device/poll", "/api/v1/oauth/device/poll"}

// AC 38: codex 0.9.0 authorization routes delegate to codex-hub via ticketless
// direct route fetch (ui.settings.upstreamFields: ["hub_base_url"]), forward
// optional proxy_url without creating core proxy records, reject masked secrets
// on /auth/key/verify, and produce working cxh_ak_... accounts that forward
// through the account's proxy (or directly) and are billed.
func TestAC38_CodexAuthorizationThroughFormProxy(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	e.EnsurePlugin(admin, "codex", "")
	e.ensureCodexHubSettings(admin)
	m := e.Mock()
	cl := &OwnershipCleanup{}
	defer cl.Run(e, admin)
	proxyID := createMockProxy(t, e, admin)
	cl.Proxies = append(cl.Proxies, proxyID)

	cases := []struct {
		name    string
		opts    map[string]any
		account map[string]any
		proxied bool
	}{
		{"saved proxy on account", map[string]any{"proxy_url": e.MockInternalURL}, map[string]any{"proxy_id": proxyID}, true},
		{"pasted proxy url", map[string]any{"proxy_url": e.MockInternalURL}, nil, false},
		{"no proxy", map[string]any{}, map[string]any{}, false},
	}
	for _, c := range cases {
		t.Run("device code/"+c.name, func(t *testing.T) {
			e := e.With(t)
			proxies := IDSet(admin.ListAll(t, "/proxies"))
			mark := m.Mark(t)
			creds := codexDeviceLogin(t, admin, c.opts)
			calls := expectHubAuthCalls(t, m, mark, codexHubAdminKey, hubDeviceLoginPaths...)
			if wantProxy, _ := c.opts["proxy_url"].(string); gjson.Get(calls[0].Body, "proxy_url").String() != wantProxy {
				t.Fatalf("device start proxy_url = %q, want %q: %s", gjson.Get(calls[0].Body, "proxy_url").String(), wantProxy, calls[0].Body)
			}
			sid := gjson.Get(calls[1].Body, "session_id").String()
			ak := creds.Get("account_api_key").String()
			if ak != "cxh_ak_"+sid || creds.Get("chatgpt_account_id").String() != "acct-e2e" {
				t.Fatalf("credentials %s from device poll", creds.Raw)
			}
			if after := IDSet(admin.ListAll(t, "/proxies")); len(after) != len(proxies) {
				t.Fatalf("proxy records %v after the login, %v before", after, proxies)
			}
			if c.account != nil {
				useCodexAccount(t, e, admin, m, cl, creds, c.account, c.proxied)
			}
		})
	}

	t.Run("sign in with codex and direct key verify", func(t *testing.T) {
		e := e.With(t)
		mark := m.Mark(t)
		start := admin.OK(t, http.MethodPost, "/p/codex/auth/codex/start", map[string]any{"proxy_url": e.MockInternalURL})
		authorize, err := url.Parse(start.Get("authorize_url").String())
		if err != nil || authorize.Host == "" {
			t.Fatalf("authorize_url: %s", start.Raw)
		}
		code := "signin-" + e.Name("c")
		callback := "http://localhost:1455/auth/callback?" + url.Values{"code": {code}, "state": {authorize.Query().Get("state")}}.Encode()
		x := admin.OK(t, http.MethodPost, "/p/codex/auth/codex/exchange",
			map[string]any{"session_id": start.Get("session_id").String(), "callback_url": callback, "proxy_url": e.MockInternalURL})
		expectHubAuthCalls(t, m, mark, codexHubAdminKey, "/api/v1/oauth/codex/start", "/api/v1/oauth/codex/exchange")
		wantKey := "cxh_ak_" + code
		if x.Get("credentials.account_api_key").String() != wantKey {
			t.Fatalf("credentials %s, want account_api_key %s", x.Raw, wantKey)
		}

		// Masked secret must be rejected with 400 invalid_argument without upstream call.
		maskedResp := admin.API(t, http.MethodPost, "/p/codex/auth/key/verify", map[string]any{"account_api_key": "******"})
		if maskedResp.Status != http.StatusBadRequest {
			t.Fatalf("masked /auth/key/verify = HTTP %d %s, want 400", maskedResp.Status, maskedResp.String())
		}
		markVerify := m.Mark(t)
		verified := admin.OK(t, http.MethodPost, "/p/codex/auth/key/verify", map[string]any{"account_api_key": wantKey})
		expectHubAuthCalls(t, m, markVerify, wantKey, "/api/v1/account/info")
		if verified.Get("credentials.account_api_key").String() != wantKey || verified.Get("credentials.plan_type").String() != "plus" {
			t.Fatalf("verified credentials: %s", verified.Raw)
		}
	})
}

// useCodexAccount creates a codex_device account with creds and sends one
// request through the gateway: it reaches codex-hub /v1/responses with the
// account_api_key, through the proxy or directly, and is billed.
func useCodexAccount(t *testing.T, e *Env, admin *Session, m *Mock, cl *OwnershipCleanup, creds gjson.Result, account map[string]any, proxied bool) {
	t.Helper()
	ak := creds.Get("account_api_key").String()
	spec := AccountSpec{PluginKey: "codex", Type: "codex_device", Credentials: creds.Value().(map[string]any), Extra: account}
	tn := e.singleAccount(admin, "grp-cxauth", spec, ak, "gpt", fmt.Sprintf("cxauth-%d", nextSeq()))
	cl.Accounts = append(cl.Accounts, tn.Accounts[0].ID)
	mark := m.Mark(t)
	g := responsesCall(e, tn.APIKey, tn.Model, "codex login "+e.Name("p"), false)
	if g.Status != http.StatusOK {
		t.Fatalf("request with the new account: HTTP %d %s", g.Status, g.Body)
	}
	r := oneMockCall(t, m, mark, ak, "codex account")
	if r.Path != "/v1/responses" || r.Proxied != proxied || r.Header("authorization") != "Bearer "+ak {
		t.Fatalf("codex-hub request %s proxied=%v (want %v): %s", r.Path, r.Proxied, proxied, r.Headers.Raw)
	}
	e.expectBilled(admin, tn.User.UserID, g.RequestID, tn.Accounts[0].ID, usageOpenAI, false)
}
