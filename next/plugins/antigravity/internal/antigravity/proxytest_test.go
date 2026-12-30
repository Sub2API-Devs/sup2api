package antigravity

import (
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestPlatformTestProxy(t *testing.T) {
	env := newPluginTestEnv(t)
	in := &pluginv1.TestProxyRequest{AccountType: TypeOAuth, Proxy: &pluginv1.AccountProxy{
		Protocol: "socks5", Host: "198.51.100.1", Port: 1080, Username: "u", Password: "hidden",
	}}
	answer := func(st int32, body string) {
		env.hubHandler = func(method, path, auth string, _ map[string]string, payload []byte) (int32, []byte) {
			if method != http.MethodPost || path != "/api/v1/proxies/test" || auth != defaultHubAdminKey ||
				string(payload) != `{"proxy_url":"socks5://u:hidden@198.51.100.1:1080"}` {
				t.Errorf("the hub was asked %s %s as %q: %s", method, path, auth, payload)
			}
			return st, []byte(body)
		}
	}
	for _, tc := range []struct {
		name, body, verdict, code string
		ok                        bool
		status                    int32
	}{
		{"reachable", `{"data":{"ok":true,"verdict":"reachable","hub":"antigravity-hub","helper":"agy","status_code":200,"latency_ms":42,"message":"fine"}}`, "reachable", "", true, 200},
		{"blocked", `{"data":{"ok":false,"verdict":"edge_blocked","hub":"antigravity-hub","helper":"agy","status_code":403,"latency_ms":42,"error_code":"proxy_challenge_403","message":"hidden"}}`, "edge_blocked", "proxy_challenge_403", false, 403},
		{"dead", `{"data":{"ok":false,"verdict":"proxy_error","hub":"antigravity-hub","helper":"agy","latency_ms":42,"error_code":"proxy_connect_failed","message":"hidden"}}`, "proxy_error", "proxy_connect_failed", false, 0},
		{"bad address", `{"data":{"ok":false,"verdict":"invalid_proxy","hub":"antigravity-hub","helper":"agy","latency_ms":42,"error_code":"invalid_proxy_url","message":"hidden"}}`, "invalid_proxy", "invalid_proxy_url", false, 0},
	} {
		answer(http.StatusOK, tc.body)
		got, err := env.plg.TestProxy(t.Context(), in)
		if err != nil || got.GetOk() != tc.ok || got.GetVerdict() != tc.verdict || got.GetErrorCode() != tc.code || got.GetStatusCode() != tc.status ||
			got.GetLatencyMs() != 42 || got.GetVia() != "antigravity-hub / agy" || strings.Contains(got.String(), "hidden") {
			t.Errorf("%s: %v, %v", tc.name, got, err)
		}
	}

	answer(http.StatusServiceUnavailable, `{"error":{"code":"local_bridge_unavailable","message":"The agy CLI binary is unavailable / 未找到可执行的 agy 程序"}}`)
	if _, err := env.plg.TestProxy(t.Context(), in); status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "agy") {
		t.Errorf("without agy: %v", err)
	}

	sent := len(env.sentToHub)
	if _, err := env.plg.TestProxy(t.Context(), &pluginv1.TestProxyRequest{AccountType: TypeOAuth}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("no proxy: %v", err)
	}
	if err := env.plg.Configure(t.Context(), pluginsdk.Config{JSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.plg.TestProxy(t.Context(), in); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("no hub: %v", err)
	}
	if got := len(env.sentToHub); got != sent {
		t.Errorf("%d refused tests reached the hub", got-sent)
	}
}
