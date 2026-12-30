package subhubclient

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestHandleProxyTest(t *testing.T) {
	const (
		sentProxied = "POST " + HubProxiesTestPath + ` {"proxy_url":"http://u:hidden@p:80"}`
		blocked     = `{"data":{"ok":false,"verdict":"edge_blocked","helper":"h-cli","status_code":403,"latency_ms":9,` +
			`"proxy_display":"http://u:hidden@p:80","message":"via http://u:hidden@p:80, hidden and gkh_adm_1"}}`
	)
	for name, tc := range map[string]struct {
		user         int64
		ticket, body string
		hub          int
		answer       string
		status       int
		code         string
		sent         string
	}{
		"ticket":                 {user: 1, ticket: "proxied", body: `{}`, hub: 200, answer: blocked, status: 200, sent: sentProxied},
		"ticket, no body":        {user: 1, ticket: "proxied", hub: 200, answer: blocked, status: 200, sent: sentProxied},
		"ticket before account":  {user: 1, ticket: "proxied", body: `{"account_id":1}`, hub: 200, answer: blocked, status: 200, sent: sentProxied},
		"ticket of no proxy":     {user: 1, ticket: "direct", body: `{}`, status: 400, code: "missing_proxy_url"},
		"no proxy, but account":  {user: 1, ticket: "direct", body: `{"account_id":4}`, status: 400, code: "missing_proxy_url"},
		"nothing":                {user: 1, status: 400, code: "missing_proxy_url"},
		"bad ticket":             {user: 1, ticket: "forged", status: 400, code: "invalid_proxy_ticket"},
		"plaintext proxy":        {user: 1, body: `{"proxy_url":"http://u:hidden@p:80"}`, status: 400, code: "proxy_ticket_required"},
		"ticket in the body":     {user: 1, ticket: "proxied", body: `{"proxy_ticket":"proxied"}`, status: 400, code: "proxy_ticket_required"},
		"no JSON":                {user: 1, ticket: "proxied", body: `{`, status: 400, code: "invalid_argument"},
		"account":                {user: 1, body: `{"account_id":4}`, hub: 200, answer: blocked, status: 200, sent: "POST " + HubProxiesTestPath + ` {"proxy_url":"socks5://v:hidden@q:81"}`},
		"account without proxy":  {user: 1, body: `{"account_id":1}`, status: 400, code: "missing_proxy_url"},
		"account, broken proxy":  {user: 1, body: `{"account_id":5}`, status: 400, code: "invalid_proxy"},
		"another user's account": {user: 2, body: `{"account_id":4}`, status: 404, code: "not_found"},
		"another type":           {user: 1, body: `{"account_id":2}`, status: 404, code: CodeAccountNotFound},
		"nobody":                 {ticket: "proxied", status: 401, code: "unauthenticated"},
		"refused by the hub":     {user: 1, ticket: "proxied", hub: 400, answer: errorBody("invalid_proxy", "http://u:hidden@p:80: hidden"), status: 400, code: "invalid_proxy", sent: sentProxied},
		"not configured":         {user: 1, ticket: "proxied", hub: 501, answer: errorBody("proxy_test_not_configured", "no"), status: 502, code: "proxy_test_not_configured", sent: sentProxied},
		"older hub":              {user: 1, ticket: "proxied", hub: 404, answer: errorBody("not_found", "route not found"), status: 502, code: "proxy_test_not_supported", sent: sentProxied},
		"no verdict":             {user: 1, ticket: "proxied", hub: 200, answer: `{"data":{}}`, status: 502, code: "upstream_error", sent: sentProxied},
	} {
		t.Run(name, func(t *testing.T) {
			ct := newClientTest(t, AuthFlow{})
			ct.h.Host.Accounts[4] = &pluginv1.Account{Id: 4, Type: "known", CredentialsJson: `{}`,
				Proxy: &pluginv1.AccountProxy{Protocol: "socks5", Host: "q", Port: 81, Username: "v", Password: "hidden"}}
			ct.h.Host.Accounts[5] = &pluginv1.Account{Id: 5, Type: "known", CredentialsJson: `{}`, Proxy: &pluginv1.AccountProxy{Protocol: "http"}}
			ct.hub = func(_, _, bearer string, _ map[string]any) (int, string) {
				if bearer != "gkh_adm_1" {
					t.Errorf("bearer %q", bearer)
				}
				return tc.hub, tc.answer
			}
			// post fails the test when the password is in the answer.
			st, code := ct.post(t, tc.user, ProxyTestRoutePath, tc.ticket, tc.body)
			if st != tc.status || code != tc.code || strings.Join(ct.calls, "\n") != tc.sent {
				t.Fatalf("%d %s, sent %q", st, code, ct.calls)
			}
			if tc.status != 200 {
				return
			}
			var out ProxyTestResult
			if err := json.Unmarshal([]byte(ct.last), &out); err != nil {
				t.Fatal(err)
			}
			if out.OK || out.Verdict != "edge_blocked" || out.Helper != "h-cli" || out.Hub != "grok-hub" || out.StatusCode != 403 || out.LatencyMs != 9 {
				t.Errorf("result %+v", out)
			}
			if strings.Contains(ct.last, "gkh_adm_1") {
				t.Errorf("the management key is in %s", ct.last)
			}
		})
	}
}

func TestEnsureProxySynced(t *testing.T) {
	var none *Client
	if err := none.EnsureProxySynced(t.Context(), 1); err != nil {
		t.Error(err)
	}
	h := newFakeHost()
	c := NewClient(ClientConfig{Identity: newID})
	c.SetHost(h)
	for message, want := range map[string]string{
		proxyIssueText + "HTTP 422: bad http://u:pass@p:80 / 坏": "Grok Hub refused this account's proxy (HTTP 422: bad http://***@p:80); " +
			"fix or re-save the proxy before testing or refreshing quota / Grok Hub 拒绝了该账号的代理变更（坏），请先修复并保存代理后再测试或刷新额度",
		proxyIssueAdminKeyText + "HTTP 401: no": "Grok Hub refused this account's proxy (HTTP 401: no); " +
			"fix or re-save the proxy before testing or refreshing quota / Grok Hub 拒绝了该账号的代理变更（HTTP 401: no），请先修复并保存代理后再测试或刷新额度",
		"": "Grok Hub refused this account's proxy (proxy_sync_rejected); " +
			"fix or re-save the proxy before testing or refreshing quota / Grok Hub 拒绝了该账号的代理变更（proxy_sync_rejected），请先修复并保存代理后再测试或刷新额度",
	} {
		if err := c.Issues.SaveIssue(t.Context(), 1, AccountIssue{Code: CodeProxySyncRejected, Message: message}); err != nil {
			t.Fatal(err)
		}
		if err := c.EnsureProxySynced(t.Context(), 1); status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != want {
			t.Errorf("%q: %v", message, err)
		}
	}
	if err := c.Issues.SaveIssue(t.Context(), 2, AccountIssue{Code: CodeAccountBanned}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{0, 2, 3} {
		if err := c.EnsureProxySynced(t.Context(), id); err != nil {
			t.Errorf("account %d: %v", id, err)
		}
	}
	if len(h.states) != 0 || len(h.requests) != 0 {
		t.Errorf("a check changed something: %v, %v", h.states, h.requests)
	}
}
