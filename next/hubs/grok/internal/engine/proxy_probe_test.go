package engine

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

func TestProxyVerdicts(t *testing.T) {
	e := newEnv(t)
	html := http.Header{"Content-Type": {"text/html"}}
	for name, tc := range map[string]struct {
		answer  canned
		verdict string
		code    string
		status  int
	}{
		"models":         {canned{status: 200, body: `{"data":[]}`}, ProxyReachable, "", 200},
		"no login":       {canned{status: 401, body: `{"error":"no token"}`}, ProxyReachable, "", 401},
		"forbidden":      {canned{status: 403, body: `{"error":"no token"}`}, ProxyReachable, "", 403},
		"challenge":      {canned{status: 403, body: `<html>Just a moment</html>`, header: html}, ProxyEdgeBlocked, "proxy_challenge_403", 403},
		"named":          {canned{status: 403, body: `{}`, header: http.Header{"Cf-Mitigated": {"challenge"}}}, ProxyEdgeBlocked, "proxy_challenge_403", 403},
		"challenge 429":  {canned{status: 429, body: `<!doctype html><html></html>`, header: html}, ProxyEdgeBlocked, "proxy_challenge_403", 429},
		"network":        {canned{status: 403, body: `{"code":"restricted_network","error":"no"}`}, ProxyEdgeBlocked, "restricted_network", 403},
		"portal":         {canned{status: 200, body: `<html>Sign in</html>`, header: html}, ProxyFailed, "unexpected_proxy_response", 200},
		"JSON array":     {canned{status: 200, body: `[]`}, ProxyFailed, "unexpected_proxy_response", 200},
		"plain 401":      {canned{status: 401, body: `denied`}, ProxyFailed, "unexpected_proxy_response", 401},
		"407":            {canned{status: 407, body: `{}`}, ProxyFailed, "proxy_auth_required", 407},
		"refused tunnel": {canned{err: "client error (Connect): tunnel error: proxy authorization required"}, ProxyFailed, "proxy_auth_required", 407},
		"redirect":       {canned{status: 302, header: http.Header{"Location": {"http://portal.example/"}}}, ProxyFailed, "unexpected_proxy_redirect", 302},
		"5xx":            {canned{status: 502, body: `{}`}, ProxyUpstreamError, "upstream_5xx", 502},
		"rate limit":     {canned{status: 429, body: `{"error":"slow down"}`}, ProxyUpstreamError, "unexpected_status", 429},
		"dead":           {canned{err: "connect failed: " + testProxy + " password proxy-secret refused"}, ProxyFailed, "proxy_connect_failed", 0},
		"slow":           {canned{err: "connect failed: operation timed out"}, ProxyFailed, "proxy_timeout", 0},
	} {
		e.on("/v1/models", tc.answer)
		res, err := e.TestProxy(t.Context(), ProxyProbeInput{ProxyURL: " " + testProxy + " "})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Verdict != tc.verdict || res.ErrorCode != tc.code || res.StatusCode != tc.status || res.OK != (tc.verdict == ProxyReachable) || res.Message == "" {
			t.Errorf("%s = %+v", name, res)
		}
		if raw, _ := json.Marshal(res); strings.Contains(string(raw), "proxy-secret") {
			t.Errorf("%s shows the password: %s", name, raw)
		}
		if res.Hub != "grok-hub" || res.Helper != "sub2api-grok-cli" || res.Target != "https://cli-chat-proxy.grok.com/v1/models" || !strings.HasSuffix(res.ProxyDisplay, "@proxy.example.com:8080") {
			t.Errorf("%s = %+v", name, res)
		}
		calls := e.taken()
		if len(calls) != 1 || calls[0].Proxy != testProxy || !calls[0].Ephemeral || calls[0].FollowRedirects || calls[0].Method != http.MethodGet ||
			calls[0].URL != res.Target || calls[0].Header("authorization") != "" || !strings.HasPrefix(calls[0].Header("user-agent"), "grok-shell/") {
			t.Errorf("%s: calls = %+v", name, calls)
		}
	}
}

func TestProxyOfAnAccount(t *testing.T) {
	e := newEnv(t)
	e.on("/v1/models", canned{status: 401, body: `{}`})
	acc := e.account(t, testProxy, 6*time.Hour)
	res, err := e.TestProxy(t.Context(), ProxyProbeInput{AccountID: acc.ID})
	must(t, err)
	calls := e.taken()
	if !res.OK || len(calls) != 1 || calls[0].Proxy != testProxy {
		t.Fatalf("result %+v, calls %+v", res, calls)
	}
	for _, h := range calls[0].Headers {
		if strings.Contains(h[1], acc.Tokens.AccessToken) || strings.Contains(h[1], acc.UserID) || strings.Contains(h[1], acc.Email) {
			t.Errorf("the proxy test shows the account: %v", h)
		}
	}
	const other = "socks5://other.example.com:1080"
	_, err = e.TestProxy(t.Context(), ProxyProbeInput{AccountID: acc.ID, ProxyURL: other})
	must(t, err)
	if calls := e.taken(); len(calls) != 1 || calls[0].Proxy != other {
		t.Errorf("the given proxy was not used: %+v", calls)
	}
	if _, err := e.TestProxy(t.Context(), ProxyProbeInput{AccountID: 999, ProxyURL: other}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown account = %v", err)
	}
}

func TestNothingIsSentWithoutAValidProxy(t *testing.T) {
	e := newEnv(t)
	bare := e.account(t, "", 6*time.Hour)
	for in, code := range map[ProxyProbeInput]string{
		{}:                                       "missing_proxy_url",
		{ProxyURL: "  "}:                         "missing_proxy_url",
		{AccountID: bare.ID}:                     "missing_proxy_url",
		{ProxyURL: "ftp://u:proxy-secret@h.x:1"}: "invalid_proxy_url",
		{ProxyURL: "http://u:proxy-secret@h.x"}:  "invalid_proxy_url",
		{ProxyURL: "http://127.0.0.1:8080"}:      "invalid_proxy_url",
		{ProxyURL: "http://169.254.169.254:80"}:  "invalid_proxy_url",
	} {
		res, err := e.TestProxy(t.Context(), in)
		must(t, err)
		if res.OK || res.Verdict != ProxyInvalid || res.ErrorCode != code || strings.Contains(res.Message, "proxy-secret") {
			t.Errorf("%+v = %+v", in, res)
		}
	}
	if calls := e.taken(); len(calls) != 0 {
		t.Errorf("calls = %s", paths(calls))
	}
}
