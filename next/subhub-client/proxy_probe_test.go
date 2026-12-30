package subhubclient

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestClientTestProxy(t *testing.T) {
	const (
		reachable = `{"data":{"ok":true,"verdict":"reachable","hub":"g-hub","helper":"h-cli","target":"https://up/v1","status_code":401,"latency_ms":9}}`
		blocked   = `{"data":{"ok":false,"verdict":"edge_blocked","helper":"h-cli","status_code":403,"latency_ms":9,"error_code":"waf",` +
			`"proxy_display":"http://u:hidden@p:80","message":"via http://u:hidden@p:80, hidden and gkh_adm_1"}}`
	)
	proxied := &pluginv1.AccountProxy{Protocol: "socks5", Host: "p", Port: 80, Username: "u", Password: "hidden"}
	for name, tc := range map[string]struct {
		proxy  *pluginv1.AccountProxy
		hub    int
		answer string
		want   *pluginv1.TestProxyResponse
		code   codes.Code
		says   string
	}{
		"reachable": {proxy: proxied, hub: 200, answer: reachable, want: &pluginv1.TestProxyResponse{
			Ok: true, Verdict: "reachable", Via: "g-hub / h-cli", Target: "https://up/v1", StatusCode: 401, LatencyMs: 9}},
		"blocked": {proxy: proxied, hub: 200, answer: blocked, want: &pluginv1.TestProxyResponse{
			Verdict: "edge_blocked", Via: "grok-hub / h-cli", StatusCode: 403, LatencyMs: 9, ErrorCode: "waf",
			ProxyDisplay: "http://***@p:80", Message: "via http://***@p:80, [REDACTED] and [REDACTED]"}},
		"refused address": {proxy: proxied, hub: 400, answer: errorBody("invalid_proxy", "socks5://u:hidden@p:80: hidden"), want: &pluginv1.TestProxyResponse{
			Verdict: "invalid_proxy", Via: "grok-hub", ErrorCode: "invalid_proxy", Message: "socks5://***@p:80: [REDACTED]"}},
		"no proxy":       {code: codes.InvalidArgument, says: "select or enter a proxy"},
		"broken proxy":   {proxy: &pluginv1.AccountProxy{Protocol: "http"}, code: codes.InvalidArgument, says: "select or enter a proxy"},
		"not configured": {proxy: proxied, hub: 501, answer: errorBody("proxy_test_not_configured", "no"), code: codes.FailedPrecondition, says: "update it first"},
		"older hub":      {proxy: proxied, hub: 404, answer: errorBody("not_found", "route not found"), code: codes.FailedPrecondition, says: "update it first"},
		"rejected key":   {proxy: proxied, hub: 401, answer: errorBody("", "no hidden"), code: codes.FailedPrecondition, says: "no [REDACTED]"},
		"hub away":       {proxy: proxied, hub: 0, code: codes.FailedPrecondition, says: "cannot reach Grok Hub"},
		"hub broken":     {proxy: proxied, hub: 500, answer: errorBody("x", "hidden"), code: codes.FailedPrecondition, says: "HTTP 500"},
		"no verdict":     {proxy: proxied, hub: 200, answer: `{"data":{}}`, code: codes.FailedPrecondition, says: "incomplete"},
	} {
		t.Run(name, func(t *testing.T) {
			ct := newClientTest(t, AuthFlow{})
			ct.hub = func(_, _, bearer string, _ map[string]any) (int, string) {
				if bearer != "gkh_adm_1" {
					t.Errorf("bearer %q", bearer)
				}
				return tc.hub, tc.answer
			}
			out, err := ct.TestProxy(t.Context(), &pluginv1.TestProxyRequest{AccountType: "known", Proxy: tc.proxy})
			if status.Code(err) != tc.code || !strings.Contains(status.Convert(err).Message(), tc.says) || !proto.Equal(out, tc.want) {
				t.Errorf("%v, %v", out, err)
			}
			if all := fmt.Sprint(out, err); strings.Contains(all, "hidden") || strings.Contains(all, "gkh_adm_1") {
				t.Errorf("a secret is in %s", all)
			}
			sent := ""
			if tc.code != codes.InvalidArgument {
				sent = "POST " + HubProxiesTestPath + ` {"proxy_url":"socks5://u:hidden@p:80"}`
			}
			if got := strings.Join(ct.calls, "\n"); got != sent {
				t.Errorf("sent %q", got)
			}
		})
	}
}

func TestClientTestProxyNeedsTheHub(t *testing.T) {
	for _, conn := range [][2]string{{"", ""}, {testHub, ""}, {"", "gkh_adm_1"}} {
		c := NewClient(ClientConfig{Identity: newID, Connection: func() (string, string) { return conn[0], conn[1] }})
		_, err := c.TestProxy(t.Context(), &pluginv1.TestProxyRequest{Proxy: &pluginv1.AccountProxy{Protocol: "http", Host: "p", Port: 80}})
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "Grok Hub is not configured yet") {
			t.Errorf("%q: %v", conn, err)
		}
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
