package bgtelemetry

import (
	"context"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestCookiesGoToTheProxyTheHostActuallyUsed(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	const targetURL = "https://chatgpt.com/backend-api/wham/tasks"
	obs := func(fp string) string { return (simstate.ObsContext{AccountID: 7, ProxyFP: fp}).Encode() }

	send := func(cookie, rebound string) {
		t.Helper()
		headers := map[string]string{"set-cookie": "__cf_bm=" + cookie + "; Path=/; Domain=.chatgpt.com; Secure"}
		if rebound != "" {
			headers[ObsHeaderName] = obs(rebound)
		}
		ch.mu.Lock()
		ch.onReq = func(context.Context, *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Headers: headers}, nil
		}
		ch.mu.Unlock()
		if _, err := svc.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
			AccountId: 7, Method: "GET", Url: targetURL, Headers: map[string]string{ObsHeaderName: obs("old")},
		}, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	jar := func(fp string) string {
		return svc.State().LoadCookieJar(ctx, 7, fp).HeaderValueForURL(targetURL, ch.clock())
	}

	send("first", "")
	send("second", "live")
	if got := jar("old"); got != "__cf_bm=first" {
		t.Fatalf("old jar = %q", got)
	}
	if got := jar("live"); got != "__cf_bm=second" {
		t.Fatalf("live jar = %q", got)
	}
}
