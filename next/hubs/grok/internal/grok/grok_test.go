package grok

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func names(h Headers) []string {
	var out []string
	for _, kv := range h {
		out = append(out, kv[0])
	}
	return out
}

func value(h Headers, name string) string {
	for _, kv := range h {
		if kv[0] == name {
			return kv[1]
		}
	}
	return ""
}

func TestIdentityDefaultsAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		account, settings ClientIdentity
		want              string
	}{
		{ClientIdentity{}, ClientIdentity{}, "grok-shell/1.0.45 (linux; x86_64)"},
		{ClientIdentity{}, ClientIdentity{Version: "2.0.0"}, "grok-shell/2.0.0 (linux; x86_64)"},
		{ClientIdentity{}, ClientIdentity{UserAgent: "custom"}, "custom"},
		{ClientIdentity{Version: "3.0.0"}, ClientIdentity{UserAgent: "custom"}, "grok-shell/3.0.0 (linux; x86_64)"},
		{ClientIdentity{Identifier: "zed"}, ClientIdentity{}, "zed/1.0.45 grok-shell/1.0.45 (linux; x86_64)"},
		{ClientIdentity{UserAgent: "mine"}, ClientIdentity{UserAgent: "custom"}, "mine"},
	} {
		if got := tc.account.Resolve(tc.settings).UserAgent; got != tc.want {
			t.Errorf("%+v over %+v = %q, want %q", tc.account, tc.settings, got, tc.want)
		}
	}
}

func TestAPIHeaders(t *testing.T) {
	ep := OfficialEndpoints()
	call := APICall{AccessToken: "at", UserID: "u", Client: ClientIdentity{}.Resolve(ClientIdentity{}), Accept: eventStream, ContentType: jsonType,
		Session: &Session{ConversationID: "c", SessionID: "s", AgentID: "a", RequestID: "r", Model: "m"}}
	call.Target = ep.CLIBase + "/responses"
	h := ep.APIHeaders(call)
	want := []string{"authorization", "user-agent", "accept", "content-type", "x-authenticateresponse", "x-xai-token-auth",
		"x-grok-client-version", "x-grok-client-identifier", "x-grok-client-mode", "x-grok-user-id",
		"x-grok-conv-id", "x-grok-session-id", "x-grok-agent-id", "x-grok-req-id", "x-grok-model-override",
		"x-sub2api-grok-pool-size", "x-sub2api-grok-caller-cookies"}
	if got := names(h); !slices.Equal(got, want) {
		t.Errorf("headers = %v\nwant %v", got, want)
	}
	if value(h, "x-sub2api-grok-pool-size") != "0" {
		t.Error("the helper would replace the conversation IDs")
	}
	call.Target = "https://api.x.ai/v1/responses"
	if h := ep.APIHeaders(call); value(h, "x-xai-token-auth") != "" || value(h, "x-grok-model-override") != "" {
		t.Errorf("api.x.ai gets the headers of the CLI's backend: %v", h)
	}
	call.UserID = "a\r\nb: c"
	if value(ep.APIHeaders(call), "x-grok-user-id") != "" {
		t.Error("a control character was sent")
	}
}

func TestBaseURLAllowlist(t *testing.T) {
	ep := OfficialEndpoints()
	for raw, want := range map[string]string{
		"": "", "https://api.x.ai": "https://api.x.ai/v1", "https://API.x.ai/v1/": "https://api.x.ai/v1",
		"https://eu-west-1.api.x.ai/v1": "https://eu-west-1.api.x.ai/v1", "https://cli-chat-proxy.grok.com/v1": "https://cli-chat-proxy.grok.com/v1",
	} {
		if got, err := ep.NormalizeBaseURL(raw); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"http://api.x.ai/v1", "https://api.x.ai:8443/v1", "https://api.x.ai.evil.example/v1", "https://evil.example/v1",
		"https://user:pw@api.x.ai/v1", "https://api.x.ai/v2", "https://127.0.0.1/v1", "https://api.x.ai/v1?x=1"} {
		if got, err := ep.NormalizeBaseURL(raw); err == nil {
			t.Errorf("%q was accepted as %q", raw, got)
		}
	}
	if u, _ := url.Parse("https://auth.x.ai/a"); !ep.KeepsCookies(u) {
		t.Error("cookies of auth.x.ai are dropped")
	}
	if u, _ := url.Parse("https://notx.ai/a"); ep.KeepsCookies(u) {
		t.Error("cookies of a foreign host are kept")
	}
}

func TestRewriteBody(t *testing.T) {
	for _, tc := range []struct {
		kind             Kind
		stream, cliProxy bool
		in, want         string
	}{
		{KindResponses, true, true, `{"model":"m"}`, `{"model":"m","store":false,"include":["reasoning.encrypted_content"]}`},
		{KindResponses, true, false, `{"model":"m"}`, `{"model":"m","store":false}`},
		{KindResponses, false, true, `{"store":true,"include":["x"]}`, `{"store":true,"include":["x","reasoning.encrypted_content"]}`},
		{KindResponses, false, true, `{"store":false,"include":["reasoning.encrypted_content"]}`, `{"store":false,"include":["reasoning.encrypted_content"]}`},
		{KindChat, true, true, `{"stream":true}`, `{"stream":true,"stream_options":{"include_usage":true}}`},
		{KindChat, false, true, `{"a": 1}`, `{"a": 1}`},
		{KindSTT, false, true, "\x00raw", "\x00raw"},
	} {
		got, err := RewriteBody(tc.kind, []byte(tc.in), tc.stream, tc.cliProxy)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s %s = %s, %v; want %s", tc.kind, tc.in, got, err, tc.want)
		}
	}
}

func TestIdentityOfPrefersTheAccessTokensPrincipal(t *testing.T) {
	token := func(claims map[string]any) string {
		raw, _ := json.Marshal(claims)
		return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".s"
	}
	got := IdentityOf(token(map[string]any{"sub": "u", "email": "e@example.com", "principal_id": "u"}),
		token(map[string]any{"sub": "x", "principal_type": "Team", "principal_id": "t", "team_id": "t", "exp": 1_900_000_000}))
	want := Identity{Email: "e@example.com", UserID: "u", PrincipalType: "Team", PrincipalID: "t", TeamID: "t", ExpiresAt: 1_900_000_000}
	if got != want {
		t.Errorf("identity = %+v, want %+v", got, want)
	}
	if IdentityOf("opaque", "") != (Identity{}) {
		t.Error("an opaque token has claims")
	}
}

func TestCallbackAndRedirect(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:56121/callback?code=c&state=s", " code=c&state=s ", "'http://x/cb?code=c&amp;state=s'", "http://x/cb#code=c&state=s"} {
		if cb, err := ParseCallback(raw); err != nil || cb.Code != "c" || cb.State != "s" {
			t.Errorf("%q = %+v, %v", raw, cb, err)
		}
	}
	for raw, want := range map[string]bool{
		"http://127.0.0.1:56121/callback": true, "http://localhost:1/x": true, "https://127.0.0.1/x": false,
		"http://10.0.0.1/x": false, "http://127.0.0.1.evil.example/": false, "http://u@127.0.0.1/": false,
	} {
		if ValidRedirectURI(raw) != want {
			t.Errorf("ValidRedirectURI(%q) = %v", raw, !want)
		}
	}
}

func TestSSOCookie(t *testing.T) {
	for raw, want := range map[string]string{
		"abc": "sso=abc; sso-rw=abc", "sso=abc": "sso=abc; sso-rw=abc", "x=1; sso-rw=abc; y=2": "sso=abc; sso-rw=abc",
		"x=1; y=2": "", "": "", "a\r\nb": "",
	} {
		if got := SSOCookie(raw); got != want {
			t.Errorf("SSOCookie(%q) = %q, want %q", raw, got, want)
		}
	}
}

var now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func failure(status int, body string, header ...string) Failure {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return Failure{Status: status, Header: h, Body: []byte(body), Now: now}
}

func TestQuotaWaits(t *testing.T) {
	inBody := failure(402, `{"error":{"reset_at":"2026-06-01T13:00:00Z"}}`, "Retry-After", "5")
	inBody.QuotaResets = now.Add(48 * time.Hour)
	fromBilling := failure(402, `{}`, "Retry-After", "5")
	fromBilling.QuotaResets = now.Add(48 * time.Hour)
	past := failure(402, `{}`, "Retry-After", "77")
	past.QuotaResets = now.Add(-time.Hour)
	for name, tc := range map[string]struct {
		f    Failure
		want int
	}{
		"error body":     {inBody, 3600},
		"billing period": {fromBilling, 48 * 3600},
		"retry-after":    {past, 77},
		"default":        {failure(402, `{}`), 900},
	} {
		hub, effect := Classify(tc.f)
		if hub.Code != hubcore.CodeAccountQuotaExhausted || hub.RetryAfterSec != tc.want || effect != EffectQuotaExhausted {
			t.Errorf("%s: %s after %d s, want %d", name, hub.Code, hub.RetryAfterSec, tc.want)
		}
	}
}

func TestClassifyEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		f      Failure
		status int
		code   string
		effect Effect
	}{
		{"bad credentials as 403", failure(403, `{"error":"[WKE=unauthenticated:bad-credentials] no"}`), 401, hubcore.CodeUpstreamAuthRejected, EffectAuthExpired},
		{"team blocked", failure(403, `{"code":"personal-team-blocked:fraud","error":"x"}`), 403, hubcore.CodeAccountBanned, EffectBanned},
		{"plain text 403", failure(403, `error code: 1020`, "Content-Type", "text/plain"), 502, hubcore.CodeProxyError, EffectNote},
		{"rate limit naming a model", failure(429, `{"error":"rate limit for model grok reached, limit 10 per minute"}`), 429, hubcore.CodeRateLimited, EffectNote},
		{"client too old", failure(426, `{}`), 502, hubcore.CodeUpstreamBadGateway, EffectNote},
		{"overloaded", failure(529, `{}`), 529, hubcore.CodeServerIsOverloaded, EffectNote},
		{"unavailable", failure(503, `{}`), 503, hubcore.CodeUpstreamUnavailable, EffectNote},
	} {
		hub, effect := Classify(tc.f)
		if hub.HTTPStatus != tc.status || hub.Code != tc.code || effect != tc.effect {
			t.Errorf("%s: %d %s effect %d, want %d %s %d", tc.name, hub.HTTPStatus, hub.Code, effect, tc.status, tc.code, tc.effect)
		}
	}
	hub, _ := Classify(failure(403, `{"error":{"code":"account_banned","message":"x","appeal_url":"javascript:alert(1)"}}`))
	if hub.AppealURL != "" {
		t.Error("a script URL was passed on")
	}
}

func TestMergeBilling(t *testing.T) {
	credits := BillingAnswer{200, []byte(`{"config":{"currentPeriod":{"type":"PERIOD_TYPE_MONTHLY","end":"2026-07-01T00:00:00Z"},"creditUsagePercent":"40","prepaidBalance":{}}}`)}
	monthly := BillingAnswer{200, []byte(`{"config":{"monthlyLimit":{"val":150000},"used":{"val":"10"},"billingPeriodStart":"2026-06-01T00:00:00Z"}}`)}
	raw, _ := json.Marshal(MergeBilling(credits, monthly))
	for field, want := range map[string]string{
		"plan": "SuperGrok Heavy", "plan_type": "SuperGrok Heavy", "quota_window_key": "monthly", "monthly_used_cents": "10", "prepaid_balance_cents": "0",
		"config.creditUsagePercent": "40", "billing.used.val": "10", "usage_percent": "40", "monthly_limit_cents": "150000", "used_cents": "10", "prepaid_balance": "0",
		"period_type": "monthly", "period_start": "2026-06-01T00:00:00Z", "period_end": "2026-07-01T00:00:00Z",
	} {
		if got := gjson.GetBytes(raw, field).String(); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	b := MergeBilling(BillingAnswer{403, []byte(`{}`)}, monthly)
	if b.WeeklyStatusCode != 403 || b.UsagePercent != nil || b.Config != nil || !gjson.GetBytes(b.Monthly, "monthlyLimit").Exists() {
		t.Errorf("one answer only = %+v", b)
	}
}
