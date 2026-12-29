package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
)

func TestTransportFailureNamesTheProxy(t *testing.T) {
	for msg, code := range map[string]string{
		"connect failed: connection refused":           "proxy_error",
		"SOCKS5 handshake with 127.0.0.1:1080 failed":  "proxy_error",
		"HTTP/2 stream reset by peer":                  "upstream_bad_gateway",
		"tls: unexpected message from upstream server": "upstream_bad_gateway",
	} {
		err := errors.New(msg)
		if got := transportFailure(err); got.HTTPStatus != http.StatusBadGateway || got.Code != code || strings.Contains(got.Message, "127.0.0.1") {
			t.Errorf("%q = %d %s %q, want 502 %s", msg, got.HTTPStatus, got.Code, got.Message, code)
		}
		flags := dataplaneOutcomeFlags{proxyFailed: isProxyFailure(err)}
		if text := formatDataplaneCallError(msg, 0, nil, "", engine.AccountCredentials{}, "", flags); (text == "") != (code == "proxy_error") {
			t.Errorf("%q: last_error %q", msg, text)
		}
	}
	if isProxyFailure(nil) || isProxyFailure(context.Canceled) {
		t.Error("no failure of the proxy")
	}
}

func TestShieldComesFirst(t *testing.T) {
	const mark = `{"codex_hub_rate_limit_shield":"auto_reset_inflight"`
	long := strings.Repeat("x", 4096)
	for _, frame := range []string{
		`{"type":"error","message":"` + long + `","status":429,"error":{"code":"usage_limit_reached"}}`,
		`{"type":"response.failed","response":{"id":"` + long + `","error":{"code":"usage_limit_reached"}}}`,
		`{"codex_hub_rate_limit_shield":"other","type":"error"}`,
		` {} `,
	} {
		out := injectWSRateLimitShield([]byte(frame))
		if !gjson.ValidBytes(out) || !strings.HasPrefix(string(out), mark) || strings.Contains(string(out), `"other"`) {
			t.Errorf("shielded frame = %.120s", out)
		}
		for _, path := range []string{"error", "response.error"} {
			if gjson.Get(frame, path).Exists() && gjson.GetBytes(out, path+".codex_hub_rate_limit_shield").Str != "auto_reset_inflight" {
				t.Errorf("%s is not marked: %.120s", path, out)
			}
		}
		if gjson.GetBytes(out, "type").Str != gjson.Get(frame, "type").Str {
			t.Errorf("type lost: %.120s", out)
		}
	}
}
