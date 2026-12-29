package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func (m *mockOpenAIUpstream) countRequests(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.requests {
		if r.Path == path {
			n++
		}
	}
	return n
}

// An observed account status never answers a call locally: every entry point reaches
// the upstream, and a success brings the account back to active.
func TestObservedAccountStatusNeverBlocksCalls(t *testing.T) {
	const (
		responsesPath = "/backend-api/codex/responses"
		imagesPath    = "/backend-api/codex/images/generations"
	)
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	ctx := context.Background()
	if st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{"native_websocket_enabled": true}); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, raw)
	}
	id, ak := importTestAccount(t, env, admin, nil)
	account := fmt.Sprintf("/api/v1/accounts/%d", id)

	call := func(method, path, bearer string, body any) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			st, _, raw := env.doJSON(t, method, path, bearer, nil, body)
			if st != http.StatusOK || gjson.GetBytes(raw, "data.ok").Raw == "false" {
				t.Fatalf("%s %s = %d %s", method, path, st, raw)
			}
		}
	}
	reaches := func(path string, run func(*testing.T)) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			before := env.upstream.countRequests(path)
			run(t)
			if env.upstream.countRequests(path) == before {
				t.Fatalf("no request reached upstream %s", path)
			}
		}
	}
	webSocket := func(t *testing.T) {
		t.Helper()
		before, _ := env.upstream.recordedWSFrames()
		c := dialTierWS(t, env, ak, `{"model":"gpt-6-sol","first_user_text":"hi"}`)
		c.turn("gpt-6-sol", "", `"hi"`)
		c.until("response.completed")
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
		if after, _ := env.upstream.recordedWSFrames(); len(after) <= len(before) {
			t.Fatal("no WebSocket frame reached upstream")
		}
	}
	responses := map[string]any{"model": "gpt-6-sol", "input": "hi"}

	for _, status := range []string{store.StatusAuthExpired, store.StatusRateLimited, store.StatusError} {
		for _, tc := range []struct {
			name string
			run  func(*testing.T)
			want string
		}{
			{"http responses", reaches(responsesPath, call(http.MethodPost, "/v1/responses", ak, responses)), store.StatusActive},
			{"websocket responses", webSocket, store.StatusActive},
			{"images", reaches(imagesPath, call(http.MethodPost, "/v1/images/generations", ak, map[string]any{"model": "gpt-image-2", "prompt": "a cat"})), store.StatusActive},
			{"admin model test", reaches(responsesPath, call(http.MethodPost, account+"/test", admin, map[string]any{"model": "gpt-6-sol", "transport": "http"})), store.StatusActive},
			{"consume reset credit", call(http.MethodPost, "/api/v1/account/reset-credits/consume", ak, nil), store.StatusActive},
			{"admin consume reset credit", call(http.MethodPost, account+"/reset-credits/consume", admin, nil), store.StatusActive},
			{"account info", call(http.MethodGet, "/api/v1/account/info", ak, nil), status},
			{"account self", call(http.MethodGet, "/api/v1/account/self", ak, nil), status},
			{"account usage", call(http.MethodGet, "/api/v1/account/usage", ak, nil), ""},
			{"admin usage", call(http.MethodPost, account+"/refresh-usage", admin, nil), ""},
			{"list reset credits", call(http.MethodGet, "/api/v1/account/reset-credits", ak, nil), ""},
		} {
			t.Run(status+"/"+tc.name, func(t *testing.T) {
				if ok, err := env.st.TransitionAccountStatus(ctx, id, status, "observed"); err != nil || !ok {
					t.Fatalf("set %s: %v %v", status, ok, err)
				}
				tc.run(t)
				want := tc.want
				if want == "" && status != store.StatusRateLimited {
					want = store.StatusActive // a readable quota proves the credentials, not that the window reopened
				}
				if want != "" {
					awaitParityAccountStatus(t, env, id, want)
				}
			})
		}
	}
}

// An auth_expired account whose access token is dead refreshes for real and recovers when OpenAI accepts it.
func TestAuthExpiredAccountWithDeadTokenRefreshesLive(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	now := env.upstream.now
	expired := makeSyntheticJWT("dead@example.com", "org-dead-1", "plus", "2027-08-01T00:00:00Z", "d1", now.Add(-2*time.Hour).Unix(), now.Add(-time.Hour).Unix())
	for _, tc := range []struct {
		name string
		path func(id int64) string
		self bool
		body any
	}{
		{"responses", func(int64) string { return "/v1/responses" }, true, map[string]any{"model": "gpt-6-sol", "input": "hi"}},
		{"admin test", func(id int64) string { return fmt.Sprintf("/api/v1/accounts/%d/test", id) }, false, map[string]any{"transport": "http"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, ak := importTestAccount(t, env, admin, map[string]any{
				"name": tc.name, "access_token": expired, "id_token": expired, "refresh_token": "rt_" + tc.name,
			})
			if ok, err := env.st.TransitionAccountStatus(context.Background(), id, store.StatusAuthExpired, "refused earlier"); err != nil || !ok {
				t.Fatalf("set auth_expired: %v %v", ok, err)
			}
			bearer := admin
			if tc.self {
				bearer = ak
			}
			before := env.upstream.refreshCalls.Load()
			st, _, raw := env.doJSON(t, http.MethodPost, tc.path(id), bearer, nil, tc.body)
			if st != http.StatusOK || gjson.GetBytes(raw, "data.ok").Raw == "false" {
				t.Fatalf("call = %d %s", st, raw)
			}
			if got := env.upstream.refreshCalls.Load() - before; got != 1 {
				t.Fatalf("live refreshes = %d, want 1", got)
			}
			awaitParityAccountStatus(t, env, id, store.StatusActive)
		})
	}
}

// Codex plugins up to 0.9.6 PATCH a status along with the metadata: the metadata applies, the status is ignored.
func TestPatchIgnoresAccountStatus(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	id, ak := importTestAccount(t, env, admin, nil)
	for _, target := range []struct{ path, bearer string }{
		{fmt.Sprintf("/api/v1/accounts/%d", id), admin},
		{"/api/v1/account/self", ak},
	} {
		for _, status := range store.AllAccountStatuses {
			if ok, err := env.st.TransitionAccountStatus(context.Background(), id, status, "observed"); err != nil || !ok {
				t.Fatalf("set %s: %v %v", status, ok, err)
			}
			name := "renamed-" + status
			st, _, raw := env.doJSON(t, http.MethodPatch, target.path, target.bearer, nil, map[string]any{
				"name": name, "proxy_url": "http://puser:ppass@198.51.100.7:8080", "status": "disabled", "status_reason": "admin:disabled",
			})
			if st != http.StatusOK || gjson.GetBytes(raw, "data.name").Str != name || !gjson.GetBytes(raw, "data.has_proxy").Bool() {
				t.Fatalf("PATCH %s = %d %s", target.path, st, raw)
			}
			view, err := env.st.GetAccountViewByID(context.Background(), id)
			if err != nil || view.Status != status || view.StatusReason != "observed" {
				t.Fatalf("PATCH %s changed the status: %+v, err %v; want %s", target.path, view, err, status)
			}
		}
	}
	if st, _, raw := env.doJSON(t, http.MethodGet, "/api/v1/overview", admin, nil, nil); st != http.StatusOK || gjson.GetBytes(raw, "data.disabled").Exists() {
		t.Fatalf("overview = %d %s, want no disabled counter", st, raw)
	}
}
