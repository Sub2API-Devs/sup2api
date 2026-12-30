package grokbuild

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const proxyTestCall = "POST /api/v1/proxies/test"

func TestPlatformTestProxy(t *testing.T) {
	h := start(t, nil)
	h.hub.on(proxyTestCall, ok(`{"ok":true,"verdict":"reachable","hub":"grok-hub","helper":"sub2api-grok-cli","status_code":401,"latency_ms":42,"message":"hidden"}`))
	test := func(proxy *pluginv1.AccountProxy) (*pluginv1.TestProxyResponse, error) {
		return h.p.TestProxy(t.Context(), &pluginv1.TestProxyRequest{AccountType: TypeOAuth, Proxy: proxy})
	}
	got, err := test(&pluginv1.AccountProxy{Protocol: "socks5", Host: "10.0.0.1", Port: 1080, Username: "u", Password: "hidden"})
	if err != nil || !got.GetOk() || got.GetVerdict() != "reachable" || got.GetVia() != "grok-hub / sub2api-grok-cli" ||
		got.GetStatusCode() != 401 || got.GetLatencyMs() != 42 || strings.Contains(got.String(), "hidden") {
		t.Errorf("result = %v, %v", got, err)
	}
	call := h.hub.last(proxyTestCall)
	wantJSON(t, call.GetBody(), `{"proxy_url":"socks5://u:hidden@10.0.0.1:1080"}`)
	if auth := call.GetHeaders()["Authorization"]; auth != "Bearer "+testAdminKey {
		t.Errorf("the hub was asked as %q", auth)
	}
	sent := len(h.hub.names())
	if _, err := test(nil); status.Code(err) != codes.InvalidArgument {
		t.Errorf("no proxy: %v", err)
	}
	if got := h.hub.names(); len(got) != sent {
		t.Errorf("a refused test reached the hub: %v", got[sent:])
	}
}
