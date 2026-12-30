package grok

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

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
		{ClientIdentity{Identifier: "zed", Version: "2.0.0"}, ClientIdentity{}, "zed/2.0.0 grok-shell/1.0.45 (linux; x86_64)"},
		{ClientIdentity{UserAgent: "mine"}, ClientIdentity{UserAgent: "custom"}, "mine"},
	} {
		if got := tc.account.Resolve(tc.settings).UserAgent; got != tc.want {
			t.Errorf("%+v over %+v = %q, want %q", tc.account, tc.settings, got, tc.want)
		}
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
}

func TestRewriteBody(t *testing.T) {
	const foreign = `"user":"u","service_tier":"auto","metadata":{"a":1},"safety_identifier":"s","prompt_cache_retention":"24h","prompt_cache_options":{},"moderation":"low"`
	official := Rewrite{CLIProxy: true, ConversationID: "conv"}
	api := Rewrite{ConversationID: "conv"}
	for name, tc := range map[string]struct {
		kind     Kind
		rewrite  Rewrite
		in, want string
	}{
		"defaults":           {KindResponses, official, `{"model":"m"}`, `{"model":"m","store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content"]}`},
		"api.x.ai":           {KindResponses, api, `{"model":"m","user":"u"}`, `{"model":"m","user":"u","store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content"]}`},
		"the caller's key":   {KindResponses, official, `{"prompt_cache_key":"abc","store":true,"include":["x"]}`, `{"prompt_cache_key":"conv","store":true,"include":["x","reasoning.encrypted_content"]}`},
		"complete":           {KindResponses, official, `{"store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content"]}`, `{"store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content"]}`},
		"null include":       {KindResponses, official, `{"store":false,"include":null}`, `{"store":false,"include":["reasoning.encrypted_content"],"prompt_cache_key":"conv"}`},
		"bad include":        {KindResponses, official, `{"store":false,"include":"x"}`, `{"store":false,"include":"x","prompt_cache_key":"conv"}`},
		"backend search":     {KindResponses, Rewrite{Model: "Grok-4.6-fast", ConversationID: "conv"}, `{"store":false,"include":["no_inline_citations"]}`, `{"store":false,"include":["no_inline_citations","reasoning.encrypted_content"],"prompt_cache_key":"conv"}`},
		"both includes":      {KindResponses, Rewrite{Model: "grok-4.6", ConversationID: "conv"}, `{"store":false}`, `{"store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content","no_inline_citations"]}`},
		"foreign fields":     {KindResponses, official, `{"store":false,` + foreign + `}`, `{"store":false,"prompt_cache_key":"conv","include":["reasoning.encrypted_content"]}`},
		"streamed chat":      {KindChat, Rewrite{Stream: true, CLIProxy: true, ConversationID: "conv"}, `{"stream":true}`, `{"stream":true,"stream_options":{"include_usage":true}}`},
		"chat":               {KindChat, official, `{"a": 1}`, `{"a": 1}`},
		"foreign chat":       {KindChat, official, `{"a":1,"prompt_cache_key":"abc",` + foreign + `}`, `{"a":1}`},
		"chat at api.x.ai":   {KindChat, api, `{"prompt_cache_key":"abc","user":"u"}`, `{"prompt_cache_key":"abc","user":"u"}`},
		"not a conversation": {KindSTT, official, "\x00raw", "\x00raw"},
	} {
		got, err := RewriteBody(tc.kind, []byte(tc.in), tc.rewrite)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %s\nbecame %s, %v\n  want %s", name, tc.in, got, err, tc.want)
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
		{"free usage", failure(429, `{"error":{"code":"subscription:free-usage-exhausted","message":"x"}}`), 429, hubcore.CodeAccountQuotaExhausted, EffectQuotaExhausted},
		{"usage limit", failure(429, `{"error":"Usage limit reached"}`), 429, hubcore.CodeAccountQuotaExhausted, EffectQuotaExhausted},
		{"usage balance", failure(429, `{"error":"Your usage balance exhausted"}`), 429, hubcore.CodeAccountQuotaExhausted, EffectQuotaExhausted},
		{"usage limit of a model", failure(429, `{"error":"Usage limit reached for this model"}`), 429, hubcore.CodeModelQuotaExhausted, EffectNote},
		{"overloaded", failure(529, `{}`), 529, hubcore.CodeServerIsOverloaded, EffectNote},
		{"unavailable", failure(503, `{}`), 503, hubcore.CodeUpstreamUnavailable, EffectNote},
	} {
		hub, effect := Classify(tc.f)
		if hub.HTTPStatus != tc.status || hub.Code != tc.code || effect != tc.effect {
			t.Errorf("%s: %d %s effect %d, want %d %s %d", tc.name, hub.HTTPStatus, hub.Code, effect, tc.status, tc.code, tc.effect)
		}
	}
	if hub, _ := Classify(failure(426, `{}`)); hub.RetryAfterSec != 300 {
		t.Errorf("a client that is too old is tried again after %d s", hub.RetryAfterSec)
	}
	hub, _ := Classify(failure(403, `{"error":{"code":"account_banned","message":"x","appeal_url":"javascript:alert(1)"}}`))
	if hub.AppealURL != "" {
		t.Error("a script URL was passed on")
	}
}

func TestMergeBilling(t *testing.T) {
	credits := BillingAnswer{200, []byte(`{"config":{"currentPeriod":{"type":"PERIOD_TYPE_MONTHLY","end":"2026-07-01T00:00:00Z"},"creditUsagePercent":"40","prepaidBalance":{}}}`)}
	monthly := BillingAnswer{200, []byte(`{"config":{"monthlyLimit":{"val":150000},"used":{"val":"10"},"billingPeriodStart":"2026-06-01T00:00:00Z","billingPeriodEnd":"2026-06-30T00:00:00Z"}}`)}
	raw, _ := json.Marshal(MergeBilling(credits, monthly))
	for field, want := range map[string]string{
		"plan": "SuperGrok Heavy", "plan_type": "SuperGrok Heavy", "quota_window_key": "monthly", "monthly_used_cents": "10", "prepaid_balance_cents": "0",
		"config.creditUsagePercent": "40", "billing.used.val": "10", "usage_percent": "40", "monthly_limit_cents": "150000", "used_cents": "10", "prepaid_balance": "0",
		"period_type": "monthly", "period_start": "", "period_end": "2026-07-01T00:00:00Z",
		"monthly_period_start": "2026-06-01T00:00:00Z", "monthly_period_end": "2026-06-30T00:00:00Z",
	} {
		if got := gjson.GetBytes(raw, field).String(); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	b := MergeBilling(BillingAnswer{403, []byte(`{}`)}, monthly)
	if b.PeriodStart != nil || b.PeriodEnd != nil || b.MonthlyPeriodEnd == nil {
		t.Errorf("the month became the quota period: %+v", b)
	}
	if b.WeeklyStatusCode != 403 || b.UsagePercent != nil || b.Config != nil || !gjson.GetBytes(b.Monthly, "monthlyLimit").Exists() {
		t.Errorf("one answer only = %+v", b)
	}
	b = MergeBilling(credits, BillingAnswer{})
	raw, _ = json.Marshal(b)
	if b.UsagePercent == nil || b.PeriodEnd == nil || b.MonthlyLimitCents != nil || b.Plan != "" || gjson.GetBytes(raw, "monthly_status_code").Exists() {
		t.Errorf("credits alone = %s", raw)
	}
	for body, plan := range map[string]string{
		`{"config":{"monthlyLimit":{"val":15000}}}`:                  "SuperGrok",
		`{"config":{},"subscription_tier":"SuperGrok Lite"}`:         "SuperGrok Lite",
		`{"error":"no config here","subscription_tier":"SuperGrok"}`: "",
	} {
		if b := MergeBilling(BillingAnswer{200, []byte(body)}, BillingAnswer{}); b.Plan != plan || b.PlanType != plan {
			t.Errorf("plan of %s = %q", body, b.Plan)
		}
	}
}

func TestReplacedCodesStayInTheMessage(t *testing.T) {
	policy, _ := Classify(failure(403, `{"code":"Permission-Denied","error":"no"}`))
	unnamed, _ := Classify(failure(403, `{"code":"permission-denied"}`))
	stream, _ := StreamFailure(failure(0, `{"code":"engine_melted","message":"oops"}`))
	for got, want := range map[string]string{
		policy.Message: "no (Permission-Denied)", stream.Message: "oops (engine_melted)",
		unnamed.Message: "content policy violation / 请求被 xAI 内容策略拒绝 (permission-denied)",
	} {
		if got != want {
			t.Errorf("message = %q, want %q", got, want)
		}
	}
	// A type is no code.
	if hub, _ := Classify(failure(403, `{"error":{"type":"invalid_request_error","message":"no"}}`)); hub.Message != "no" {
		t.Errorf("message = %q", hub.Message)
	}
}
