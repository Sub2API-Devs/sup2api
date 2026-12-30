package pluginsdk_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

type proxyTestPlatform struct{ minimalPlatform }

func (proxyTestPlatform) TestProxy(_ context.Context, in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
	return &pluginv1.TestProxyResponse{Ok: true, Verdict: "reachable", Via: in.GetAccountType(), ProxyDisplay: in.GetProxy().GetHost()}, nil
}

// A Platform without ProxyTester answers Unimplemented, on which the host
// tests the proxy itself (CONTRACTS §179.7); with it, the call is served.
func TestProxyTesterOptional(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opts := pluginsdktest.Options{Manifest: []byte(platformManifest)}
	in := &pluginv1.TestProxyRequest{AccountType: "k", Proxy: &pluginv1.AccountProxy{Protocol: "socks5", Host: "h", Port: 1080}}
	h := pluginsdktest.Start(t, minimalPlatform{}, opts)
	if _, err := h.Platform.TestProxy(ctx, in); status.Code(err) != codes.Unimplemented {
		t.Fatalf("TestProxy without ProxyTester: %v", err)
	}
	h2 := pluginsdktest.Start(t, proxyTestPlatform{}, opts)
	if r, err := h2.Platform.TestProxy(ctx, in); err != nil || !r.GetOk() || r.GetVia() != "k" || r.GetProxyDisplay() != "h" {
		t.Fatalf("TestProxy: %v %v", r, err)
	}
}
