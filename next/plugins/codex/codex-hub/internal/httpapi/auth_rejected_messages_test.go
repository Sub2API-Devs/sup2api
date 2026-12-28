package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

// Administrators read why an account needs authorization in their own language;
// API clients keep getting English.
func TestAuthRejectedMessages(t *testing.T) {
	const (
		dead      = "account OAuth token is expired or revoked; re-authorization required"
		deadZh    = "账号 OAuth 令牌已过期或被撤销，需要重新授权"
		noToken   = "the account has no refresh_token; authorize it again"
		noTokenZh = "账号没有 refresh_token，请重新授权"
	)
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	if st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{"native_websocket_enabled": true}); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, raw)
	}
	now := env.upstream.now.Unix()
	expired := makeSyntheticJWT("dead@example.com", "org-dead-1", "plus", "2027-08-01T00:00:00Z", "d1", now-7200, now-3600)
	id, ak := importTestAccount(t, env, admin, map[string]any{
		"name": "dead", "access_token": expired, "id_token": expired, "refresh_token": "rt_revoked",
	})
	noRefresh, _ := importTestAccount(t, env, admin, map[string]any{
		"name": "no refresh token", "access_token": expired, "id_token": expired, "refresh_token": "",
	})
	env.upstream.oauthOverride.Store(upstreamAnswer(http.StatusUnauthorized, `{"error":"invalid_grant"}`))
	check := func(name string, st int, raw []byte, want string) {
		t.Helper()
		e := gjson.GetBytes(raw, "error")
		if st != http.StatusUnauthorized || e.Get("code").Str != "upstream_auth_rejected" || e.Get("type").Str != "invalid_request_error" || !strings.HasPrefix(e.Get("message").Str, want) {
			t.Errorf("%s = %d %s, want message %q", name, st, raw, want)
		}
	}
	english := func(name, msg string) {
		t.Helper()
		if msg == "" || strings.IndexFunc(msg, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
			t.Errorf("%s: client message %q is not English", name, msg)
		}
	}

	// The refusal itself, then the answers of the account it left behind.
	st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, `{"model":"gpt-6-sol","input":"hi"}`)
	check("refused refresh", st, raw, "codex refresh (AUTH_REJECTED): refresh token refused (invalid_grant); authorize the account again")
	english("refused refresh", gjson.GetBytes(raw, "error.message").Str)
	awaitParityAccountStatus(t, env, id, store.StatusAuthExpired)
	st, _, raw = env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, `{"model":"gpt-6-sol","input":"hi"}`)
	check("data plane", st, raw, "codex refresh (AUTH_REJECTED): "+dead)
	english("data plane", gjson.GetBytes(raw, "error.message").Str)
	c := dialTierWS(t, env, ak, "")
	c.turn("gpt-6-sol", "", `"hi"`)
	english("WebSocket", gjson.GetBytes(c.until("error"), "error.message").Str)
	_ = c.conn.Close(websocket.StatusNormalClosure, "")

	account := fmt.Sprintf("/api/v1/accounts/%d", id)
	st, _, raw = env.doJSON(t, http.MethodPost, account+"/refresh-usage", admin, nil, nil)
	check("admin usage", st, raw, dead+" / "+deadZh)
	st, _, raw = env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak, nil, nil)
	check("account usage", st, raw, dead+" / "+deadZh)
	st, _, raw = env.doJSON(t, http.MethodPost, account+"/test", admin, nil, map[string]any{"model": "gpt-6-sol"})
	if msg := gjson.GetBytes(raw, "data.message").Str; st != http.StatusOK || msg != dead+" / "+deadZh {
		t.Errorf("admin test = %d %s", st, raw)
	}

	var refErr *engine.RefreshError
	if _, err := env.eng.RefreshToken(context.Background(), noRefresh, "unauthorized_recovery"); !errors.As(err, &refErr) || refErr.Message != noToken+" / "+noTokenZh {
		t.Errorf("no refresh token: %v", err)
	}
	view, err := env.st.GetAccountViewByID(context.Background(), noRefresh)
	if err != nil || view.StatusReason != noToken+" / "+noTokenZh {
		t.Errorf("status reason = %+v, err %v", view, err)
	}
}
