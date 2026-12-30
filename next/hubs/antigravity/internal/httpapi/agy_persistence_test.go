//go:build linux

package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (env *testHubEnv) refreshUsage(t *testing.T, id int64) (int, string) {
	t.Helper()
	return env.post(t, fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", id), nil)
}

// tokenFiles returns every file below the state directory that holds credentials of agy, finished or half written.
func (env *testHubEnv) tokenFiles(t *testing.T) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(env.stateDir, func(path string, _ fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if name := filepath.Base(path); strings.HasPrefix(name, "antigravity-oauth-token") || strings.HasPrefix(name, ".tmp-") {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// The database is all a Hub needs: another machine with an empty state directory goes on with every account.
func TestEmptyStateDirMigrationRecovery(t *testing.T) {
	t.Parallel()
	old := setupTestHub(t)
	st, raw := old.authorize(t, map[string]any{"proxy_url": testProxy})
	var doc struct {
		Data struct {
			Account struct {
				ID int64 `json:"id"`
			} `json:"account"`
			Key string `json:"account_api_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || st != http.StatusOK {
		t.Fatalf("login = %d %s", st, raw)
	}
	id, key := doc.Data.Account.ID, doc.Data.Key
	if st, _, raw := old.generate(t, key); st != http.StatusOK {
		t.Fatalf("generate = %d %s", st, raw)
	}
	before := old.runtime(t, id)

	check := func(way string, env *testHubEnv) {
		t.Helper()
		seen := len(env.agy.Calls("acp"))
		if st, _, raw := env.generate(t, key); st != http.StatusOK {
			t.Fatalf("%s: generate = %d %s", way, st, raw)
		}
		if st, raw := env.refreshUsage(t, id); st != http.StatusOK || !strings.Contains(raw, "g1-ultra-tier") {
			t.Fatalf("%s: usage = %d %s", way, st, raw)
		}
		starts := env.agy.Calls("acp")
		if len(starts) != seen+1 || starts[seen].Refresh != before.Tokens.RefreshToken || starts[seen].Proxy != testProxy {
			t.Errorf("%s: agy starts %+v", way, starts)
		}
		if n := len(env.agy.Calls("refresh")); n != 0 {
			t.Errorf("%s: %d refreshes although the access token was still good", way, n)
		}
		rt := env.runtime(t, id)
		if a, b := rt.Account, before.Account; rt.Tokens != before.Tokens || rt.ProxyURL != testProxy || a.Status != store.StatusActive ||
			a.Email != b.Email || a.ProjectID != b.ProjectID || a.PlanType != b.PlanType || a.PlanLabel != b.PlanLabel {
			t.Errorf("%s: account %+v, tokens %+v", way, a, rt.Tokens)
		}
		home := acp.AccountDir(env.stateDir, id)
		for path, mode := range map[string]os.FileMode{home: 0o700, filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"): 0o600} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
				t.Errorf("%s: %s: %v, %v", way, path, info, err)
			}
		}
	}

	// The same Hub loses its directory while nothing runs.
	if err := old.eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(old.stateDir); err != nil {
		t.Fatal(err)
	}
	// Another one starts with the database and the master key alone.
	fresh := setupTestHubWithOptions(t, hubOptions{schema: old.schema})
	if entries, err := os.ReadDir(filepath.Join(fresh.stateDir, "accounts")); len(entries) != 0 {
		t.Fatalf("the new state directory is not empty: %v, %v", entries, err)
	}
	check("another machine", fresh)
	if n := len(fresh.agy.Calls("login")); n != 0 {
		t.Errorf("%d logins on the new machine", n)
	}
	// And the whole directory goes once more, this time under a running Hub.
	fresh.putSettings(t, map[string]any{"session_idle_timeout_sec": 60})
	fresh.eng.OnAccountProxyChanged(id) // ends the worker
	if err := os.RemoveAll(fresh.stateDir); err != nil {
		t.Fatal(err)
	}
	check("wiped directory", fresh)
}

// All that agy finds out reaches the database although the refresh token stays the same, and only once.
func TestFullFieldCASWritebackWithoutRTRotation(t *testing.T) {
	t.Parallel()
	const sameRT = "1//same-rt"
	generate := func(t *testing.T, env *testHubEnv, acc *store.AccountWithKey) int {
		st, _, _ := env.generate(t, acc.AccountAPIKey)
		return st
	}
	usage := func(t *testing.T, env *testHubEnv, acc *store.AccountWithKey) int {
		st, _ := env.refreshUsage(t, acc.Account.ID)
		return st
	}
	for name, tc := range map[string]struct {
		call     func(t *testing.T, env *testHubEnv, acc *store.AccountWithKey) int
		stored   store.AccountProfile
		email    string
		behavior func(*agytest.Behavior)
		status   int
		noTier   bool // `agy -p /usage` does not name the subscription
	}{
		"generate":               {call: generate, status: 200},
		"generate, other values": {call: generate, status: 200, email: "former@example.com", stored: store.AccountProfile{ProjectID: "former-project", PlanType: "free-tier", PlanLabel: "Free"}},
		"usage":                  {call: usage, status: 200, noTier: true},
		"failed usage":           {call: usage, status: 502, noTier: true, behavior: func(b *agytest.Behavior) { b.UsageError = "something broke" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			if tc.behavior != nil {
				env.agy.Set(tc.behavior)
			}
			acc := env.addAccount(t, "s", func(in *store.UpsertAccountInput) {
				in.Email, in.AccountProfile, in.Status = tc.email, tc.stored, store.StatusAuthExpired
				in.Tokens = store.TokenPayload{AccessToken: "at_old", RefreshToken: sameRT, ExpiresAt: time.Now().Add(-time.Hour).Unix()}
			})
			for range 2 { // the second time there is nothing new
				if st := tc.call(t, env, acc); st != tc.status {
					t.Fatalf("call = %d, want %d", st, tc.status)
				}
			}
			rt := env.runtime(t, acc.Account.ID)
			a := rt.Account
			if rt.Tokens.RefreshToken != sameRT || !strings.HasPrefix(rt.Tokens.AccessToken, "at_fresh_") || time.Until(time.Unix(rt.Tokens.ExpiresAt, 0)) < 30*time.Minute ||
				a.TokenExpiresAt == nil || a.TokenExpiresAt.Unix() != rt.Tokens.ExpiresAt {
				t.Errorf("tokens %+v, token_expires_at %v", rt.Tokens, a.TokenExpiresAt)
			}
			if tc.status == 200 && (a.Email != "user@example.com" || a.ProjectID != "synth-project-1" || a.Status != store.StatusActive) {
				t.Errorf("account %+v", a)
			}
			if !tc.noTier && (a.PlanType != "g1-ultra-tier" || a.PlanLabel != "Google AI Ultra") {
				t.Errorf("plan %q %q", a.PlanType, a.PlanLabel)
			}
			if writes, refreshes := env.saveStateCalls.Load(), len(env.agy.Calls("refresh")); writes != 1 || refreshes != 1 {
				t.Errorf("%d writes and %d refreshes, want 1 each", writes, refreshes)
			}

			// A late result that belongs to former credentials changes nothing.
			err := env.st.SaveAccountState(context.Background(), acc.Account.ID, "1//outdated-rt", store.AccountStateUpdate{
				RefreshToken: "1//late-rt", AccessToken: "at_late", ExpiresAt: time.Now().Add(9 * time.Hour).Unix(), Email: "late@example.com",
				AccountProfile: store.AccountProfile{ProjectID: "late-project", PlanType: "free-tier", PlanLabel: "Free"},
			})
			if !errors.Is(err, hubcore.ErrCredentialsChanged) {
				t.Errorf("outdated write: %v", err)
			}
			after := env.runtime(t, acc.Account.ID)
			if b := after.Account; after.Tokens != rt.Tokens || b.Email != a.Email || b.ProjectID != a.ProjectID || b.PlanType != a.PlanType || b.PlanLabel != a.PlanLabel || !b.UpdatedAt.Equal(a.UpdatedAt) {
				t.Errorf("an outdated write got through: %+v, %+v", b, after.Tokens)
			}
		})
	}
}

// Homes of logins, imports and proxy tests are gone, with the tokens in them, by the time the answer is there.
func TestEphemeralDirsCleanedImmediately(t *testing.T) {
	t.Parallel()
	const importRT = "1//0gSomeSyntheticRefreshToken0001"
	exchange := func(change func(callback string) string) func(*testing.T, *testHubEnv) int {
		return func(t *testing.T, env *testHubEnv) int {
			sessionID, callback := startLogin(t, env, map[string]any{})
			if files, err := os.ReadDir(filepath.Join(env.stateDir, "oauth-staging")); err != nil || len(files) != 1 {
				t.Fatalf("a waiting login has %d homes, %v", len(files), err)
			}
			st, _ := env.post(t, "/api/v1/oauth/google/exchange", map[string]any{"session_id": sessionID, "callback_url": change(callback)})
			return st
		}
	}
	post := func(path string, body map[string]any) func(*testing.T, *testHubEnv) int {
		return func(t *testing.T, env *testHubEnv) int {
			st, _ := env.post(t, path, body)
			return st
		}
	}
	// The caller hangs up while agy is at work.
	hangUp := func(kind, path string, body map[string]any) func(*testing.T, *testHubEnv) int {
		return func(t *testing.T, env *testHubEnv) int {
			await, release := env.agy.Hold(kind)
			defer release()
			ctx, cancel := context.WithCancel(context.Background())
			raw, _ := json.Marshal(body)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.srv.URL+path, strings.NewReader(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+env.adminKey)
			go func() {
				defer cancel()
				await()
			}()
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
				t.Fatalf("answered %d although agy hangs", resp.StatusCode)
			}
			eventually(t, "the home to go", func() bool {
				entries, _ := os.ReadDir(filepath.Join(env.stateDir, "oauth-staging"))
				return len(entries) == 0
			})
			return 0
		}
	}
	for name, tc := range map[string]struct {
		run    func(*testing.T, *testHubEnv) int
		status int
	}{
		"login":                {exchange(func(callback string) string { return callback }), 200},
		"login, other state":   {exchange(func(string) string { return "https://antigravity.google/oauth-callback?code=c1&state=other" }), 400},
		"login, invalid_grant": {exchange(func(callback string) string { return strings.Replace(callback, "code=c1", "code=bad", 1) }), 400},
		"login, dead proxy":    {post("/api/v1/oauth/google/start", map[string]any{"proxy_url": "http://h.test:1"}), 502},
		"import":               {post("/api/v1/accounts/import", map[string]any{"raw_input": importRT}), 200},
		"import, revoked":      {post("/api/v1/accounts/import", map[string]any{"raw_input": "1//0gSome-revoked-RefreshToken0001"}), 401},
		"import, dead proxy":   {post("/api/v1/accounts/import", map[string]any{"raw_input": importRT, "proxy_url": "http://h.test:1"}), 502},
		"import, hung up":      {hangUp("session/new", "/api/v1/accounts/import", map[string]any{"raw_input": importRT}), 0},
		"proxy":                {post("/api/v1/proxies/test", map[string]any{"proxy_url": testProxy}), 200},
		"proxy, dead":          {post("/api/v1/proxies/test", map[string]any{"proxy_url": "http://h.test:1"}), 502},
		"proxy, hung up":       {hangUp("usage", "/api/v1/proxies/test", map[string]any{"proxy_url": testProxy}), 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			if st := tc.run(t, env); st != tc.status {
				t.Fatalf("answer %d, want %d", st, tc.status)
			}
			env.wantNoStaging(t)
			if left := env.tokenFiles(t); len(left) != 0 {
				t.Errorf("credentials left on disk: %v", left)
			}
			homes := 0
			for _, kind := range []string{"login", "acp", "usage"} {
				for _, call := range env.agy.Calls(kind) {
					homes++
					if _, err := os.Stat(call.Home); !os.IsNotExist(err) {
						t.Errorf("the home of %s is still there: %v", kind, err)
					}
				}
			}
			if homes == 0 {
				t.Error("agy never ran")
			}
		})
	}
}

// An account that is deleted or gets other credentials leaves no process and no file behind.
func TestAccountChangeEndsProcessesAndWipesTheDirectory(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(env *testHubEnv, id int64) (int, string){
		"deleted": func(env *testHubEnv, id int64) (int, string) {
			st, _, raw := doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, id), env.adminKey, nil, nil)
			return st, string(raw)
		},
		"other credentials": func(env *testHubEnv, id int64) (int, string) {
			return env.post(t, "/api/v1/accounts/import", map[string]any{"account_id": id, "raw_input": "1//0gSomeSyntheticRefreshToken0001"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			acc := env.addAccount(t, "d", func(in *store.UpsertAccountInput) { in.Email = "user@example.com" })
			if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusOK || len(env.tokenFiles(t)) != 1 {
				t.Fatalf("generate = %d %s, credentials in %v", st, raw, env.tokenFiles(t))
			}
			worker := env.agy.Calls("acp")[0].PID
			if st, raw := change(env, acc.Account.ID); st != http.StatusOK {
				t.Fatalf("change = %d %s", st, raw)
			}
			waitGone(t, worker)
			if _, err := os.Stat(acp.AccountDir(env.stateDir, acc.Account.ID)); !os.IsNotExist(err) {
				t.Errorf("the account's directory is still there: %v", err)
			}
			if left := env.tokenFiles(t); len(left) != 0 {
				t.Errorf("credentials left on disk: %v", left)
			}
		})
	}
}
