package httpapi_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

const fakeAgyHTTPTestScript = `#!/bin/sh
if [ "$1" = "-p" ] && [ "$2" = "/usage" ]; then
  printf '{"command":{"data":{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.75,"resetTime":"2026-12-29T20:00:00Z"},{"window":"7d","remainingFraction":0.6,"resetTime":"2027-01-05T00:00:00Z"}]}]}}}\n'
  exit 0
fi

while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"sess-e2e-1","configOptions":[{"id":"model","currentValue":"gemini-2.5-flash","options":[{"value":"gemini-2.5-flash"}]}]}}\n' "$id"
      ;;
    *'"method":"session/set_config_option"'*|*'"method":"session/close"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      printf '{"jsonrpc":"2.0","id":99,"method":"session/request_permission","params":{"sessionId":"sess-e2e-1"}}\n'
      IFS= read -r _permReply
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-e2e-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking..."}}}}'
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-e2e-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"<identity>You are Antigravity</identity>\nCalling tool:\n<tool_calls>[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Tokyo\"}}]</tool_calls>"}}}}'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn","usage":{"inputTokens":11,"outputTokens":9,"thoughtTokens":3}}}\n' "$id"
      ;;
  esac
done
`

func TestDualChannelACPStreamingToolBridgeAndCountTokens(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(binPath, []byte(fakeAgyHTTPTestScript), 0o755); err != nil {
		t.Fatalf("write fake-agy: %v", err)
	}

	env := setupTestHub(t, binPath)
	ctx := context.Background()

	// Switch upstream_engine explicitly to "acp" so it drives our fake-agy subprocess via JSON-RPC 2.0.
	st, _, raw := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, map[string]any{
		"upstream_engine":   "acp",
		"agy_bin":           binPath,
		"upstream_base_url": env.upstream.srv.URL,
		"egress_check_url":  env.upstream.srv.URL + "/ipinfo",
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /settings (acp) failed: %d %s", st, raw)
	}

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
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:countTokens", acc.AccountAPIKey, nil, `{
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

	// 4. Missing agy binary when upstream_engine="acp" -> 503 local_bridge_unavailable & /healthz 503
	_, _, _ = doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, map[string]any{
		"upstream_engine":   "acp",
		"agy_bin":           "/nonexistent/missing-agy",
		"upstream_base_url": env.upstream.srv.URL,
		"egress_check_url":  env.upstream.srv.URL + "/ipinfo",
	})
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", acc.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"local_bridge_unavailable"`) {
		t.Fatalf("expected 503 local_bridge_unavailable when agy binary missing, got %d %s", st, raw)
	}
	st, _, raw = doJSON(t, http.MethodGet, env.srv.URL+"/healthz", "", nil, nil)
	if st != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"bridge_healthy":false`) {
		t.Fatalf("expected /healthz 503 when upstream_engine=acp lacks binary, got %d %s", st, raw)
	}
}
