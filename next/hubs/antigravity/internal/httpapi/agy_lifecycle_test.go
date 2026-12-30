//go:build linux

package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

const testProxy = "socks5h://user:secret-pw@proxy.test:1080"

func (env *testHubEnv) post(t *testing.T, path string, body map[string]any) (int, string) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+path, env.adminKey, nil, body)
	return st, string(raw)
}

func (env *testHubEnv) runtime(t *testing.T, id int64) *store.AccountRuntime {
	t.Helper()
	rt, err := env.st.GetAccountRuntime(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func (env *testHubEnv) wantNoStaging(t *testing.T) {
	t.Helper()
	if entries, _ := os.ReadDir(filepath.Join(env.stateDir, "oauth-staging")); len(entries) != 0 {
		t.Errorf("%d staging directories left behind", len(entries))
	}
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	eventually(t, "the process to end", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}

func startLogin(t *testing.T, env *testHubEnv, body map[string]any) (sessionID, callback string) {
	t.Helper()
	st, raw := env.post(t, "/api/v1/oauth/google/start", body)
	var doc struct {
		Data struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
			RedirectURI  string `json:"redirect_uri"`
			ExpiresIn    int    `json:"expires_in"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || st != http.StatusOK || doc.Data.ExpiresIn != 600 || doc.Data.RedirectURI != "https://antigravity.google/oauth-callback" {
		t.Fatalf("start = %d %s", st, raw)
	}
	_, state, _ := strings.Cut(doc.Data.AuthorizeURL, "&state=")
	return doc.Data.SessionID, doc.Data.RedirectURI + "?code=c1&state=" + state
}

// What does not belong to the login that was started ends it: the waiting agy, its directory and the session.
func TestRefusedExchangeEndsTheLogin(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc, other := env.addAccount(t, "a", nil), env.addAccount(t, "b", nil)
	for name, tc := range map[string]struct {
		start, exchange map[string]any
		settings        map[string]any
		status          int
		contains        string
	}{
		"other state":    {exchange: map[string]any{"callback_url": "https://antigravity.google/oauth-callback?code=c1&state=other"}, status: 400, contains: "state mismatch"},
		"other proxy":    {start: map[string]any{"proxy_url": testProxy}, exchange: map[string]any{"proxy_url": "http://other.test:1"}, status: 400, contains: "proxy cannot be changed"},
		"proxy dropped":  {start: map[string]any{"proxy_url": testProxy}, exchange: map[string]any{"clear_proxy": true}, status: 400, contains: "proxy cannot be changed"},
		"other account":  {start: map[string]any{"account_id": acc.Account.ID}, exchange: map[string]any{"account_id": other.Account.ID}, status: 400, contains: "account_mismatch"},
		"refused code":   {exchange: map[string]any{"callback_url": "code=bad-1"}, status: 400, contains: "oauth_exchange_failed"},
		"proxy required": {settings: map[string]any{"require_proxy": true}, status: 400, contains: "invalid_oauth_session"},
	} {
		if tc.start == nil {
			tc.start = map[string]any{}
		}
		before := len(env.agy.Calls("login"))
		sessionID, callback := startLogin(t, env, tc.start)
		pid := env.agy.Calls("login")[before].PID
		if tc.settings != nil {
			env.putSettings(t, tc.settings)
			waitGone(t, pid) // at once, not when somebody comes back with the code
			env.putSettings(t, map[string]any{"require_proxy": false})
		}
		body := map[string]any{"session_id": sessionID, "callback_url": callback}
		for key, value := range tc.exchange {
			body[key] = value
		}
		if body["callback_url"] == "code=bad-1" {
			body["callback_url"] = strings.Replace(callback, "code=c1", "code=bad-1", 1)
		}
		st, raw := env.post(t, "/api/v1/oauth/google/exchange", body)
		if st != tc.status || !strings.Contains(raw, tc.contains) || strings.Contains(raw, "secret-pw") {
			t.Errorf("%s: exchange = %d %s", name, st, raw)
		}
		waitGone(t, pid)
		env.wantNoStaging(t)
		body["callback_url"] = callback
		if st, raw := env.post(t, "/api/v1/oauth/google/exchange", body); st != http.StatusBadRequest {
			t.Errorf("%s: another exchange = %d %s", name, st, raw)
		}
	}
	if _, total, err := env.st.ListAccounts(context.Background(), store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 2 {
		t.Fatalf("%d accounts, %v", total, err)
	}
}

func TestLoginAndImportStoreTheAccount(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	check := func(way, refresh string, st int, raw string) {
		t.Helper()
		var doc struct {
			Data struct {
				Account struct {
					ID int64 `json:"id"`
				} `json:"account"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil || st != http.StatusOK {
			t.Fatalf("%s = %d %s", way, st, raw)
		}
		rt := env.runtime(t, doc.Data.Account.ID)
		a := rt.Account
		if a.Email != "user@example.com" || a.PlanType != "g1-ultra-tier" || a.PlanLabel != "Google AI Ultra" || a.ProjectID != "synth-project-1" || a.Status != store.StatusActive {
			t.Errorf("%s: account %+v", way, a)
		}
		if rt.Tokens.RefreshToken != refresh || rt.Tokens.AccessToken == "" || time.Until(time.Unix(rt.Tokens.ExpiresAt, 0)) < 30*time.Minute || rt.ProxyURL != testProxy {
			t.Errorf("%s: tokens %+v, proxy %q", way, rt.Tokens, rt.ProxyURL)
		}
		env.wantNoStaging(t)
	}
	st, raw := env.authorize(t, map[string]any{"proxy_url": testProxy})
	check("login", "1//0gLogin-c1", st, raw)
	// The same address in another case is the same account, and keeps its proxy.
	env.agy.Set(func(b *agytest.Behavior) { b.Email, b.Rotate = "USER@example.com", "1//0gRotatedAtOnce" })
	st, raw = env.post(t, "/api/v1/accounts/import", map[string]any{"raw_input": "1//0gSomeSyntheticRefreshToken0001"})
	check("import", "1//0gRotatedAtOnce", st, raw)
	if _, total, err := env.st.ListAccounts(context.Background(), store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 1 {
		t.Fatalf("%d accounts, %v", total, err)
	}
	for body, want := range map[string]struct {
		status int
		code   string
	}{
		`{"raw_input":"1//0gSome-revoked-RefreshToken0001"}`:                                           {401, "upstream_auth_rejected"},
		`{"raw_input":"1//0gSomeSyntheticRefreshToken0001","proxy_url":"http://u:secret-pw@h.test:1"}`: {502, "proxy_error"},
	} {
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, body)
		if st != want.status || !strings.Contains(string(raw), want.code) || strings.Contains(string(raw), "secret-pw") || strings.Contains(string(raw), "1//0gSome") {
			t.Errorf("import %s = %d %s", body, st, raw)
		}
		env.wantNoStaging(t)
	}
}

func TestProxyTestEndpoint(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "p", func(in *store.UpsertAccountInput) { in.ProxyURL = testProxy })
	var ok struct {
		Data struct {
			OK        bool   `json:"ok"`
			Status    string `json:"status"`
			Code      int    `json:"status_code"`
			LatencyMs int64  `json:"latency_ms"`
			TargetURL string `json:"target_url"`
			Message   string `json:"message"`
			Egress    struct {
				Verdict   string `json:"verdict"`
				ProxyHost string `json:"proxy_host"`
			} `json:"egress"`
		} `json:"data"`
	}
	// Without an address in the request the account's own proxy is meant.
	for _, body := range []map[string]any{{"proxy_url": testProxy}, {"account_id": acc.Account.ID}} {
		st, raw := env.post(t, "/api/v1/proxies/test", body)
		if err := json.Unmarshal([]byte(raw), &ok); err != nil || st != http.StatusOK {
			t.Fatalf("test = %d %s", st, raw)
		}
		d := ok.Data
		if !d.OK || d.Status != "ok" || d.Code != 200 || d.LatencyMs < 1 || d.TargetURL != "https://daily-cloudcode-pa.googleapis.com" || d.Message == "" || d.Egress.Verdict == "" || d.Egress.ProxyHost != "proxy.test" {
			t.Fatalf("answer %s", raw)
		}
	}
	for proxy, want := range map[string]struct {
		status int
		code   string
	}{
		"":                                 {400, "invalid_request"},
		"ftp://x.test":                     {400, "invalid_proxy_url"},
		"http://u:secret-pw@h.test:1":      {502, "proxy_error"},
		"http://u:secret-pw@waf:80":        {403, "waf_blocked"},
		"socks5h://u:secret-pw@region:108": {403, "unsupported_location"},
	} {
		if st, raw := env.post(t, "/api/v1/proxies/test", map[string]any{"proxy_url": proxy}); st != want.status || !strings.Contains(raw, want.code) || strings.Contains(raw, "secret-pw") {
			t.Errorf("%q = %d %s, want %+v", proxy, st, raw, want)
		}
	}
	if st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/proxies/test", acc.AccountAPIKey, nil, map[string]any{"proxy_url": testProxy}); st != http.StatusForbidden && st != http.StatusUnauthorized {
		t.Errorf("with an account key = %d %s", st, raw)
	}
	env.wantNoStaging(t)
}

// Another proxy, or none, ends the running agy and its login at once and leaves nothing of it on disk.
func TestProxyChangeEndsProcessesAndWipesTheDirectory(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]map[string]any{"other proxy": {"proxy_url": "http://other.test:3128"}, "no proxy": {"clear_proxy": true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			acc := env.addAccount(t, "p", func(in *store.UpsertAccountInput) { in.ProxyURL = testProxy })
			id := acc.Account.ID
			if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
				t.Fatalf("generate = %d %s", st, raw)
			}
			startLogin(t, env, map[string]any{"account_id": id})
			worker, login := env.agy.Calls("acp")[0].PID, env.agy.Calls("login")[0].PID
			// agy has rotated the refresh token since, and no call has brought it back.
			token := filepath.Join(acp.AccountDir(env.stateDir, id), ".gemini", "antigravity-cli", "antigravity-oauth-token")
			if err := os.WriteFile(token, []byte(`{"token":{"access_token":"at_rotated","refresh_token":"rt_rotated","expiry":"2099-01-01T00:00:00Z"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if st, _, raw := doJSON(t, http.MethodPatch, env.srv.URL+"/api/v1/account/self", acc.AccountAPIKey, nil, change); st != http.StatusOK {
				t.Fatalf("PATCH = %d %s", st, raw)
			}
			waitGone(t, worker)
			waitGone(t, login)
			env.wantNoStaging(t)
			if _, err := os.Stat(acp.AccountDir(env.stateDir, id)); !os.IsNotExist(err) {
				t.Errorf("the account's directory is still there: %v", err)
			}
			if rt := env.runtime(t, id); rt.Tokens.RefreshToken != "rt_rotated" || rt.Tokens.AccessToken != "at_rotated" {
				t.Errorf("the rotated token is lost: %+v", rt.Tokens)
			}
			// The next call builds everything again from the database and goes the new way.
			if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
				t.Fatalf("generate afterwards = %d %s", st, raw)
			}
			want, _ := change["proxy_url"].(string)
			if calls := env.agy.Calls("acp"); len(calls) != 2 || calls[1].Proxy != want || calls[1].Refresh != "rt_rotated" {
				t.Errorf("agy starts %+v", calls)
			}
		})
	}
}

// require_proxy leaves no agy running that shows the Hub's own address.
func TestRequireProxyEndsUnproxiedWorkersAtOnce(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	bare := env.addAccount(t, "bare", nil)
	proxied := env.addAccount(t, "proxied", func(in *store.UpsertAccountInput) { in.ProxyURL = testProxy })
	for _, key := range []string{bare.AccountAPIKey, proxied.AccountAPIKey} {
		if st, _, raw := env.generate(t, key); st != http.StatusOK {
			t.Fatalf("generate = %d %s", st, raw)
		}
	}
	env.putSettings(t, map[string]any{"require_proxy": true})
	waitGone(t, env.agy.Calls("acp")[0].PID)
	if env.eng.HasActiveSession(bare.Account.ID) || !env.eng.HasActiveSession(proxied.Account.ID) {
		t.Fatal("the wrong worker was ended")
	}
	if st, _, raw := env.generate(t, bare.AccountAPIKey); st != http.StatusBadGateway || !strings.Contains(raw, "proxy_error") {
		t.Fatalf("generate without a proxy = %d %s", st, raw)
	}
	if st, raw := env.post(t, "/api/v1/oauth/google/start", map[string]any{}); st != http.StatusBadRequest || !strings.Contains(raw, "proxy_required") {
		t.Errorf("start without a proxy = %d %s", st, raw)
	}
	if st, raw := env.post(t, "/api/v1/oauth/google/start", map[string]any{"account_id": bare.Account.ID}); st != http.StatusBadGateway || !strings.Contains(raw, "proxy_error") {
		t.Errorf("start for an account without a proxy = %d %s", st, raw)
	}
	if n := len(env.agy.Calls("login")); n != 0 {
		t.Errorf("%d logins were started", n)
	}
}

// All that agy finds out reaches the database although the refresh token stays the same, and only once.
func TestAccountStateReachesTheDatabaseWithoutRotation(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(env *testHubEnv, acc *store.AccountWithKey) (int, string){
		"generate": func(env *testHubEnv, acc *store.AccountWithKey) (int, string) {
			st, _, raw := env.generate(t, acc.AccountAPIKey)
			return st, raw
		},
		"usage": func(env *testHubEnv, acc *store.AccountWithKey) (int, string) {
			return env.post(t, fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", acc.Account.ID), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			acc := env.addAccount(t, "s", func(in *store.UpsertAccountInput) {
				in.Email, in.AccountProfile, in.Tokens.ExpiresAt = "", store.AccountProfile{}, time.Now().Add(-time.Hour).Unix()
			})
			for range 2 {
				if st, raw := call(env, acc); st != http.StatusOK {
					t.Fatalf("call = %d %s", st, raw)
				}
			}
			rt := env.runtime(t, acc.Account.ID)
			if rt.Tokens.RefreshToken != "rt_s" || !strings.HasPrefix(rt.Tokens.AccessToken, "at_fresh_") || time.Until(time.Unix(rt.Tokens.ExpiresAt, 0)) < 30*time.Minute {
				t.Errorf("tokens %+v", rt.Tokens)
			}
			if a := rt.Account; a.Email != "user@example.com" || a.ProjectID != "synth-project-1" || (name == "generate" && a.PlanType != "g1-ultra-tier") {
				t.Errorf("account %+v", a)
			}
			if n := env.saveStateCalls.Load(); n != 1 {
				t.Errorf("%d writes, want 1", n)
			}
			if n := len(env.agy.Calls("refresh")); n != 1 {
				t.Errorf("%d refreshes, want 1", n)
			}
		})
	}
}

// A Hub that comes up with an empty state directory goes on as if nothing had happened.
func TestEmptyStateDirectoryIsRebuiltFromTheDatabase(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "r", nil)
	if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
		t.Fatalf("generate = %d %s", st, raw)
	}
	env.putSettings(t, map[string]any{"require_proxy": true}) // ends the worker
	env.putSettings(t, map[string]any{"require_proxy": false})
	if err := os.RemoveAll(filepath.Join(env.stateDir, "accounts")); err != nil {
		t.Fatal(err)
	}
	if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
		t.Fatalf("generate with an empty state directory = %d %s", st, raw)
	}
	calls := env.agy.Calls("acp")
	if len(calls) != 2 || calls[1].Refresh != "rt_r" || len(env.agy.Calls("refresh")) != 0 {
		t.Fatalf("agy starts %+v, %d refreshes", calls, len(env.agy.Calls("refresh")))
	}
	if rt := env.runtime(t, acc.Account.ID); rt.Tokens.RefreshToken != "rt_r" || rt.Tokens.AccessToken != "at_r" {
		t.Fatalf("tokens %+v", rt.Tokens)
	}
}

func TestOnlyImagesCanBeAttached(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "m", nil)
	for part, want := range map[string]int{
		`{"inlineData":{"mimeType":"image/png","data":"AAAA"}}`:         200,
		`{"inline_data":{"mime_type":"application/pdf","data":"AAAA"}}`: 400,
		`{"inlineData":{"mimeType":"audio/wav","data":"AAAA"}}`:         400,
		`{"inlineData":{"mimeType":"video/mp4","data":"AAAA"}}`:         400,
		`{"fileData":{"fileUri":"gs://b/o"}}`:                           400,
	} {
		body := `{"contents":[{"role":"user","parts":[{"text":"look"},` + part + `]}]}`
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, body)
		if st != want || (want == 400 && !strings.Contains(string(raw), `"invalid_request"`)) {
			t.Errorf("%s = %d %s", part, st, raw)
		}
	}
	if v := env.view(t, acc.Account.ID); v.LastError != "" || v.Status != store.StatusActive {
		t.Errorf("the account is blamed: %q %q", v.Status, v.LastError)
	}
}
