package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// A request that read the account before its reauthorization, and comes late, must not bring the former token back.
func TestStaleGenerationTurnNeverOverwritesDatabaseRefreshToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := setupTestHub(t)
	id := env.addAccount(t, "x", func(in *store.UpsertAccountInput) { in.Tokens.RefreshToken = "rt-OLD" }).Account.ID
	stale, err := env.eng.LoadAccount(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	err = env.eng.ChangeAccount(id, engine.CredentialsUpdated, func() (bool, error) {
		_, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
			AccountID: id, Name: "x", Email: "x@example.com", ProxyURL: "socks5h://proxy.test:1080",
			Tokens: store.TokenPayload{AccessToken: "at_NEW", RefreshToken: "rt-NEW", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		})
		return true, err
	})
	if err != nil {
		t.Fatal(err)
	}
	current, err := env.eng.LoadAccount(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	call := func(acc *engine.AccountRecord) error {
		_, err := env.eng.ExecuteGenerate(ctx, engine.GenerateInput{Account: *acc, Model: "gemini-2.5-flash", RawBody: []byte(helloBody)})
		return err
	}
	await, release := env.agy.Hold("prompt")
	defer release()
	done := make(chan error, 1)
	go func() { done <- call(current) }()
	await()
	var he *hubcore.HubError
	if err := call(stale); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Errorf("stale request: %v", err)
	}
	if _, _, err := env.eng.QueryUsage(ctx, *stale); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Errorf("stale usage query: %v", err)
	}
	release()
	if err := <-done; err != nil {
		t.Errorf("new request: %v", err)
	}
	after, err := env.eng.LoadAccount(ctx, id)
	if err != nil || after.Tokens.RefreshToken != "rt-NEW" {
		t.Fatalf("stored refresh token %q, %v", after.Tokens.RefreshToken, err)
	}
}

// Calls that are refused one after the other share the worker the first of them starts, which fetches a new access token.
func TestConcurrentACP401Recovery(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "c", func(in *store.UpsertAccountInput) { in.Tokens.AccessToken = "stale_c" })
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			time.Sleep(time.Duration(i) * 30 * time.Millisecond)
			if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
				t.Errorf("request %d = %d %s", i, st, body)
			}
		})
	}
	wg.Wait()
	if got := len(env.agy.Calls("refresh")); got != 1 {
		t.Errorf("%d refreshes, want 1", got)
	}
}

// The plugin's event queue sends a change again after a 5xx or 429, and nothing behind it gets through meanwhile.
func TestPatchAccountProxyRefusalReturns4xx(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	const taken = "socks5h://user:secret-pw@192.0.2.10:1080"
	env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.ProxyURL = taken })
	acc := env.addAccount(t, "p", nil)
	if st, _, raw := doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, acc.Account.ID-1), env.adminKey, nil, nil); st != http.StatusOK {
		t.Fatalf("check-egress = %d %s", st, raw)
	}
	env.putSettings(t, map[string]any{"block_shared_egress": true, "block_same_subnet24": true})
	for path, key := range map[string]string{
		fmt.Sprintf("/api/v1/accounts/%d", acc.Account.ID): env.adminKey,
		"/api/v1/account/self":                             acc.AccountAPIKey,
	} {
		for proxy, code := range map[string]string{taken: "proxy_shared", "socks5h://user:secret-pw@192.0.2.77:1080": "proxy_egress_blocked"} {
			st, _, raw := doJSON(t, http.MethodPatch, env.srv.URL+path, key, nil, map[string]any{"proxy_url": proxy})
			if st != http.StatusConflict || !strings.Contains(string(raw), code) || strings.Contains(string(raw), "secret-pw") {
				t.Errorf("PATCH %s = %d %s, want 409 %s", path, st, raw, code)
			}
		}
	}
	if v := env.view(t, acc.Account.ID); v.HasProxy {
		t.Error("a refused proxy was stored")
	}
}
