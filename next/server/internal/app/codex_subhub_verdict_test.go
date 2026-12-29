package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// TestCodexSubHubModelQuotaFollowsModelMapping runs the core with the compiled thin plugin: when the hub answers
// 429 model_quota_exhausted, the core's next availability check, which asks about the model the account maps the
// client's to, must skip the account for that model alone.
func TestCodexSubHubModelQuotaFollowsModelMapping(t *testing.T) {
	const (
		adminKey   = "cxh_adm_verdict_secret"
		key1, key2 = "cxh_ak_verdict_1", "cxh_ak_verdict_2"
		otherModel = "gpt-6.2-sol"
	)
	cases := []struct {
		name, alias, mapped string
		echo                bool // the hub names the model, as X-Codex-Hub-Upstream-Model gave it
	}{
		{name: "not named", alias: "alias-pro", mapped: "gpt-6.3-astra"},
		{name: "named", alias: "alias-echo", mapped: "gpt-6.2-astra", echo: true},
	}
	mapping, echoed := map[string]string{}, map[string]bool{}
	for _, tc := range cases {
		mapping[tc.alias], echoed[tc.mapped] = tc.mapped, tc.echo
	}

	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	hub := newMockCodexHubServer(t, adminKey)
	hub.seedAccount(key1, mockCodexHubAccount{RemoteID: 201, Email: "v1@example.com", PlanType: "pro", ChatGPTID: "cgpt-v-1"})
	hub.seedAccount(key2, mockCodexHubAccount{RemoteID: 202, Email: "v2@example.com", PlanType: "pro", ChatGPTID: "cgpt-v-2"})
	hub.failResponse = func(w http.ResponseWriter, key string, call recordedHubCall) bool {
		echo, exhausted := echoed[gjson.GetBytes(call.Body, "model").String()]
		if key != key1 || !exhausted {
			return false
		}
		e := map[string]string{"code": "model_quota_exhausted", "message": "model quota used up"}
		if echo {
			e["model"] = call.Headers.Get("X-Codex-Hub-Upstream-Model")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": e})
		return true
	}

	builtinDir, trustKey := codexWireBuiltin(t)
	node := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-verdict-node", "admin@codex-verdict.test", "Codex-Verdict-Pass-123!")
	api := node.admin()
	adminID := api.login()
	configureCodexPluginSettings(t, []*codexWireAPI{api}, hub.srv.URL, adminKey, 3)

	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-verdict", "description": "", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	createAccount := func(name, key string, priority int) int64 {
		var creds map[string]any
		verified := api.mustOK(http.MethodPost, "/p/codex/auth/key/verify", map[string]any{"account_api_key": key})
		if err := json.Unmarshal([]byte(verified.Get("credentials").Raw), &creds); err != nil {
			t.Fatal(err)
		}
		return api.mustOK(http.MethodPost, "/accounts", map[string]any{
			"name": name, "plugin_key": "codex", "type": "codex_oauth", "group_ids": []int64{groupID}, "priority": priority,
			"max_concurrency": 10, "schedulable": true, "credentials": creds, "model_mapping": mapping,
		}).Get("id").Int()
	}
	acct1ID := createAccount("verdict-1", key1, 10)
	createAccount("verdict-2", key2, 1)
	for _, model := range []string{cases[0].alias, cases[1].alias, otherModel} {
		api.mustOK(http.MethodPost, "/prices", map[string]any{"model": model, "mode": "expression", "expression": "p*2 + c*10", "note": "verdict"})
	}
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID),
		map[string]any{"amount": "100", "credit": true, "note": "seed"}, "Idempotency-Key", "codex-verdict-seed")
	apiKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "verdict", "group_id": groupID}).Get("key").String()

	// ask sends one request and returns the hub accounts it reached, in order, with the last call.
	ask := func(t *testing.T, model string) ([]string, recordedHubCall) {
		t.Helper()
		hub.mu.Lock()
		before := len(hub.responseCalls)
		hub.mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"model": model, "input": "hello", "stream": false})
		req, _ := http.NewRequest(http.MethodPost, node.baseURL+"/v1/responses", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := node.cli.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d %s", model, resp.StatusCode, body)
		}
		hub.mu.Lock()
		defer hub.mu.Unlock()
		var keys []string
		for _, call := range hub.responseCalls[before:] {
			keys = append(keys, strings.TrimPrefix(call.Headers.Get("Authorization"), "Bearer "))
		}
		return keys, hub.responseCalls[len(hub.responseCalls)-1]
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, last := ask(t, tc.alias)
			if got := strings.Join(keys, ","); got != key1+","+key2 {
				t.Fatalf("the first request reached %s, want a failover from account 1 to 2", got)
			}
			if got := last.Headers.Get("X-Codex-Hub-Upstream-Model"); got != tc.mapped || gjson.GetBytes(last.Body, "model").String() != tc.mapped {
				t.Errorf("sent as %q, body %s; want %q", got, last.Body, tc.mapped)
			}
			for range 2 {
				if keys, _ = ask(t, tc.alias); strings.Join(keys, ",") != key2 {
					t.Fatalf("a later request reached %v, want account 2 alone", keys)
				}
			}
			if keys, _ = ask(t, otherModel); strings.Join(keys, ",") != key1 {
				t.Fatalf("another model reached %v, want account 1 alone", keys)
			}
		})
	}
	if acct := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil); acct.Get("status").String() != "active" {
		t.Errorf("account 1 is %s", acct.Raw)
	}
}
