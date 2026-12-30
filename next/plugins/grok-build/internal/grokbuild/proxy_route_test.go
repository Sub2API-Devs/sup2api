package grokbuild

import (
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const proxyTestCall = "POST /api/v1/proxies/test"

func TestProxyTestRoute(t *testing.T) {
	h := start(t, nil)
	h.withTickets()
	acc := h.account(7, thinCreds, `{}`)
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "socks5", Host: "10.0.0.1", Port: 1080, Username: "u", Password: "hidden"}
	h.account(8, thinCreds, `{}`)
	h.hub.on(proxyTestCall, ok(`{"ok":true,"verdict":"reachable","hub":"grok-hub","helper":"sub2api-grok-cli","status_code":401,"latency_ms":42}`))
	for _, tc := range []struct {
		ticket string
		body   map[string]any
		sent   string
	}{
		{"proxied", nil, `{"proxy_url":"http://10.0.0.2:8080"}`},
		{"", map[string]any{"account_id": 7}, `{"proxy_url":"socks5://u:hidden@10.0.0.1:1080"}`},
	} {
		got := data(t, h.post(subhubclient.ProxyTestRoutePath, tc.ticket, tc.body))
		if !got.Get("ok").Bool() || got.Get("verdict").Str != "reachable" || got.Get("helper").Str != "sub2api-grok-cli" || strings.Contains(got.Raw, "hidden") {
			t.Errorf("result = %s", got.Raw)
		}
		call := h.hub.last(proxyTestCall)
		wantJSON(t, call.GetBody(), tc.sent)
		if auth := call.GetHeaders()["Authorization"]; auth != "Bearer "+testAdminKey {
			t.Errorf("the hub was asked as %q", auth)
		}
	}
	sent := len(h.hub.names())
	wantStatus(t, h.post(subhubclient.ProxyTestRoutePath, "direct", nil), 400, "missing_proxy_url")
	wantStatus(t, h.post(subhubclient.ProxyTestRoutePath, "", map[string]any{"account_id": 8}), 400, "missing_proxy_url")
	wantStatus(t, h.post(subhubclient.ProxyTestRoutePath, "", map[string]any{"proxy_url": "http://10.0.0.3:1"}), 400, "proxy_ticket_required")
	wantStatus(t, h.postAs(0, subhubclient.ProxyTestRoutePath, "proxied", nil), 401, "unauthenticated")
	if got := h.hub.names(); len(got) != sent {
		t.Errorf("a refused test reached the hub: %v", got[sent:])
	}
}
