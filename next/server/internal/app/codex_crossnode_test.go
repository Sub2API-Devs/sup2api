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

// TestCodexCrossNodeHubFailoverAndWS boots two real Core nodes sharing one
// PostgreSQL and one Redis, each supervising its own thin codex 0.9.0 plugin
// process connected to a shared mock codex-hub service. It verifies:
//  1. Plugin settings configured once on Node 1 propagate automatically to Node 2;
//  2. Alternating HTTP /v1/responses, converted /v1/chat/completions, /v1/images/*,
//     and WebSocket /v1/responses (X-Codex-Hub-WS-Init) across both nodes;
//  3. x-codex-turn-state account-bound routing across Node 1 and Node 2;
//  4. A 429 window-full failure on Node 1 automatically disables Account 1
//     cluster-wide, fails over to Account 2 on Node 1, and causes Node 2 to
//     route subsequent requests directly to Account 2 without hitting Account 1.
func TestCodexCrossNodeHubFailoverAndWS(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	const hubAdminKey = "cxh_adm_xnode_secret"
	hub := newMockCodexHubServer(t, hubAdminKey)
	hub.seedAccount("cxh_ak_xnode_1", mockCodexHubAccount{
		RemoteID:   201,
		Email:      "xnode1@example.com",
		PlanType:   "pro",
		ChatGPTID:  "cgpt-xnode-1",
		ActiveTill: "2027-03-01T00:00:00Z",
	})
	hub.seedAccount("cxh_ak_xnode_2", mockCodexHubAccount{
		RemoteID:   202,
		Email:      "xnode2@example.com",
		PlanType:   "plus",
		ChatGPTID:  "cgpt-xnode-2",
		ActiveTill: "2027-04-01T00:00:00Z",
	})

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-xnode.test"
		adminPass  = "Codex-XNode-Admin-Pass-123!"
	)
	nodes := []*codexWireCore{
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-1", adminEmail, adminPass),
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-2", adminEmail, adminPass),
	}
	api0 := nodes[0].admin()
	adminID := api0.login()
	api1 := nodes[1].admin()
	_ = api1.login()

	// Configure settings once on Node 1 and wait for both Node 1 and Node 2 plugins to converge.
	bareHostPort := strings.TrimPrefix(hub.srv.URL, "http://")
	configureCodexPluginSettings(t, []*codexWireAPI{api0, api1}, bareHostPort, hubAdminKey, 4.5)

	groupID := api0.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-xnode-grp", "description": "cross-node", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	acct1ID := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-xnode-acct-1", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": codexWireExtraProtocols,
		"model_protocols": []map[string]any{{"models": []string{"gpt-image-2"}, "protocols": []string{"openai.images"}}},
		"credentials":     map[string]any{"account_api_key": "cxh_ak_xnode_1", "remote_account_id": 201, "email": "xnode1@example.com", "plan_type": "pro"},
	}).Get("id").Int()

	acct2ID := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-xnode-acct-2", "plugin_key": "codex", "type": "codex_device",
		"group_ids": []int64{groupID}, "priority": 1, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": codexWireExtraProtocols,
		"model_protocols": []map[string]any{{"models": []string{"gpt-image-2"}, "protocols": []string{"openai.images"}}},
		"credentials":     map[string]any{"account_api_key": "cxh_ak_xnode_2", "remote_account_id": 202, "email": "xnode2@example.com", "plan_type": "plus"},
	}).Get("id").Int()
	_ = acct2ID

	api0.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "xnode"})
	api0.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-image-2", "mode": "expression", "expression": "p*5 + img_o*30 + c*10", "note": "xnode image"})
	api0.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-xnode-seed")
	apiKey := api0.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "codex-xnode-key", "group_id": groupID}).Get("key").String()

	postNode := func(nodeIdx int, path string, payload map[string]any, extraHdrs ...string) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, nodes[nodeIdx].baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(extraHdrs); i += 2 {
			req.Header.Set(extraHdrs[i], extraHdrs[i+1])
		}
		resp, err := nodes[nodeIdx].cli.Do(req)
		if err != nil {
			t.Fatalf("node %d POST %s: %v", nodeIdx+1, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	// 1. Turn 1 on Node 1 -> Priority 1 Account 1; returns x-codex-turn-state bound to Account 1.
	code1, hdr1, body1 := postNode(0, "/v1/responses", map[string]any{
		"model": "gpt-6-sol", "input": "turn 1 on node 1", "stream": false,
	})
	if code1 != http.StatusOK || !strings.Contains(gjson.GetBytes(body1, "output.0.content.0.text").String(), "hub-ok-cxh_ak_xnode_1-") {
		t.Fatalf("node 1 /v1/responses: %d %s", code1, body1)
	}
	turnState := hdr1.Get("X-Codex-Turn-State")
	if turnState == "" {
		t.Fatalf("expected X-Codex-Turn-State echoed to client on node 1, got headers %v", hdr1)
	}

	// 2. Turn 2 on Node 2 replaying x-codex-turn-state + converted /v1/chat/completions + /v1/images/generations + WS /v1/responses on Node 2.
	code2, _, body2 := postNode(1, "/v1/responses", map[string]any{
		"model": "gpt-6-sol", "input": "turn 2 on node 2", "stream": false,
	}, "X-Codex-Turn-State", turnState)
	if code2 != http.StatusOK || !strings.Contains(gjson.GetBytes(body2, "output.0.content.0.text").String(), "hub-ok-cxh_ak_xnode_1-") {
		t.Fatalf("node 2 /v1/responses: %d %s", code2, body2)
	}
	hub.mu.Lock()
	node2ForwardedTS := hub.responseCalls[len(hub.responseCalls)-1].Headers.Get("X-Codex-Turn-State")
	hub.mu.Unlock()
	if node2ForwardedTS != turnState {
		t.Fatalf("expected Node 2 to forward x-codex-turn-state=%q to codex-hub, got %q", turnState, node2ForwardedTS)
	}

	ccCode, _, ccBody := postNode(1, "/v1/chat/completions", map[string]any{
		"model":  "gpt-6-sol",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "chat completion on node 2"},
		},
	})
	if ccCode != http.StatusOK || !strings.Contains(gjson.GetBytes(ccBody, "choices.0.message.content").String(), "hub-ok-cxh_ak_xnode_1-") {
		t.Fatalf("node 2 /v1/chat/completions: %d %s", ccCode, ccBody)
	}

	imgCode, _, imgBody := postNode(1, "/v1/images/generations", map[string]any{
		"model": "gpt-image-2", "prompt": "cross-node pixel", "size": "1024x1024",
	})
	if imgCode != http.StatusOK || gjson.GetBytes(imgBody, "data.0.b64_json").String() != "d2lyZS1pbWFnZQ==" {
		t.Fatalf("node 2 /v1/images/generations: %d %s", imgCode, imgBody)
	}

	wsCompleted := runResponsesWSTurn(t, nodes[1].baseURL, apiKey, map[string]any{
		"type":             "response.create",
		"model":            "gpt-6-sol",
		"prompt_cache_key": "pck-xnode-ws",
		"input": []map[string]any{
			{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "ws on node 2"}}},
		},
	})
	if !strings.Contains(wsCompleted, "ws-ok-cxh_ak_xnode_1-") {
		t.Fatalf("node 2 WS turn mismatch: %s", wsCompleted)
	}

	// 3. Cross-node 429 window-full failover:
	// Exhaust Account 1 on codex-hub -> request on Node 1 auto-disables Account 1 and fails over to Account 2 ->
	// subsequent request on Node 2 skips auto-disabled Account 1 immediately without an extra 429 attempt!
	hub.setExhausted("cxh_ak_xnode_1", true)
	foCode1, _, foBody1 := postNode(0, "/v1/responses", map[string]any{
		"model": "gpt-6-sol", "input": "trigger failover on node 1", "stream": false,
	})
	if foCode1 != http.StatusOK || !strings.Contains(gjson.GetBytes(foBody1, "output.0.content.0.text").String(), "hub-ok-cxh_ak_xnode_2-") {
		t.Fatalf("node 1 failover failed: %d %s", foCode1, foBody1)
	}
	if st := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil).Get("status").String(); st != "auto_disabled" {
		t.Fatalf("expected Account 1 visible as auto_disabled on Node 2, got %q", st)
	}

	hub.mu.Lock()
	callsBeforeNode2 := len(hub.responseCalls)
	hub.mu.Unlock()

	foCode2, _, foBody2 := postNode(1, "/v1/responses", map[string]any{
		"model": "gpt-6-sol", "input": "node 2 routes straight to account 2", "stream": false,
	})
	if foCode2 != http.StatusOK || !strings.Contains(gjson.GetBytes(foBody2, "output.0.content.0.text").String(), "hub-ok-cxh_ak_xnode_2-") {
		t.Fatalf("node 2 post-failover request failed: %d %s", foCode2, foBody2)
	}
	hub.mu.Lock()
	callsAfterNode2 := len(hub.responseCalls)
	lastBearer := hub.responseCalls[callsAfterNode2-1].Headers.Get("Authorization")
	hub.mu.Unlock()
	if callsAfterNode2-callsBeforeNode2 != 1 || lastBearer != "Bearer cxh_ak_xnode_2" {
		t.Fatalf("expected Node 2 to skip auto-disabled Account 1 in 1 direct hop to Account 2, got delta=%d bearer=%q",
			callsAfterNode2-callsBeforeNode2, lastBearer)
	}
}
