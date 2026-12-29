package subhubclient

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hmacOf(key, msg string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

func TestNormalizeKeyHash(t *testing.T) {
	h := hashOf("key")
	for in, want := range map[string]string{
		"": "", "  ": "", " key ": h, h: h, strings.ToUpper(h): h,
		h[:63]: hashOf(h[:63]), strings.Repeat("g", 64): hashOf(strings.Repeat("g", 64)),
	} {
		if got := NormalizeKeyHash(in); got != want {
			t.Errorf("NormalizeKeyHash(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestComputeGatewaySig(t *testing.T) {
	admin, acct := hashOf("adm"), hashOf("acc")
	for _, tc := range []struct{ name, got, want string }{
		{"v1", ComputeGatewaySigV1("t1", "adm", "acc", false), hmacOf(admin, "t1|"+acct+"|0")},
		{"v1 probe", ComputeGatewaySigV1("t1", "adm", "acc", true), hmacOf(admin, "t1|"+acct+"|1")},
		{"v1 of hashes", ComputeGatewaySigV1("t1", admin, acct, false), hmacOf(admin, "t1|"+acct+"|0")},
		{"v2", ComputeGatewaySigV2("t2", "adm", "acc", true, 7, 9), hmacOf(admin, "t2|"+acct+"|1|7|9")},
		{"v2 negative", ComputeGatewaySigV2("t2", "adm", "acc", false, -1, -2), hmacOf(admin, "t2|"+acct+"|0|0|0")},
		{"no tag", ComputeGatewaySigV2("", "adm", "acc", false, 1, 1), ""},
		{"no admin key", ComputeGatewaySigV1("t1", " ", "acc", false), ""},
		{"no account key", ComputeGatewaySigV2("t2", "adm", "", false, 1, 1), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestApplyGatewayHeaders(t *testing.T) {
	meta := &pluginv1.RequestMeta{
		RequestId: "r1", Protocol: "openai.responses", ClientProtocol: "anthropic.messages", SessionFingerprint: "bad\nvalue",
		Endpoint: "/v1/messages", UpstreamEndpoint: "responses_v1", UserId: 7, ApiKeyId: 9,
	}
	build := func(id Identity, meta *pluginv1.RequestMeta, probe bool) *pluginv1.UpstreamRequest {
		t.Helper()
		u := pluginsdk.NewUpstream("POST", "https://hub.test/v1/responses")
		ApplyGatewayHeaders(id, u, meta, "gpt-x", "adm", " acc ", probe)
		r, err := u.Build()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	v2 := func(id Identity, probe bool) string {
		return ComputeGatewaySigV2(id.GatewaySigV2Tag, "adm", "acc", probe, 7, 9)
	}

	r := build(legacyID, meta, true)
	wantHeaders := map[string]string{
		"authorization": "Bearer acc", "x-codex-hub-is-probe": "1", "x-codex-hub-user-id": "7", "x-codex-hub-api-key-id": "9",
		"x-codex-hub-gateway-sig": ComputeGatewaySigV1("codex-hub-gw-v1", "adm", "acc", true), "x-codex-hub-gateway-sig-v2": v2(legacyID, true),
	}
	if !maps.Equal(r.GetHeaders(), wantHeaders) {
		t.Errorf("headers %v\nwant %v", r.GetHeaders(), wantHeaders)
	}
	wantDefaults := map[string]string{
		"x-codex-hub-request-id": "r1", "x-codex-hub-client-protocol": "anthropic.messages",
		"x-codex-hub-upstream-model": "gpt-x", "x-codex-hub-endpoint": "responses_v1",
	}
	if !maps.Equal(r.GetDefaultHeaders(), wantDefaults) {
		t.Errorf("default headers %v\nwant %v", r.GetDefaultHeaders(), wantDefaults)
	}

	// Without a v1 tag v2 has the first name.
	h := build(newID, meta, false).GetHeaders()
	if _, extra := h["x-grok-hub-gateway-sig-v2"]; extra || h["x-grok-hub-gateway-sig"] != v2(newID, false) {
		t.Errorf("headers %v", h)
	}

	// A request without a caller must not let anyone else name one: an
	// empty authoritative header removes it.
	h = build(newID, &pluginv1.RequestMeta{}, false).GetHeaders()
	for _, name := range []string{"x-grok-hub-user-id", "x-grok-hub-api-key-id", "x-grok-hub-is-probe"} {
		if v, ok := h[name]; !ok || v != "" {
			t.Errorf("%s = %q, %v; want it removed", name, v, ok)
		}
	}
}

func TestApplyInboundPassHeaders(t *testing.T) {
	u := pluginsdk.NewUpstream("POST", "https://hub.test/")
	ApplyInboundPassHeaders(newID, u, map[string]string{
		"X-Keep": " v ", "": "x", "x-empty": " ", "x-bad": "a\r\nb", "bad name": "x",
		"Authorization": "Bearer client", "Connection": "close", "TE": "trailers", "Host": "h", "Content-Length": "1",
		"Accept-Encoding": "gzip", "Upgrade": "websocket", "x-grok-hub-user-id": "1", "X-GROK-HUB-Anything": "1",
	})
	r, err := u.Build()
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"x-keep": "v"}; !maps.Equal(r.GetDefaultHeaders(), want) || len(r.GetHeaders()) != 0 {
		t.Fatalf("headers %v %v, want %v", r.GetHeaders(), r.GetDefaultHeaders(), want)
	}
}
