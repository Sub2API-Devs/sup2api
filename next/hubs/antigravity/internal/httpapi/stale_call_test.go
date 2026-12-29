package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// slowAgyHub runs fakeAgyExpiringTokenScript with answers after answerDelay seconds and refusals after 0.4 seconds.
func slowAgyHub(t *testing.T, answerDelay string) *testHubEnv {
	t.Helper()
	const answer, refusal = `        send({"method": "session/update"`, `            send({"id": mid, "error"`
	script := strings.Replace(fakeAgyExpiringTokenScript, "import json, os, sys\n", "import json, os, sys, time\n", 1)
	for line, delay := range map[string]string{answer: answerDelay, refusal: "0.4"} {
		if strings.Count(script, line) != 1 {
			t.Fatal("the fake agy has changed")
		}
		indent := line[:strings.Index(line, "send")]
		script = strings.Replace(script, line, indent+"time.sleep("+delay+")\n"+line, 1)
	}
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := setupTestHub(t, bin)
	env.putSettings(t, map[string]any{"upstream_engine": "acp"})
	return env
}

// A request that read the account before its reauthorization, and comes late, must not bring the former token back.
func TestStaleGenerationTurnNeverOverwritesDatabaseRefreshToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := slowAgyHub(t, "1.5")
	id := env.addAccount(t, "x", func(in *store.UpsertAccountInput) { in.Tokens.RefreshToken = "rt-OLD" }).Account.ID
	stale, err := env.eng.LoadAccount(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	err = env.eng.ChangeAccount(id, engine.CredentialsUpdated, func() (bool, error) {
		_, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
			AccountID: id, Name: "x", Email: "x@example.com", ProxyURL: "socks5h://127.0.0.1:9",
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
	done := make(chan error, 1)
	go func() { done <- call(current) }()
	eventually(t, "the new request has its worker", func() bool { return env.eng.HasActiveSession(id) })
	var he *hubcore.HubError
	if err := call(stale); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Errorf("stale request: %v", err)
	}
	if _, _, err := env.eng.QueryUsage(ctx, *stale); !errors.As(err, &he) || he.HTTPStatus != http.StatusServiceUnavailable {
		t.Errorf("stale usage query: %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("new request: %v", err)
	}
	after, err := env.eng.LoadAccount(ctx, id)
	if err != nil || after.Tokens.RefreshToken != "rt-NEW" {
		t.Fatalf("stored refresh token %q, %v", after.Tokens.RefreshToken, err)
	}
}

// Calls that are refused one after the other share the worker the first of them starts with the new access token.
func TestConcurrentACP401Recovery(t *testing.T) {
	t.Parallel()
	env := slowAgyHub(t, "0.5")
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
	if got := env.upstream.refreshCalls.Load(); got != 1 {
		t.Errorf("%d refreshes, want 1", got)
	}
}

// The plugin's event queue sends a change again after a 5xx or 429, and nothing behind it gets through meanwhile.
func TestPatchAccountProxyRefusalReturns4xx(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t, "/nonexistent/agy")
	acc := env.addAccount(t, "p", nil)
	env.putSettings(t, map[string]any{"verify_egress_on_login": true, "block_datacenter_asn": true})
	env.upstream.set(func() { env.upstream.egressIP, env.upstream.egressOrg = "8.8.8.8", "AS16509 Amazon.com, Inc." })
	for path, key := range map[string]string{
		fmt.Sprintf("/api/v1/accounts/%d", acc.Account.ID): env.adminKey,
		"/api/v1/account/self":                             acc.AccountAPIKey,
	} {
		for _, tc := range []struct {
			proxy, code string
			status      int
		}{
			{"socks5h://user:secret-pw@127.0.0.1:1", "proxy_unreachable", http.StatusUnprocessableEntity},
			{"socks5h://user:secret-pw@" + startLocalSOCKS5Forwarder(t), "proxy_egress_blocked", http.StatusConflict},
		} {
			st, _, raw := doJSON(t, http.MethodPatch, env.srv.URL+path, key, nil, map[string]any{"proxy_url": tc.proxy})
			if st != tc.status || !strings.Contains(string(raw), tc.code) || strings.Contains(string(raw), "secret-pw") {
				t.Errorf("PATCH %s = %d %s, want %d %s", path, st, raw, tc.status, tc.code)
			}
		}
	}
	if v := env.view(t, acc.Account.ID); v.HasProxy {
		t.Error("a refused proxy was stored")
	}
}
