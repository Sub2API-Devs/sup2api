package httpapi_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// OpenAI refuses the refresh token while the access token still has a minute to live: the conversation keeps
// its upstream session, and /oauth/token is asked again only once the access token has expired.
func TestRejectedEarlyRefreshKeepsSessionUntilExpiry(t *testing.T) {
	const responsesPath = "/backend-api/codex/responses"
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	if st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{"native_websocket_enabled": true}); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, raw)
	}
	// Conversations without a client session ID get a thread time hashed into January and February 2026,
	// capped at the current time: start later, so that the cap does not move it between turns.
	const start = 60 * 24 * time.Hour
	env.upstream.clockSkew.Store(int64(start))
	now := env.upstream.hubNow()
	expiring := makeSyntheticJWT("early@example.com", "org-early-1", "plus", "2027-08-01T00:00:00Z", "e1", now.Add(-time.Hour).Unix(), now.Add(6*time.Minute).Unix())
	_, ak := importTestAccount(t, env, admin, map[string]any{
		"name": "early", "access_token": expiring, "id_token": expiring, "refresh_token": "rt_early",
	})
	var refused atomic.Int32
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	env.upstream.oauthOverride.Store(&refuse)

	message := func(role, kind, text string) map[string]any {
		return map[string]any{"type": "message", "role": role, "content": []map[string]any{{"type": kind, "text": text}}}
	}
	var history []map[string]any
	turn := func(text string) (int, []byte) {
		t.Helper()
		history = append(history, message("user", "input_text", text))
		st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-6-sol", "input": history})
		history = append(history, message("assistant", "output_text", "hello from codex-hub"))
		return st, raw
	}

	var session string
	for i, text := range []string{"opening question", "first question", "second question", "third question"} {
		if i == 1 { // the session exists and is not idle yet; one minute of the access token is left
			env.upstream.clockSkew.Store(int64(start + 5*time.Minute))
		}
		if st, raw := turn(text); st != http.StatusOK {
			t.Fatalf("%s = %d %s", text, st, raw)
		}
		req, _ := env.upstream.lastRequestForPath(responsesPath)
		got := req.Headers.Get("Session-Id")
		if got == "" || (session != "" && got != session) {
			t.Fatalf("%s: upstream session-id %q, want %q", text, got, session)
		}
		session = got
	}
	c := dialTierWS(t, env, ak, `{"model":"gpt-6-sol","first_user_text":"hi"}`)
	for range 2 {
		c.turn("gpt-6-sol", "", `"hi"`)
		c.until("response.completed")
	}
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
	if got := refused.Load(); got != 1 {
		t.Fatalf("refresh requests before expiry = %d, want 1", got)
	}

	env.upstream.clockSkew.Store(int64(start + 7*time.Minute))
	st, raw := turn("fourth question")
	if st != http.StatusUnauthorized || gjson.GetBytes(raw, "error.code").Str != "upstream_auth_rejected" || refused.Load() != 2 {
		t.Fatalf("expired turn = %d %s after %d refresh requests, want 401 upstream_auth_rejected after 2", st, raw, refused.Load())
	}

	env.upstream.oauthOverride.Store(nil)
	issued := env.upstream.refreshCalls.Load()
	if st, raw := turn("fifth question"); st != http.StatusOK || env.upstream.refreshCalls.Load() != issued+1 {
		t.Fatalf("recovered turn = %d %s, new tokens issued %d", st, raw, env.upstream.refreshCalls.Load()-issued)
	}
}
