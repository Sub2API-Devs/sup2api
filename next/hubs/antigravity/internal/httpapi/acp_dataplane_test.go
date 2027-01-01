package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

const fakeAgyHTTPTestScript = `#!/usr/bin/env python3
import json, sys

if len(sys.argv) >= 3 and sys.argv[1] == "-p" and sys.argv[2] == "/usage":
    sys.stdout.write('{"command":{"data":{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.75,"resetTime":"2026-12-29T20:00:00Z"},{"window":"7d","remainingFraction":0.6,"resetTime":"2027-01-05T00:00:00Z"}]}]}}}\n')
    sys.stdout.flush()
    sys.exit(0)

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}}) + "\n")
        sys.stdout.flush()
    elif method == "session/new":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "sess-e2e-1", "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}}) + "\n")
        sys.stdout.flush()
    elif method in ("session/set_config_option", "session/close"):
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
    elif method == "session/prompt":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": 99, "method": "session/request_permission", "params": {"sessionId": "sess-e2e-1"}}) + "\n")
        sys.stdout.flush()
        _ = sys.stdin.readline()
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "sess-e2e-1", "update": {"sessionUpdate": "agent_thought_chunk", "content": {"type": "text", "text": "thinking..."}}}}) + "\n")
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "sess-e2e-1", "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "<identity>You are Antigravity</identity>\nCalling tool:\n<tool_calls>[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Tokyo\"}}]</tool_calls>"}}}}) + "\n")
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 11, "outputTokens": 9, "thoughtTokens": 3}}}) + "\n")
        sys.stdout.flush()
`

func TestACPStreamingToolBridgeAndCountTokens(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "fake-agy")
	agytest.WriteExecutable(t, binPath, fakeAgyHTTPTestScript)

	env := setupTestHubWithOptions(t, hubOptions{agyBin: binPath})
	ctx := context.Background()

	acc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "acp-worker-acc",
		Email:          "acp@example.com",
		AccountProfile: store.AccountProfile{PlanType: "acp-paid-tier", ProjectID: "proj-acp"},
		Tokens:         store.TokenPayload{AccessToken: "at_synth_acp_123456", RefreshToken: "rt_synth_acp_123456", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	if err != nil {
		t.Fatalf("create acp account: %v", err)
	}

	// 1. Local :countTokens (never touches upstream or ACP)
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:countTokens", acc.AccountAPIKey, nil, `{
		"contents":[{"role":"user","parts":[{"text":"Hello Antigravity"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}]
	}`)
	if st != http.StatusOK || !strings.Contains(string(raw), `"totalTokens":`) || !strings.Contains(string(raw), `"IMAGE"`) {
		t.Fatalf("countTokens failed: %d %s", st, raw)
	}

	// 2. ACP :streamGenerateContent with <tool_calls> text bridge & <identity> stripping
	st, hdr, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", acc.AccountAPIKey, nil, `{
		"contents":[{"role":"user","parts":[{"text":"What is the weather in Tokyo?"}]}],
		"tools":[{"functionDeclarations":[{"name":"get_weather","description":"Weather lookup","parameters":{"type":"object"}}]}]
	}`)
	if st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("ACP streamGenerateContent failed: %d %v %s", st, hdr, raw)
	}
	sseText := string(raw)
	if strings.Contains(sseText, "You are Antigravity") || strings.Contains(sseText, "<tool_calls>") {
		t.Fatalf("expected <identity> and <tool_calls> markup stripped from SSE stream: %s", sseText)
	}
	if !strings.Contains(sseText, `"functionCall"`) || !strings.Contains(sseText, `"get_weather"`) || !strings.Contains(sseText, `"finishReason":"STOP"`) {
		t.Fatalf("expected bridged Gemini functionCall and STOP finishReason in SSE stream: %s", sseText)
	}

	// 3. ACP /api/v1/account/usage via `agy -p /usage --output-format json`
	st, _, raw = doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", acc.AccountAPIKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"used_percent":25`) || !strings.Contains(string(raw), `"used_percent":40`) {
		t.Fatalf("ACP /account/usage unexpected: %d %s", st, raw)
	}

	// 4. Missing agy binary -> 503 local_bridge_unavailable & /healthz 503
	// agy_bin belongs to the deployment: another path is refused, the file itself may still disappear.
	st, _, raw = doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, map[string]any{"agy_bin": "/bin/sh"})
	if st != http.StatusBadRequest || env.eng.Settings().AgyBin != binPath {
		t.Fatalf("PUT /settings with another agy_bin = %d %s, agy_bin %q", st, raw, env.eng.Settings().AgyBin)
	}
	if err := os.Remove(binPath); err != nil {
		t.Fatal(err)
	}
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"local_bridge_unavailable"`) {
		t.Fatalf("expected 503 local_bridge_unavailable when agy binary missing, got %d %s", st, raw)
	}
	st, _, raw = doJSON(t, http.MethodGet, env.srv.URL+"/healthz", "", nil, nil)
	if st != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"bridge_healthy":false`) || !strings.Contains(string(raw), `"agy_available":false`) {
		t.Fatalf("expected /healthz 503 without the binary, got %d %s", st, raw)
	}
}

const fakeAgyReauthTokenScript = `#!/usr/bin/env python3
import json, os, sys

home = os.environ.get("HOME", "")
tok_path = os.path.join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")

def read_disk_rt():
    with open(tok_path, "r") as f:
        return json.load(f).get("token", {}).get("refresh_token", "")

if len(sys.argv) >= 3 and sys.argv[1] == "-p" and sys.argv[2] == "/usage":
    rt = read_disk_rt()
    if "stale" in rt or "old" in rt:
        sys.stderr.write("oauth2: invalid_grant: stale token on disk\n")
        sys.exit(1)
    fail_flag = os.path.join(os.path.dirname(home), "fail_usage_once")
    if os.path.exists(fail_flag):
        sys.stderr.write("transient network failure\n")
        sys.exit(1)
    print(json.dumps({"command": {"data": {"groups": [{"displayName": "Gemini", "buckets": [{"window": "5h", "remainingFraction": 0.9, "resetTime": "2026-12-29T20:00:00Z"}]}]}}}))
    sys.exit(0)

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    if method == "initialize":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}}) + "\n")
        sys.stdout.flush()
    elif method == "session/new":
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "sess_reauth_123456", "configOptions": [{"id": "model", "currentValue": "gemini-2.5-flash", "options": [{"value": "gemini-2.5-flash"}]}]}}) + "\n")
        sys.stdout.flush()
    elif method in ("session/set_config_option", "session/close"):
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {}}) + "\n")
        sys.stdout.flush()
    elif method == "session/prompt":
        rt = read_disk_rt()
        params = msg.get("params") or {}
        txt = "\n".join(b.get("text", "") for b in (params.get("prompt") or []) if b.get("type") == "text")
        if "ROTATE_NOW" in txt:
            with open(tok_path, "w") as wf:
                json.dump({"token": {"access_token": "at_rot", "token_type": "Bearer", "refresh_token": "1//0gAgyRotatedNewToken777777", "expiry": "2027-01-01T00:00:00Z"}, "auth_method": "consumer"}, wf)
        sys.stdout.write(json.dumps({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {"sessionId": "sess_reauth_123456", "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "SEEN_RT=" + rt}}}
        }) + "\n")
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 5, "outputTokens": 5}}}) + "\n")
        sys.stdout.flush()
`

type countingAccountBackend struct {
	*httpapi.StoreAccountBackend
	saveStateCalls atomic.Int32
	onFindByEmail  atomic.Pointer[func()] // runs before the engine looks for the account of an email
}

func (c *countingAccountBackend) FindAccountByEmail(ctx context.Context, email string) (int64, error) {
	if hook := c.onFindByEmail.Load(); hook != nil {
		(*hook)()
	}
	return c.StoreAccountBackend.FindAccountByEmail(ctx, email)
}

func (c *countingAccountBackend) SaveAccountState(ctx context.Context, accountID int64, usedRefreshToken string, up engine.AccountStateUpdate) error {
	c.saveStateCalls.Add(1)
	return c.StoreAccountBackend.SaveAccountState(ctx, accountID, usedRefreshToken, up)
}

var _ engine.AccountBackend = (*countingAccountBackend)(nil)

func TestACPReauthTokenSyncNoReversePollutionAndNoRedundantTokenWrites(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "fake-agy-reauth")
	agytest.WriteExecutable(t, binPath, fakeAgyReauthTokenScript)
	env := setupTestHubWithOptions(t, hubOptions{agyBin: binPath})
	ctx := context.Background()

	// 1. Create account with an old refresh_token and run two ACP turns without rotation -> SaveAccountState MUST NOT fire!
	acc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "acp-reauth-acc",
		Email:          "reauth@example.com",
		AccountProfile: store.AccountProfile{PlanType: "acp-paid-tier", ProjectID: "proj-reauth"},
		Tokens:         store.TokenPayload{AccessToken: "at_old_1", RefreshToken: "1//0gOldInitialTokenBeforeReauth", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"first"}]}]}`)
	if st != http.StatusOK || !strings.Contains(string(raw), "SEEN_RT=1//0gOldInitialTokenBeforeReauth") {
		t.Fatalf("first ACP call unexpected: %d %s", st, raw)
	}
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"second"}]}]}`)
	if st != http.StatusOK {
		t.Fatalf("second ACP call failed: %d %s", st, raw)
	}
	if calls := env.saveStateCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 SaveAccountState writes when token did not rotate, got %d", calls)
	}

	// 2. Re-authorize the same account via /api/v1/accounts/import -> agy keeps the imported token.
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{
		"account_id": acc.Account.ID,
		"raw_input":  "1//0gReauthInputRefreshToken999999",
	})
	if st != http.StatusOK {
		t.Fatalf("re-authorize import failed: %d %s", st, raw)
	}
	accDir := acp.AccountDir(env.stateDir, acc.Account.ID)
	if _, statErr := os.Stat(accDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected OnAccountCredentialsUpdated to wipe stale ACP account dir, stat err=%v", statErr)
	}

	// 3. Pre-seed a stale token file on disk before usage/generate runs:
	// PG SSOT must overwrite disk with 1//0gReauthInputRefreshToken999999 and NEVER reverse-pollute PG even when usage fails!
	tokFile := filepath.Join(accDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(tokFile), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(tokFile, []byte(`{"token":{"refresh_token":"1//0gstale_leftover_on_disk"}}`), 0o600)

	failFlag := filepath.Join(filepath.Dir(accDir), "fail_usage_once")
	_ = os.WriteFile(failFlag, []byte("1"), 0o600)
	stFail, _, _ := doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/refresh-usage", env.srv.URL, acc.Account.ID), env.adminKey, nil, nil)
	if stFail == http.StatusOK {
		t.Fatal("expected simulated usage command failure")
	}
	rtAfterFail, err := env.st.GetAccountRuntime(ctx, acc.Account.ID)
	if err != nil || rtAfterFail.Tokens.RefreshToken != "1//0gReauthInputRefreshToken999999" {
		t.Fatalf("PG refresh_token was corrupted after failed usage call: got %q err=%v", rtAfterFail.Tokens.RefreshToken, err)
	}
	if calls := env.saveStateCalls.Load(); calls != 0 {
		t.Fatalf("failed usage call must not trigger SaveAccountState: got %d", calls)
	}
	_ = os.Remove(failFlag)

	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/refresh-usage", env.srv.URL, acc.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("refresh-usage after reauth failed (disk token not updated?): %d %s", st, raw)
	}
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"after-reauth"}]}]}`)
	if st != http.StatusOK || !strings.Contains(string(raw), "SEEN_RT=1//0gReauthInputRefreshToken999999") {
		t.Fatalf("expected ACP subprocess after reauth to see new PG token on disk, got %d %s", st, raw)
	}
	if calls := env.saveStateCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 SaveAccountState calls before genuine rotation, got %d", calls)
	}

	// 4. Genuine subprocess token rotation MUST still be persisted once to PG.
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"ROTATE_NOW"}]}]}`)
	if st != http.StatusOK {
		t.Fatalf("ACP rotation turn failed: %d %s", st, raw)
	}
	if calls := env.saveStateCalls.Load(); calls != 1 {
		t.Fatalf("expected 1 SaveAccountState call on genuine rotation, got %d", calls)
	}
	rtFinal, err := env.st.GetAccountRuntime(ctx, acc.Account.ID)
	if err != nil || rtFinal.Tokens.RefreshToken != "1//0gAgyRotatedNewToken777777" {
		t.Fatalf("expected rotated refresh_token persisted to PG, got %q err=%v", rtFinal.Tokens.RefreshToken, err)
	}
}
