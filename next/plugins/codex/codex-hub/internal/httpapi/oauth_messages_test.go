package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
)

// upstreamAnswer builds a mock handler with a fixed answer.
func upstreamAnswer(status int, body string) *http.HandlerFunc {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	return &h
}

func checkMessage(t *testing.T, name, got, wantPrefix string, wantDetail ...string) {
	t.Helper()
	if !strings.HasPrefix(got, wantPrefix) {
		t.Errorf("%s: message = %q, want prefix %q", name, got, wantPrefix)
	}
	for _, d := range wantDetail {
		if !strings.Contains(got, d) {
			t.Errorf("%s: message = %q, want detail %q", name, got, d)
		}
	}
	for _, secret := range []string{"dev_auth_1", "ABCD-EFGH", "dev_code_ok", "dev_verifier_", "pkce_secret_code", "授权流程请求失败"} {
		if strings.Contains(got, secret) {
			t.Errorf("%s: message %q contains %q", name, got, secret)
		}
	}
}

func TestCodexOAuthErrorsNameTheReasonInBothLanguages(t *testing.T) {
	env := bootHubTestEnv(t)
	tok := loginTestAdmin(t, env)
	start := func() (session, state string) {
		_, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/start", tok, nil, map[string]any{})
		u, err := url.Parse(gjson.GetBytes(raw, "data.authorize_url").Str)
		if err != nil {
			t.Fatal(err)
		}
		return gjson.GetBytes(raw, "data.session_id").Str, u.Query().Get("state")
	}
	exchange := func(session, query string) (int, string, string) {
		st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/exchange", tok, nil, map[string]any{
			"session_id": session, "callback_url": "http://localhost:1455/auth/callback?" + query,
		})
		return st, gjson.GetBytes(raw, "error.code").Str, gjson.GetBytes(raw, "error.message").Str
	}

	session, _ := start()
	st, code, msg := exchange(session, "code=pkce_secret_code&state=other")
	if st != http.StatusBadRequest || code != "state_mismatch" {
		t.Errorf("state mismatch = %d %s", st, code)
	}
	checkMessage(t, "state mismatch", msg, "the callback does not belong to this authorization (state mismatch) / 回调网址不属于本次授权（state 不匹配）")

	// The mismatch burned the session.
	st, code, msg = exchange(session, "code=pkce_secret_code&state=other")
	if st != http.StatusNotFound || code != "session_expired" {
		t.Errorf("expired session = %d %s", st, code)
	}
	checkMessage(t, "expired session", msg, "the authorization session expired; generate a new link / 授权会话已过期")

	session, state := start()
	_, code, msg = exchange(session, "error=access_denied&error_description=user+said+no&state="+url.QueryEscape(state))
	if code != "authorization_failed" {
		t.Errorf("denied authorization code = %s", code)
	}
	checkMessage(t, "denied", msg, "the authorization was denied or failed / 授权被拒绝或失败: ", "access_denied: user said no")

	session, state = start()
	env.upstream.oauthOverride.Store(upstreamAnswer(http.StatusInternalServerError, `{"error":"server_error","error_description":"bad code pkce_secret_code"}`))
	_, code, msg = exchange(session, "code=pkce_secret_code&state="+url.QueryEscape(state))
	if code != "token_exchange_failed" {
		t.Errorf("upstream 500 code = %s", code)
	}
	checkMessage(t, "upstream 500", msg, "token exchange failed / 换取令牌失败: status 500: ", "server_error")

	session, state = start()
	env.upstream.oauthOverride.Store(upstreamAnswer(http.StatusInternalServerError, `{"error":{"message":"stub failure"}}`))
	_, _, msg = exchange(session, "code=pkce_secret_code&state="+url.QueryEscape(state))
	checkMessage(t, "upstream error without a code", msg, "token exchange failed / 换取令牌失败: status 500: stub failure")
}

func TestDeviceOAuthErrorsNameTheReasonInBothLanguages(t *testing.T) {
	env := bootHubTestEnv(t)
	tok := loginTestAdmin(t, env)
	start := func() []byte {
		_, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/start", tok, nil, map[string]any{})
		return raw
	}

	env.upstream.deviceOverride.Store(upstreamAnswer(http.StatusNotFound, `{}`))
	raw := start()
	if code := gjson.GetBytes(raw, "error.code").Str; code != "device_auth_disabled" {
		t.Errorf("device login disabled code = %s", code)
	}
	checkMessage(t, "disabled", gjson.GetBytes(raw, "error.message").Str,
		"device code login is not enabled for this ChatGPT account or workspace / 该 ChatGPT 账号或工作区未启用设备码登录")

	env.upstream.deviceOverride.Store(upstreamAnswer(http.StatusInternalServerError, `{"error":"server_error"}`))
	checkMessage(t, "start 500", gjson.GetBytes(start(), "error.message").Str,
		"device code request failed / 向 OpenAI 申请设备码失败: status 500: ", "server_error")

	approved := upstreamAnswer(http.StatusOK, `{"authorization_code":"dev_code_ok","code_verifier":"dev_verifier_0123456789"}`)
	for _, tc := range []struct {
		name          string
		device, token *http.HandlerFunc
		advance       time.Duration
		status, want  string
		detail        string
	}{
		{name: "poll 400", device: upstreamAnswer(http.StatusBadRequest, `{"error":"bad_request","error_description":"dev_auth_1 ABCD-EFGH a / b"}`),
			status: "error", want: "device code login failed / 设备码登录失败: status 400: ", detail: "bad_request"},
		{name: "approval without code", device: upstreamAnswer(http.StatusOK, `{}`),
			status: "error", want: "the approval response has no authorization_code or code_verifier / 授权响应缺少"},
		{name: "token exchange", device: approved, token: upstreamAnswer(http.StatusInternalServerError, `{"error":"server_error","error_description":"dev_code_ok"}`),
			status: "error", want: "token exchange failed / 换取令牌失败: status 500: ", detail: "server_error"},
		{name: "expired", advance: 24 * time.Hour,
			status: "expired", want: "the device code expired; start again / 设备码已过期"},
	} {
		env.upstream.deviceOverride.Store(nil)
		session := gjson.GetBytes(start(), "data.session_id").Str
		env.upstream.deviceOverride.Store(tc.device)
		env.upstream.oauthOverride.Store(tc.token)
		env.upstream.now = env.upstream.now.Add(tc.advance)
		st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/poll", tok, nil, map[string]any{"session_id": session})
		if st != http.StatusOK || gjson.GetBytes(raw, "data.status").Str != tc.status {
			t.Errorf("%s: poll = %d %s", tc.name, st, raw)
		}
		checkMessage(t, tc.name, gjson.GetBytes(raw, "data.message").Str, tc.want, tc.detail)
	}
}

// Every rejected proxy URL says why in Chinese too, and never echoes the URL.
func TestProxyURLErrorsNameTheReasonInBothLanguages(t *testing.T) {
	for raw, want := range map[string]string{
		"http://u:hunter2@10.0.0.8:8080":        "禁止使用内网、回环或保留 IP 地址",
		"http://u:hunter2@169.254.169.254:80":   "禁止使用云元数据地址",
		"http://u:hunter2@localhost:8080":       "禁止使用 localhost",
		"http://u:hunter2@proxy:8080":           "禁止使用不含域名后缀的内网主机名",
		"http://u:hunter2@proxy.example.com":    "缺少端口",
		"ftp://u:hunter2@proxy.example.com:21":  "协议必须是",
		"http://u:hunter2@p.example.com:80/abc": "不能包含路径",
	} {
		err := crypto.ValidateProxyURLPolicy(raw, false)
		if err == nil || !strings.HasPrefix(err.Error(), "invalid proxy URL: ") ||
			!strings.Contains(err.Error(), " / 代理地址无效："+want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: error = %v, want reason %q", raw, err, want)
		}
	}
}
