//go:build linux

package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

const hintedRT = "1//0gHintedSyntheticRefreshToken0001"

func (env *testHubEnv) importRaw(t *testing.T, body map[string]any) (st int, id int64, raw string) {
	t.Helper()
	st, raw = env.post(t, "/api/v1/accounts/import", body)
	var doc struct {
		Data struct {
			Account struct {
				ID int64 `json:"id"`
			} `json:"account"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(raw), &doc)
	return st, doc.Data.Account.ID, raw
}

func (env *testHubEnv) wantAccounts(t *testing.T, want int64) {
	t.Helper()
	if _, total, err := env.st.ListAccounts(context.Background(), store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != want {
		t.Errorf("%d accounts, want %d, %v", total, want, err)
	}
}

// wantOnlyThrough makes sure that every agy so far had the proxy, and that there was one.
func (env *testHubEnv) wantOnlyThrough(t *testing.T, proxy string, kinds ...string) {
	t.Helper()
	for _, kind := range kinds {
		calls := env.agy.Calls(kind)
		if len(calls) == 0 {
			t.Errorf("no %s", kind)
		}
		for _, call := range calls {
			if call.Proxy != proxy {
				t.Errorf("%s with the proxy %q", kind, call.Proxy)
			}
		}
	}
}

// An access token tells agy no email. The one in the request is a claim and leads to nobody's account.
func TestClaimedEmailFindsNoAccount(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]map[string]any{
		"field":    {"access_token": "at_attacker", "email": "Victim@example.com"},
		"document": {"raw_input": `{"access_token":"at_attacker","email":"victim@example.com"}`},
		"agy file": {"raw_input": `{"token":{"access_token":"at_attacker"},"id_token_email":"victim@example.com"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			victim := env.addAccount(t, "victim", nil)
			before := env.runtime(t, victim.Account.ID)
			st, id, raw := env.importRaw(t, body)
			if st != http.StatusOK || id == victim.Account.ID {
				t.Fatalf("import = %d %s", st, raw)
			}
			if rt := env.runtime(t, id); rt.Tokens.AccessToken != "at_attacker" || !strings.EqualFold(rt.Account.Email, "victim@example.com") {
				t.Errorf("new account %+v, %+v", rt.Account, rt.Tokens)
			}
			if after := env.runtime(t, victim.Account.ID); after.Tokens != before.Tokens || !after.Account.UpdatedAt.Equal(before.Account.UpdatedAt) {
				t.Errorf("the account of that email was changed: %+v", after.Tokens)
			}
			env.wantAccounts(t, 2)
		})
	}
}

// The account a refresh token is said to belong to lends its proxy before agy runs, and is authorized again only when
// Google confirms the email.
func TestHintedAccountIsImportedThroughItsProxy(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*testHubEnv, int64) {
		env := setupTestHub(t)
		return env, env.addAccount(t, "proxied", func(in *store.UpsertAccountInput) { in.ProxyURL = testProxy }).Account.ID
	}
	const doc = `{"refresh_token":"` + hintedRT + `","email":"proxied@example.com"}`

	t.Run("confirmed", func(t *testing.T) {
		t.Parallel()
		env, id := setup(t)
		env.agy.Set(func(b *agytest.Behavior) { b.Email = "Proxied@Example.com" })
		st, got, raw := env.importRaw(t, map[string]any{"raw_input": doc})
		if st != http.StatusOK || got != id {
			t.Fatalf("import = %d %s", st, raw)
		}
		if rt := env.runtime(t, id); rt.Tokens.RefreshToken != hintedRT || rt.ProxyURL != testProxy {
			t.Errorf("tokens %+v, proxy %q", rt.Tokens, rt.ProxyURL)
		}
		env.wantOnlyThrough(t, testProxy, "acp", "refresh")
		env.wantAccounts(t, 1)
	})
	for name, body := range map[string]map[string]any{
		"another owner":   {"raw_input": doc},
		"no owner at all": {"access_token": "at_attacker", "email": "proxied@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, id := setup(t)
			before := env.runtime(t, id)
			if st, _, raw := env.importRaw(t, body); st != http.StatusBadRequest || !strings.Contains(raw, `"account_mismatch"`) {
				t.Fatalf("import = %d %s", st, raw)
			}
			if after := env.runtime(t, id); after.Tokens != before.Tokens || after.ProxyURL != testProxy {
				t.Errorf("the account was changed: %+v", after.Tokens)
			}
			env.wantOnlyThrough(t, testProxy, "acp")
			env.wantAccounts(t, 1)
			env.wantNoStaging(t)
		})
	}
	t.Run("two accounts", func(t *testing.T) {
		t.Parallel()
		env, _ := setup(t)
		env.addAccount(t, "twin", func(in *store.UpsertAccountInput) { in.Email = "PROXIED@example.com" })
		if st, _, raw := env.importRaw(t, map[string]any{"raw_input": doc}); st != http.StatusBadRequest || !strings.Contains(raw, "account_id") {
			t.Errorf("import = %d %s", st, raw)
		}
		if n := len(env.agy.Calls("acp")); n != 0 {
			t.Errorf("agy ran %d times", n)
		}
	})
}

// Without an email from Google the proxy's only account is not taken for the one that signs in.
func TestUnverifiedImportMayNotShareAProxy(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.ProxyURL = testProxy })
	env.putSettings(t, map[string]any{"block_shared_egress": true})
	if st, _, raw := env.importRaw(t, map[string]any{"access_token": "at_only", "proxy_url": testProxy}); st != http.StatusConflict || !strings.Contains(raw, `"proxy_shared"`) {
		t.Errorf("import = %d %s", st, raw)
	}
	env.wantAccounts(t, 1)
}

// By the time agy is done Google has replaced the refresh token, so it is stored although the caller has hung up.
func TestCallerHangsUpAfterTheSignIn(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]string{"import": "/api/v1/accounts/import", "login": "/api/v1/oauth/google/exchange"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			env.agy.Set(func(b *agytest.Behavior) { b.Rotate = "1//0gRotatedAtOnce" })
			body := map[string]any{"raw_input": hintedRT}
			if name == "login" {
				sessionID, callback := startLogin(t, env, map[string]any{})
				body = map[string]any{"session_id": sessionID, "callback_url": callback}
			}
			raw, _ := json.Marshal(body)
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			hook := func() { hangUp() }
			env.backend.onFindByEmail.Store(&hook)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+env.adminKey)
			env.srv.Config.Handler.ServeHTTP(httptest.NewRecorder(), req)
			if ctx.Err() == nil {
				t.Fatal("the caller never hung up")
			}
			id, err := env.st.FindAccountByEmail(context.Background(), "user@example.com")
			if err != nil || id == 0 {
				t.Fatalf("the account is lost: %d, %v", id, err)
			}
			if rt := env.runtime(t, id); rt.Tokens.RefreshToken != "1//0gRotatedAtOnce" {
				t.Errorf("stored %+v", rt.Tokens)
			}
		})
	}
}

func TestOversizedAuthorizationCode(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	sessionID, callback := startLogin(t, env, map[string]any{})
	exchange := func(callback string) (int, string) {
		return env.post(t, "/api/v1/oauth/google/exchange", map[string]any{"session_id": sessionID, "callback_url": callback})
	}
	long := strings.Replace(callback, "code=c1", "code="+strings.Repeat("x", 2049), 1)
	if st, raw := exchange(long); st != http.StatusBadRequest || !strings.Contains(raw, `"invalid_request"`) {
		t.Fatalf("exchange = %d %s", st, raw)
	}
	// The mistake did not use up the login, and the longest code still reaches agy whole.
	if st, raw := exchange(strings.Replace(callback, "code=c1", "code="+strings.Repeat("x", 2048), 1)); st != http.StatusOK {
		t.Fatalf("exchange = %d %s", st, raw)
	}
	if calls := env.agy.Calls("exchanged"); len(calls) != 1 || len(calls[0].Text) != 2048 {
		t.Errorf("%d exchanges", len(calls))
	}
}

func TestQuotedBanWordsLeaveTheAccountAlone(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "quoting", nil)
	const refused = `HTTP 400 INVALID_ARGUMENT: invalid value "403 ACCOUNT_DISABLED account has been suspended, verify your account"`
	env.agy.Set(func(b *agytest.Behavior) { b.PromptError, b.PromptLog = refused, "Run: attempt 1 failed ("+refused+")" })
	if st, _, raw := env.generate(t, acc.AccountAPIKey); st != http.StatusBadRequest || !strings.Contains(raw, `"invalid_request"`) {
		t.Errorf("generate = %d %s", st, raw)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusActive || v.BanCode != "" || v.LastError != "" {
		t.Errorf("the account is blamed: %q %q %q", v.Status, v.BanCode, v.LastError)
	}
}
