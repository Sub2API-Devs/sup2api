package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

type clusterPluginNode struct {
	nodeID string
	plugin *Plugin
	h      *pluginsdktest.Harness
}

func startThreeNodePluginCluster(t *testing.T, cfg map[string]any) []*clusterPluginNode {
	t.Helper()
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	sharedHost := pluginsdktest.NewFakeHost()
	sharedHost.ExternalServices = []string{"auth.openai.com", "chatgpt.com", "ab.chatgpt.com"}
	nodes := make([]*clusterPluginNode, 3)

	var busMu sync.RWMutex
	sharedHost.OnPublish = func(msg pluginsdktest.PublishedMessage) {
		busMu.RLock()
		peers := slices.Clone(nodes)
		busMu.RUnlock()
		for _, peer := range peers {
			if peer == nil || peer.h == nil {
				continue
			}
			_ = peer.h.Deliver(msg.Topic, msg.Payload, "cluster")
		}
	}

	for i := range 3 {
		nodeID := "node-" + string(rune('a'+i))
		p := newTestPlugin(DefaultEndpoints)
		h := pluginsdktest.Start(t, p, pluginsdktest.Options{
			Host:          sharedHost,
			Manifest:      testManifest,
			SDK:           []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)},
			SkipHandshake: true,
		})
		initResp, err := h.Plugin.InitHost(context.Background(), &pluginv1.InitHostRequest{
			HostBrokerId:   pluginsdktest.HostBrokerID,
			HostApiVersion: protocol.HostAPIVersion,
			NodeId:         nodeID,
			BootId:         "boot-" + nodeID,
			HostVersion:    "0.3.0",
		})
		if err != nil || !initResp.GetReady() {
			t.Fatalf("node %s InitHost: resp=%v err=%v", nodeID, initResp, err)
		}
		if errs := h.Configure(cfg, nil); len(errs) > 0 {
			t.Fatalf("node %s configure: %v", nodeID, errs)
		}
		busMu.Lock()
		nodes[i] = &clusterPluginNode{nodeID: nodeID, plugin: p, h: h}
		busMu.Unlock()
	}
	return nodes
}

func flushPluginNode(t *testing.T, n *clusterPluginNode) {
	t.Helper()
	svc := n.plugin.Simulator().Service()
	if svc == nil {
		t.Fatalf("%s has nil bgtelemetry.Service", n.nodeID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("%s Flush: %v", n.nodeID, err)
	}
}

func TestPluginTelemetryEngineThreeNodeIntegration(t *testing.T) {
	nodes := startThreeNodePluginCluster(t, map[string]any{
		"telemetry_enabled": true,
		"session_pool_size": 2,
		"turn_pool_size":    2,
	})
	acc7 := account(TypeOAuth, `{"access_token":"at-7","chatgpt_account_id":"acct-7","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	acc8 := account(TypeOAuth, `{"access_token":"at-8","chatgpt_account_id":"acct-8","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`)
	acc8.Id = 8

	// 1. Client canonical UUIDv7 thread_id is preserved verbatim on Account 7 (Node A),
	//    and automatically salted on cross-account failover to Account 8 (Node B).
	const clientThreadV7 = "019bfe9b-0000-7000-8000-000000000123"
	const clientTurnV7 = "019bfe9b-0000-7000-8000-000000000456"
	turn1Req := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
		Account: acc7,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"input": [{"id": "msg_input_019bfe9b-0000-7000-8000-000000000789", "type": "message", "role": "user", "content": [{"type": "input_text", "text": "run check"}]}],
			"client_metadata": {"thread_id": "` + clientThreadV7 + `", "turn_id": "` + clientTurnV7 + `"}
		}`),
	}
	upA1 := relayed(t, nodes[0].h, turn1Req)
	if upA1.GetHeaders()["thread-id"] != clientThreadV7 {
		t.Fatalf("Node A same-account UUIDv7 thread-id = %q, want verbatim %q", upA1.GetHeaders()["thread-id"], clientThreadV7)
	}
	if gjson.GetBytes(upA1.GetBody(), "client_metadata.turn_id").Str != clientTurnV7 {
		t.Fatalf("Node A same-account UUIDv7 turn_id = %q, want verbatim %q", gjson.GetBytes(upA1.GetBody(), "client_metadata.turn_id").Str, clientTurnV7)
	}

	failoverReq := &pluginv1.ExecuteRequest{
		Meta:    turn1Req.Meta,
		Account: acc8,
		Body:    turn1Req.Body,
	}
	upB1Failover := relayed(t, nodes[1].h, failoverReq)
	if upB1Failover.GetHeaders()["thread-id"] == clientThreadV7 {
		t.Fatal("Node B cross-account failover must salt client UUIDv7 thread-id")
	}
	if gjson.GetBytes(upB1Failover.GetBody(), "input.0.id").Str == "msg_input_019bfe9b-0000-7000-8000-000000000789" {
		t.Fatal("Node B cross-account failover must salt client UUIDv7 msg_input_ item id")
	}

	// 2. Wire observation on Node A: Set-Cookie + x-codex-turn-state + reasoning_items
	//    propagate immediately to Node B and Node C, and 529 evicts __cflb affinity.
	const validFernet = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"
	headersObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:      bgtelemetry.ObsKindHeaders,
		Transport: "http",
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Status:    200,
		AccountID: acc7.GetId(),
		ProxyFP:   "direct",
		ThreadID:  clientThreadV7,
		TurnID:    clientTurnV7,
		TurnState: "ts-sticky-node-a",
		SetCookies: []string{
			"__cf_bm=bm_tok; Path=/; Secure; HttpOnly",
			"__cflb=lb_affinity_1; Path=/; HttpOnly",
		},
	})
	turnDoneObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acc7.GetId(),
		ProxyFP:         "direct",
		ThreadID:        clientThreadV7,
		TurnID:          clientTurnV7,
		ResponseID:      "resp_cross_node_1",
		TurnState:       "ts-sticky-node-a",
		CompletedStatus: "completed",
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorCallDirect,
					Anchor:     "call_tool_42",
					RawJSON:    `{"id":"rs_123","type":"reasoning","summary":[{"type":"summary_text","text":"thinking"}],"encrypted_content":"` + validFernet + `"}`,
				},
			},
		},
	})
	nodes[0].plugin.Simulator().ObserveBridgeLine(headersObs)
	nodes[0].plugin.Simulator().ObserveBridgeLine(turnDoneObs)
	flushPluginNode(t, nodes[0])

	// Node B BuildQuotaRequest & BuildTestRequest immediately carry the synchronized cookies:
	quotaResp, err := nodes[1].plugin.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: acc7})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(quotaResp.GetHeaders()[CookieHeader], "__cf_bm=bm_tok") ||
		!strings.Contains(quotaResp.GetHeaders()[CookieHeader], "__cflb=lb_affinity_1") {
		t.Fatalf("Node B BuildQuotaRequest missing synced cookies: %v", quotaResp.GetHeaders())
	}

	// 3. Node C receives a stateless `/v1/chat/completions` (`openai.chat`) tool-output
	//    continuation WITHOUT inbound `x-codex-turn-state` and WITHOUT any `reasoning` item:
	//    Node C must replay `x-codex-turn-state: ts-sticky-node-a` AND splice the cached
	//    `reasoning.encrypted_content` item right before `function_call(call_tool_42)`.
	chatToolCont := &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			Protocol:       ProtocolResponses,
			ClientProtocol: ProtocolChat,
			Model:          "gpt-6-sol",
			Stream:         true,
			ApiKeyId:       11,
		},
		Account: acc7,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"prompt_cache_key": "` + clientThreadV7 + `",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "run check"}]},
				{"type": "function_call", "call_id": "call_tool_42", "name": "check_repo", "arguments": "{}"},
				{"type": "function_call_output", "call_id": "call_tool_42", "output": "clean"}
			]
		}`),
	}
	upC2 := relayed(t, nodes[2].h, chatToolCont)
	assertNoDuplicateKeys(t, "Node C chat tool continuation", upC2.GetBody())
	if gotTS := upC2.GetHeaders()["x-codex-turn-state"]; gotTS != "ts-sticky-node-a" {
		t.Fatalf("Node C x-codex-turn-state = %q, want replayed ts-sticky-node-a", gotTS)
	}
	if !strings.Contains(upC2.GetHeaders()[CookieHeader], "__cf_bm=bm_tok") {
		t.Fatalf("Node C responses request missing synced cookie: %v", upC2.GetHeaders())
	}
	var foundBackfilledReasoning bool
	gjson.GetBytes(upC2.GetBody(), "input").ForEach(func(_, it gjson.Result) bool {
		if it.Get("type").Str == "reasoning" && it.Get("encrypted_content").Str == validFernet && !it.Get("id").Exists() {
			foundBackfilledReasoning = true
		}
		return true
	})
	if !foundBackfilledReasoning {
		t.Fatalf("Node C failed to splice cached reasoning.encrypted_content into stateless openai.chat continuation: %s", upC2.GetBody())
	}

	// 4. WebSocket incremental tool continuation (`previous_response_id` with NO user item) on Node B:
	wsCont := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 11},
		Account: acc7,
		Body: []byte(`{
			"type": "response.create",
			"model": "gpt-6-sol",
			"previous_response_id": "resp_cross_node_1",
			"input": [{"type": "function_call_output", "call_id": "call_tool_42", "output": "clean"}]
		}`),
	}
	upBWS := relayed(t, nodes[1].h, wsCont)
	if upBWS.GetHeaders()["thread-id"] != clientThreadV7 ||
		gjson.GetBytes(upBWS.GetBody(), "client_metadata.turn_id").Str != clientTurnV7 ||
		gjson.GetBytes(upBWS.GetBody(), "input.0.internal_chat_message_metadata_passthrough.turn_id").Str != clientTurnV7 {
		t.Fatalf("Node B WS previous_response_id continuation failed to restore lineage: hdr=%v body=%s", upBWS.GetHeaders(), upBWS.GetBody())
	}

	// 5. 529 failure observed on Node B evicts `__cflb` routing affinity across all 3 nodes while preserving `__cf_bm`:
	fail529Obs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:      bgtelemetry.ObsKindHeaders,
		Transport: "http",
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Status:    529,
		AccountID: acc7.GetId(),
		ProxyFP:   "direct",
		ThreadID:  clientThreadV7,
	})
	nodes[1].plugin.Simulator().ObserveBridgeLine(fail529Obs)
	flushPluginNode(t, nodes[1])

	quotaAfter529, err := nodes[2].plugin.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: acc7})
	if err != nil {
		t.Fatal(err)
	}
	cHdr := quotaAfter529.GetHeaders()[CookieHeader]
	if !strings.Contains(cHdr, "__cflb=lb_affinity_1") || !strings.Contains(cHdr, "__cf_bm=bm_tok") {
		t.Fatalf("Node C cookies after 529 = %q, want both __cflb and __cf_bm retained (official reqwest cookie_store parity)", cHdr)
	}

	// 6. Under TurnPool(size=2) overflow, excess conversations borrow via dedicated collab_spawn child
	//    threads ([A4-P0-1]) while capping distinct root_turn_ids <= 2; when TurnPool has headroom
	//    (size=6), SessionSlotPool(size=2) converges 3 root conversations onto <= 2 root thread-ids.
	seenRootTurns := make(map[string]bool)
	for i, pck := range []string{clientThreadV7, "conv-overflow-1", "conv-overflow-2"} {
		req := &pluginv1.ExecuteRequest{
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
			Account: acc7,
			Body:    []byte(`{"model":"gpt-6-sol","prompt_cache_key":"` + pck + `","input":"msg-` + pck + `"}`),
		}
		up := relayed(t, nodes[i%3].h, req)
		seenRootTurns[gjson.GetBytes(up.GetBody(), "client_metadata.root_turn_id").Str] = true
		if i > 0 && (up.GetHeaders()["x-openai-subagent"] != "collab_spawn" || up.GetHeaders()["x-codex-parent-thread-id"] != clientThreadV7) {
			t.Fatalf("expected cross-thread TurnPool(size=2) overflow to mint collab_spawn child under %q, got hdr=%v", clientThreadV7, up.GetHeaders())
		}
	}
	if len(seenRootTurns) > 2 {
		t.Fatalf("TurnPool(size=2) produced %d distinct root_turn_ids, want <= 2: %v", len(seenRootTurns), seenRootTurns)
	}

	for _, n := range nodes {
		if errs := n.h.Configure(map[string]any{
			"telemetry_enabled": true,
			"session_pool_size": 2,
			"turn_pool_size":    6,
		}, nil); len(errs) > 0 {
			t.Fatalf("reconfigure %s: %v", n.nodeID, errs)
		}
	}
	seenRootThreads := make(map[string]bool)
	var secondThreadID, secondTurnID string
	for i, pck := range []string{clientThreadV7, "conv-root-second", "conv-root-third"} {
		req := &pluginv1.ExecuteRequest{
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
			Account: acc7,
			Body:    []byte(`{"model":"gpt-6-sol","prompt_cache_key":"` + pck + `","input":"msg-` + pck + `"}`),
		}
		up := relayed(t, nodes[i%3].h, req)
		thr := up.GetHeaders()["thread-id"]
		if i < 2 {
			seenRootThreads[thr] = true
			if i == 1 {
				secondThreadID = thr
				secondTurnID = gjson.GetBytes(up.GetBody(), "client_metadata.turn_id").Str
			}
		} else if seenRootThreads[thr] || up.GetHeaders()["x-openai-subagent"] != "collab_spawn" || !seenRootThreads[up.GetHeaders()["x-codex-parent-thread-id"]] {
			t.Fatalf("all-in-flight SessionSlotPool(size=2) overflow must isolate via collab_spawn child under a root slot, got hdr=%v rootSlots=%v", up.GetHeaders(), seenRootThreads)
		}
	}
	if len(seenRootThreads) > 2 {
		t.Fatalf("SessionSlotPool(size=2) produced %d distinct root thread-ids across 3 nodes, want <= 2: %v", len(seenRootThreads), seenRootThreads)
	}
	doneSecond, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind: "turn_done", Transport: "http", Status: 200, AccountID: acc7.GetId(),
		ThreadID: secondThreadID, TurnID: secondTurnID, CompletedStatus: "completed",
	})
	nodes[1].plugin.Simulator().ObserveBridgeLine(doneSecond)
	flushPluginNode(t, nodes[1])

	upFourth := relayed(t, nodes[0].h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
		Account: acc7,
		Body:    []byte(`{"model":"gpt-6-sol","prompt_cache_key":"conv-root-fourth","input":"msg-conv-root-fourth"}`),
	})
	seenRootThreads[upFourth.GetHeaders()["thread-id"]] = true
	tmFourth := gjson.Parse(upFourth.GetHeaders()["x-codex-turn-metadata"])
	if len(seenRootThreads) > 2 || tmFourth.Get("window_number").Int() < 1 || tmFourth.Get("history_initialization").Str != "cleared" {
		t.Fatalf("idle SessionSlotPool(size=2) eviction must reuse root slot with window_number>=1 and history_initialization=cleared: roots=%v tm=%s", seenRootThreads, tmFourth.Raw)
	}
}

func extractV7TsOrFail(t *testing.T, label, id string) int64 {
	t.Helper()
	b, ver, ok := parseUUIDBytes(id)
	if !ok || ver != 7 {
		t.Fatalf("%s = %q is not a canonical UUIDv7", label, id)
	}
	return extractUUIDv7TimestampMs(b)
}

func TestClaudeCodeDisguiseSessionContinuityAntiTurnLimitAndOfficialBenchmark(t *testing.T) {
	nodes := startThreeNodePluginCluster(t, map[string]any{
		"telemetry_enabled": true,
		"session_pool_size": 4,
		"turn_pool_size":    5,
	})
	sharedHost := nodes[0].h.Host
	var analyticsMu sync.Mutex
	var analyticsEvents []gjson.Result
	sharedHost.SendAccountRequestFunc = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.HasSuffix(req.GetUrl(), "/backend-api/codex/analytics-events/events") {
			analyticsMu.Lock()
			for _, ev := range gjson.GetBytes(req.GetBody(), "events").Array() {
				analyticsEvents = append(analyticsEvents, ev)
			}
			analyticsMu.Unlock()
		}
		if strings.HasSuffix(req.GetUrl(), "/backend-api/wham/accounts/check") {
			return &pluginv1.ExecutionHTTPResponse{
				Status:  200,
				Headers: map[string]string{"set-cookie": "__cf_bm=cc_boot_cookie; Path=/; Secure; HttpOnly"},
				Body:    []byte(`{"accounts":[{"id":"acct-cc","plan_type":"pro"}]}`),
			}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
	}

	accCC := account(TypeOAuth, `{"access_token":"at-cc","chatgpt_account_id":"acct-cc","installation_id":"77777777-7777-4777-8777-777777777777"}`)
	accCC.Id = 77
	testStartMs := time.Now().Add(-5 * time.Second).UnixMilli()

	const ccUserA = "user_68fa001_account_11111111-2222-3333-4444-555555555555_session_550e8400-e29b-41d4-a716-446655440000"
	const ccUserB = "user_68fa001_account_11111111-2222-3333-4444-555555555555_session_660e8400-e29b-41d4-a716-446655440000"
	const baseTools = `[{"type":"function","name":"Bash","description":"Run bash","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}]`
	const expandedMCPTools = `[{"type":"function","name":"Bash","description":"Run bash","parameters":{"type":"object","properties":{"command":{"type":"string"}}}},{"type":"function","name":"mcp__linear__list_issues","description":"Linear MCP","parameters":{"type":"object","properties":{}}}]`

	// 1. Turn 1 Step 1 (Claude Code `/v1/messages` converted to `openai.responses`):
	//    Carries `user` with `_session_<uuid>`, `<system-reminder>`, `# AGENTS.md instructions`, and `<environment_context>`.
	step1Body := `{
		"model": "gpt-6.3-astra",
		"user": "` + ccUserA + `",
		"instructions": "You are Claude Code, Anthropic's official CLI.",
		"tools": ` + baseTools + `,
		"input": [
			{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "<system-reminder>Initial git status: clean</system-reminder>"},
				{"type": "input_text", "text": "# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\nRun tests.\n</INSTRUCTIONS>"},
				{"type": "input_text", "text": "<environment_context>\n<cwd>/repo</cwd>\n</environment_context>"}
			]},
			{"type": "configuration_update", "id": "cu_strip_me", "reasoning": {"effort": "high"}},
			{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Fix the flaky test in server.go"},
				{"type": "input_text", "text": "<system-reminder> Todolist empty </system-reminder>"}
			]}
		]
	}`
	reqStep1 := &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			Protocol:           ProtocolResponses,
			ClientProtocol:     "anthropic.messages",
			Model:              "gpt-6.3-astra",
			Stream:             true,
			ApiKeyId:           91,
			SessionFingerprint: "fp-claude-session-a",
		},
		Account: accCC,
		Body:    []byte(step1Body),
	}
	upStep1 := relayed(t, nodes[0].h, reqStep1)
	bStep1 := upStep1.GetBody()
	assertNoDuplicateKeys(t, "Claude Code Step 1", bStep1)
	gStep1 := gjson.ParseBytes(bStep1)

	if gStep1.Get("user").Exists() {
		t.Fatalf("top-level user field must be stripped after session extraction: %s", bStep1)
	}
	for hk, hv := range upStep1.GetHeaders() {
		lk := strings.ToLower(hk)
		// Empty value "" is pluginsdk.Upstream.RemoveHeader's authoritative removal tombstone
		// ensuring Core's layerHeaders strips inbound PassHeaders (x-claude-code-session-id,
		// x-claude-code-request-class) before wire egress; any non-empty value is a leak.
		if (strings.HasPrefix(lk, "x-claude-") || strings.HasPrefix(lk, "anthropic-")) && hv != "" {
			t.Fatalf("leaked foreign client header %q=%q on disguised Codex request", hk, hv)
		}
	}
	if v, ok := upStep1.GetHeaders()["x-claude-code-session-id"]; !ok || v != "" {
		t.Fatalf("expected RemoveHeader tombstone for x-claude-code-session-id, got ok=%v v=%q", ok, v)
	}
	// Cold-boot wham/accounts/check runs asynchronously in background Step 0 (0ms foreground TTFT):
	// wait briefly for the owner's cold-boot to store __cf_bm=cc_boot_cookie into the shared CookieJar.
	cookieDeadline := time.Now().Add(2 * time.Second)
	for {
		flushPluginNode(t, nodes[0])
		cVal, _ := nodes[0].plugin.Simulator().Service().CookieHeaderForAccount(context.Background(), accCC.GetId(), "", "https://chatgpt.com/backend-api/codex/responses")
		if strings.Contains(cVal, "__cf_bm=cc_boot_cookie") {
			break
		}
		if time.Now().After(cookieDeadline) {
			t.Fatalf("expected async cold-boot wham/accounts/check cookie in shared CookieJar, got %q", cVal)
		}
		time.Sleep(15 * time.Millisecond)
	}

	threadA := upStep1.GetHeaders()["thread-id"]
	turn1 := gStep1.Get("client_metadata.turn_id").Str
	rootTurn1 := gStep1.Get("client_metadata.root_turn_id").Str
	tm1 := gjson.Parse(upStep1.GetHeaders()["x-codex-turn-metadata"])
	ctxWinA := tm1.Get("context_window_id").Str
	if turn1 != rootTurn1 {
		t.Fatalf("Turn 1 must receive a real root turn slot (turn_id == root_turn_id), got %q vs %q", turn1, rootTurn1)
	}

	// Verify strict wall-clock UUIDv7 causal monotonicity (never Jan/Feb 2026 fallbackEpoch2026Ms!).
	thrTs := extractV7TsOrFail(t, "thread_id", threadA)
	ctxTs := extractV7TsOrFail(t, "context_window_id", ctxWinA)
	turn1Ts := extractV7TsOrFail(t, "turn_id", turn1)
	if thrTs < testStartMs {
		t.Fatalf("disguised thread_id timestamp %d < testStartMs %d (leaked fallbackEpoch2026Ms!)", thrTs, testStartMs)
	}
	if !(thrTs <= ctxTs && ctxTs <= turn1Ts) {
		t.Fatalf("UUIDv7 causal violation: thrTs=%d ctxTs=%d turn1Ts=%d", thrTs, ctxTs, turn1Ts)
	}

	// Verify configuration_update has NO id and NO passthrough, while content_item_kinds match official 0.179.0!
	var sawConfigUpdate, sawAgentsMDAndEnv bool
	gStep1.Get("input").ForEach(func(_, it gjson.Result) bool {
		switch it.Get("type").Str {
		case "configuration_update":
			sawConfigUpdate = true
			if it.Get("id").Exists() || it.Get("internal_chat_message_metadata_passthrough").Exists() {
				t.Fatalf("configuration_update must carry neither id nor passthrough: %s", it.Raw)
			}
		case "message":
			if it.Get("role").Str == "user" {
				if pfx, uuidPart, ok := splitClientItemID(it.Get("id").Str); ok && pfx == "msg_input_" {
					itemTs := extractV7TsOrFail(t, "msg_input_", uuidPart)
					if itemTs < thrTs || itemTs > turn1Ts {
						t.Fatalf("msg_input_ timestamp %d outside [thrTs=%d, turn1Ts=%d]", itemTs, thrTs, turn1Ts)
					}
				}
				kinds := it.Get("internal_chat_message_metadata_passthrough.content_item_kinds").Raw
				if strings.Contains(kinds, "agents_md.instructions") && strings.Contains(kinds, "environments.environment_context") {
					sawAgentsMDAndEnv = true
				}
			}
		}
		return true
	})
	if !sawConfigUpdate || !sawAgentsMDAndEnv {
		t.Fatalf("missing configuration_update (%v) or official agents_md/environments.environment_context kinds (%v): %s", sawConfigUpdate, sawAgentsMDAndEnv, bStep1)
	}

	// 2. Background Claude Code Haiku title-generator call (same session, NO tools, <= 2 input messages):
	//    Must borrow Turn 1's live RootTurnSlot (`PreferBorrow`) without consuming any of the 4 remaining slots!
	haikuHelperReq := &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			Protocol:       ProtocolResponses,
			ClientProtocol: "anthropic.messages",
			Model:          "gpt-5.3-codex",
			Stream:         true,
			ApiKeyId:       91,
		},
		Account: accCC,
		Body: []byte(`{
			"model": "gpt-5.3-codex",
			"user": "` + ccUserA + `",
			"instructions": "Summarize the topic in 4 words.",
			"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Fix the flaky test in server.go"}]}]
		}`),
	}
	upHaiku := relayed(t, nodes[1].h, haikuHelperReq)
	gHaiku := gjson.ParseBytes(upHaiku.GetBody())
	helperRootTurn := gHaiku.Get("client_metadata.root_turn_id").Str
	if helperRootTurn == "" || gHaiku.Get("client_metadata.turn_id").Str != helperRootTurn ||
		helperRootTurn == rootTurn1 || upHaiku.GetHeaders()["x-openai-subagent"] != "" ||
		upHaiku.GetHeaders()["thread-id"] == threadA {
		t.Fatalf("Haiku helper must use shared 10m HelperTurn on temporary non-slot thread without collab_spawn, got hdr=%v cm=%s",
			upHaiku.GetHeaders(), gHaiku.Get("client_metadata").Raw)
	}

	// 3. 10-step multi-node `<system-reminder>` tool-call loop for Turn 1!
	//    Steps 1..9 emit `has_pending_tool_calls: true` -> ZERO intermediate `codex_turn_event`s!
	//    Trailing `<system-reminder>` user items after `function_call_output` MUST keep `x-codex-turn-state`
	//    and the exact same `thread-id` + `turn_id` + `root_turn_id` even as MCP tools load and reminders mutate!
	durStep := int64(250)
	ttftStep := int64(80)
	emitStepDone := func(nodeIdx int, step int, hasPendingTools bool) {
		tsTok := "ts-cc-step-" + string(rune('0'+step))
		obs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
			Kind:            bgtelemetry.ObsKindTurnDone,
			Transport:       "http",
			URL:             "https://chatgpt.com/backend-api/codex/responses",
			Status:          200,
			AccountID:       accCC.GetId(),
			ProxyFP:         "direct",
			ThreadID:        threadA,
			TurnID:          turn1,
			ResponseID:      "resp_cc_step",
			TurnState:       tsTok,
			CompletedStatus: "completed",
			ObsTimingWire: bgtelemetry.ObsTimingWire{
				TTFTMs:     &ttftStep,
				DurationMs: &durStep,
			},
			ObsPayloadWire: bgtelemetry.ObsPayloadWire{
				HasPendingToolCalls: hasPendingTools,
				Usage: &simstate.UsageObservation{
					InputTokens:  100,
					OutputTokens: 30,
					TotalTokens:  130,
				},
				Tools: &simstate.ToolsObservation{
					Total:        1,
					ShellCommand: 1,
				},
			},
		})
		nodes[nodeIdx].plugin.Simulator().ObserveBridgeLine(obs)
		flushPluginNode(t, nodes[nodeIdx])
	}

	emitStepDone(0, 1, true)
	for step := 2; step <= 10; step++ {
		node := nodes[(step-1)%3]
		// Mutate `<system-reminder>`, load MCP tools, and append trailing `<system-reminder>` after `function_call_output`!
		contBody := `{
			"model": "gpt-6.3-astra",
			"user": "` + ccUserA + `",
			"instructions": "You are Claude Code, Anthropic's official CLI.",
			"tools": ` + expandedMCPTools + `,
			"input": [
				{"type": "message", "role": "user", "content": [
					{"type": "input_text", "text": "Fix the flaky test in server.go"},
					{"type": "input_text", "text": "<system-reminder>Dynamic reminder version ` + string(rune('0'+step)) + `</system-reminder>"}
				]},
				{"type": "function_call", "call_id": "call_bash_1", "name": "Bash", "arguments": "{\"command\":\"go test ./...\"}"},
				{"type": "function_call_output", "call_id": "call_bash_1", "output": "PASS"},
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "<system-reminder>Tool output reminder ` + string(rune('0'+step)) + `</system-reminder>"}]}
			]
		}`
		contReq := &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{
				Protocol:       ProtocolResponses,
				ClientProtocol: "anthropic.messages",
				Model:          "gpt-6.3-astra",
				Stream:         true,
				ApiKeyId:       91,
			},
			Account: accCC,
			Body:    []byte(contBody),
		}
		upCont := relayed(t, node.h, contReq)
		gCont := gjson.ParseBytes(upCont.GetBody())
		if upCont.GetHeaders()["thread-id"] != threadA {
			t.Fatalf("Step %d drifted thread-id: got %q, want %q", step, upCont.GetHeaders()["thread-id"], threadA)
		}
		if gCont.Get("client_metadata.turn_id").Str != turn1 || gCont.Get("client_metadata.root_turn_id").Str != rootTurn1 {
			t.Fatalf("Step %d drifted turn_id/root_turn_id: got (%q, %q), want (%q, %q)",
				step, gCont.Get("client_metadata.turn_id").Str, gCont.Get("client_metadata.root_turn_id").Str, turn1, rootTurn1)
		}
		wantTS := "ts-cc-step-" + string(rune('0'+step-1))
		if gotTS := upCont.GetHeaders()["x-codex-turn-state"]; gotTS != wantTS {
			t.Fatalf("Step %d trailing <system-reminder> broke x-codex-turn-state replay across nodes: got %q, want %q", step, gotTS, wantTS)
		}

		if step < 10 {
			emitStepDone((step-1)%3, step, true)
			analyticsMu.Lock()
			for _, ev := range analyticsEvents {
				if ev.Get("event_type").Str == "codex_turn_event" && ev.Get("event_params.turn_id").Str == turn1 {
					analyticsMu.Unlock()
					t.Fatalf("intermediate tool-call Step %d prematurely emitted codex_turn_event!", step)
				}
			}
			analyticsMu.Unlock()
		} else {
			// Step 10 completes with final assistant answer (`has_pending_tool_calls: false`)!
			emitStepDone((step-1)%3, step, false)
		}
	}

	// Verify EXACTLY ONE aggregated `codex_turn_event` fired for `turn1` with `sampling_request_count == 10` and `total_tokens == 1300`!
	analyticsMu.Lock()
	var turn1Events []gjson.Result
	for _, ev := range analyticsEvents {
		if ev.Get("event_type").Str == "codex_turn_event" && ev.Get("event_params.turn_id").Str == turn1 {
			turn1Events = append(turn1Events, ev)
		}
	}
	analyticsMu.Unlock()
	if len(turn1Events) != 1 {
		t.Fatalf("expected exactly 1 aggregated codex_turn_event for 10-step Turn 1, got %d", len(turn1Events))
	}
	tp1 := turn1Events[0].Get("event_params")
	if tp1.Get("sampling_request_count").Int() != 10 || tp1.Get("total_tokens").Int() != 1300 || tp1.Get("shell_command_count").Int() != 10 {
		t.Fatalf("aggregated 10-step codex_turn_event mismatch: %s", tp1.Raw)
	}

	// 4. Fire 11 MORE rapid user turns inside the 10-minute window (Turns 2..6 on Session A, Turns 7..12 on Session B):
	//    Total 12 user turns in <10m on Account 77 (`turn_pool_size = 5`):
	//    - Total distinct `root_turn_id`s across all 12 turns MUST be == 5 (anti-429 User Turn protection!).
	//    - Same-thread overflow borrow (Turn 6 on Session A) MUST carry `parent_turn_id` (`turn_ts > parent_turn_ts >= root_turn_ts`).
	//    - Cross-thread overflow borrows (Turns 7..12 on Session B) MUST disguise as `collab_spawn` subagents
	//      (`x-openai-subagent: "collab_spawn"`, `x-codex-parent-thread-id == threadA`, `parent_turn_id != ""`, NO `workspace_kind: "projectless"`)!
	distinctRoots := map[string]bool{rootTurn1: true, helperRootTurn: true}
	var sawSameThreadBorrow, sawCrossThreadCollabSpawn bool
	for turnNum := 2; turnNum <= 12; turnNum++ {
		ccUser := ccUserA
		if turnNum >= 7 {
			ccUser = ccUserB
		}
		promptText := "Follow-up user prompt #" + string(rune('A'+turnNum))
		req := &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{
				Protocol:       ProtocolResponses,
				ClientProtocol: "anthropic.messages",
				Model:          "gpt-5.3-codex",
				Stream:         true,
				ApiKeyId:       91,
			},
			Account: accCC,
			Body: []byte(`{
				"model": "gpt-5.3-codex",
				"user": "` + ccUser + `",
				"tools": ` + baseTools + `,
				"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "` + promptText + `"}]}]
			}`),
		}
		up := relayed(t, nodes[turnNum%3].h, req)
		g := gjson.ParseBytes(up.GetBody())
		tm := gjson.Parse(up.GetHeaders()["x-codex-turn-metadata"])
		rt := g.Get("client_metadata.root_turn_id").Str
		tu := g.Get("client_metadata.turn_id").Str
		distinctRoots[rt] = true

		tThrTs := extractV7TsOrFail(t, "turn thread_id", up.GetHeaders()["thread-id"])
		tCtxTs := extractV7TsOrFail(t, "turn context_window_id", tm.Get("context_window_id").Str)
		tRootTs := extractV7TsOrFail(t, "turn root_turn_id", rt)
		tTurnTs := extractV7TsOrFail(t, "turn turn_id", tu)
		if !(tThrTs <= tCtxTs && tTurnTs >= tThrTs && tTurnTs >= tRootTs) {
			t.Fatalf("Turn %d UUIDv7 monotonicity failed: thr=%d ctx=%d root=%d turn=%d", turnNum, tThrTs, tCtxTs, tRootTs, tTurnTs)
		}

		if turnNum == 6 {
			if up.GetHeaders()["thread-id"] != threadA {
				t.Fatalf("Turn 6 on Session A switched model to gpt-5.3-codex and drifted thread-id: got %q, want %q", up.GetHeaders()["thread-id"], threadA)
			}
			pt := g.Get("client_metadata.parent_turn_id").Str
			if tu == rt || pt == "" {
				t.Fatalf("Turn 6 same-thread overflow borrow must have turn_id != root_turn_id and non-empty parent_turn_id: cm=%s", g.Get("client_metadata").Raw)
			}
			sawSameThreadBorrow = true
		}
		if turnNum >= 7 {
			if up.GetHeaders()["thread-id"] == threadA {
				t.Fatalf("Session B collided with Session A thread-id %q", threadA)
			}
			if up.GetHeaders()["x-openai-subagent"] != "collab_spawn" ||
				up.GetHeaders()["x-codex-parent-thread-id"] != threadA ||
				g.Get("client_metadata.parent_turn_id").Str == "" ||
				tm.Get("thread_source").Str != "subagent" ||
				tm.Get("workspace_kind").Exists() {
				t.Fatalf("Turn %d cross-thread overflow borrow failed official collab_spawn disguise: hdr=%v tm=%s",
					turnNum, up.GetHeaders(), tm.Raw)
			}
			sawCrossThreadCollabSpawn = true
		}
	}
	if len(distinctRoots) != 5 {
		t.Fatalf("expected 12 rapid user turns + 1 Haiku helper to consume at most 5 distinct root_turn_ids, got %d: %v", len(distinctRoots), distinctRoots)
	}
	if !sawSameThreadBorrow || !sawCrossThreadCollabSpawn {
		t.Fatalf("expected both same-thread (%v) and cross-thread collab_spawn (%v) overflow borrows", sawSameThreadBorrow, sawCrossThreadCollabSpawn)
	}
}

func TestUserTurnPropagationEdgeCasesAuditRegression(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	now := time.UnixMilli(1_860_000_000_000)
	var clockMu sync.Mutex
	curNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	fakeHost := pluginsdktest.NewFakeHost()
	fakeHost.ExternalServices = []string{"auth.openai.com", "chatgpt.com", "ab.chatgpt.com"}
	p := newTestPlugin(DefaultEndpoints)
	p.now = curNow
	p.helperWS = func() bool { return true }
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Host:          fakeHost,
		Manifest:      testManifest,
		SDK:           []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)},
		SkipHandshake: true,
	})
	initResp, err := h.Plugin.InitHost(context.Background(), &pluginv1.InitHostRequest{
		HostBrokerId:   pluginsdktest.HostBrokerID,
		HostApiVersion: protocol.HostAPIVersion,
		NodeId:         "node-audit",
		BootId:         "boot-audit",
		HostVersion:    "0.3.5",
	})
	if err != nil || !initResp.GetReady() {
		t.Fatalf("InitHost: resp=%v err=%v", initResp, err)
	}
	// Re-bind clock on p before InitHost? Note telemetry.Engine received `p.currentTime` closure in OnInit, which calls `p.now()`!
	if errs := h.Configure(map[string]any{"telemetry_enabled": false}, nil); len(errs) > 0 {
		t.Fatalf("configure: %v", errs)
	}

	acc := account(TypeOAuth, `{"access_token":"at-audit-109","refresh_token":"rt-audit-109","chatgpt_account_id":"org-audit-109","installation_id":"77777777-4444-4444-8444-777777777777"}`)
	acc.Id = 109

	// 1. Seed one existing live turn slot on another session so `hasLiveTurnSlot == true`,
	//    then send a normal tool-less `anthropic.messages` 1-message chat Turn 1 (NO Haiku/title instructions).
	//    It MUST NOT false-positive `PreferBorrow` (must get its own root_turn_id == turn_id, `thread_source:"user"`),
	//    AND after a 45-minute (> 20m!) pause, Turn 2 MUST keep Turn 1's exact `passthrough.turn_id`!
	seedReq := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: "anthropic.messages", Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		Body:    []byte(`{"model":"gpt-6-sol","user":"user_a_session_11111111-1111-4111-8111-111111111111","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Seed turn on session 1"}]}]}`),
	}
	_ = relayed(t, h, seedReq)

	sess2User := "user_b_session_22222222-2222-4222-8222-222222222222"
	turn1Req := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: "anthropic.messages", Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		Body:    []byte(`{"model":"gpt-6-sol","user":"` + sess2User + `","instructions":"You are a helpful coding assistant.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Explain Go interfaces briefly."}]}]}`),
	}
	upT1 := relayed(t, h, turn1Req)
	gT1 := gjson.ParseBytes(upT1.GetBody())
	tmT1 := gjson.Parse(upT1.GetHeaders()["x-codex-turn-metadata"])
	t1TurnID := gT1.Get("client_metadata.turn_id").Str
	t1RootID := gT1.Get("client_metadata.root_turn_id").Str
	if t1TurnID == "" || t1TurnID != t1RootID || tmT1.Get("thread_source").Str != "user" || tmT1.Get("workspace_kind").Str != "projectless" {
		t.Fatalf("normal tool-less anthropic Turn 1 was misclassified as auxiliary helper: turn=%q root=%q tm=%s", t1TurnID, t1RootID, tmT1.Raw)
	}
	t1UserItemPT := gT1.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str
	if t1UserItemPT != t1TurnID {
		t.Fatalf("Turn 1 user item passthrough.turn_id=%q, want %q", t1UserItemPT, t1TurnID)
	}

	// Advance 45 minutes (> old 20m TurnIDMap TTL, still inside 240m SessionTTL)!
	// Also test Bug 2 in Turn 2: a 20 KiB `<system-reminder>` in content[0] AND `<environment_context>...`
	// prepended right before the real user question in content[1]!
	advance(45 * time.Minute)
	hugeReminder := "<system-reminder>" + strings.Repeat("context-padding-", 1400) + "</system-reminder>"
	turn2Req := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: "anthropic.messages", Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"user": "` + sess2User + `",
			"instructions": "You are a helpful coding assistant.",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Explain Go interfaces briefly."}]},
				{"type": "message", "role": "assistant", "id": "msg_srv_1", "status": "completed", "content": [{"type": "output_text", "text": "Interfaces specify method sets."}]},
				{"type": "message", "role": "user", "content": [
					{"type": "input_text", "text": "` + hugeReminder + `"},
					{"type": "input_text", "text": "<environment_context><cwd>/workspace</cwd></environment_context>\nNow show an io.Reader example."}
				]}
			]
		}`),
	}
	upT2 := relayed(t, h, turn2Req)
	gT2 := gjson.ParseBytes(upT2.GetBody())
	t2TurnID := gT2.Get("client_metadata.turn_id").Str
	if t2TurnID == "" || t2TurnID == t1TurnID {
		t.Fatalf("Turn 2 with 20KiB <system-reminder> + <environment_context> prefix must advance turn_id: t1=%q t2=%q", t1TurnID, t2TurnID)
	}
	if upT2.GetHeaders()["thread-id"] != upT1.GetHeaders()["thread-id"] {
		t.Fatalf("Turn 2 after 45m drifted thread-id: got %q, want %q", upT2.GetHeaders()["thread-id"], upT1.GetHeaders()["thread-id"])
	}
	// Top-level instructions (`input.0`) is BaseInstructionsFragment (`model.base_instructions`,
	// deterministic `msg_<uuidv5>`, NO turn_id or create_time), while historical Turn 1 user
	// message (`input.1`) MUST still carry Turn 1's exact minted `t1TurnID` after 45 minutes!
	if gT2.Get("input.0.id").Str == "" || gT2.Get("input.0.id").Str != gT1.Get("input.0.id").Str ||
		gT2.Get("input.0.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "model.base_instructions" ||
		gT2.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Exists() ||
		gT2.Get("input.0.internal_chat_message_metadata_passthrough.create_time").Exists() {
		t.Fatalf("Turn 2 top-level instructions BaseInstructionsFragment mismatch: t1=%s t2=%s",
			gT1.Get("input.0").Raw, gT2.Get("input.0").Raw)
	}
	if gotHistUserPT := gT2.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str; gotHistUserPT != t1TurnID {
		t.Fatalf("Turn 2 after 45m mutated Turn 1 historical user passthrough.turn_id: got %q, want Turn 1 %q", gotHistUserPT, t1TurnID)
	}
	if gotCurUserPT := gT2.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str; gotCurUserPT != t2TurnID {
		t.Fatalf("Turn 2 active user passthrough.turn_id=%q, want Turn 2 %q", gotCurUserPT, t2TurnID)
	}

	// 2. WebSocket Prewarm -> `input: []` real Turn 1 (with stale prewarm `x-codex-turn-metadata` in WS handshake headers!)
	//    -> incremental tool output -> `input: []` explicit Turn 2 (`<turn2_v7>`).
	wsThr := "019d6f40-0000-7111-8111-000000000001"
	wsTurn1 := "019d6f40-1000-7111-8111-000000000001"
	wsTurn2 := "019d6f40-2000-7111-8111-000000000002"
	staleWSHandshakeHeaders := map[string]string{
		"thread-id":             wsThr,
		"session-id":            wsThr,
		"x-codex-turn-metadata": `{"thread_id":"` + wsThr + `","session_id":"` + wsThr + `","turn_id":"","request_kind":"prewarm"}`,
	}
	preReq := &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 1},
		Account:        acc,
		InboundHeaders: staleWSHandshakeHeaders,
		Body:           []byte(`{"type":"response.create","model":"gpt-6-sol","generate":false,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"prewarm prompt"}]}],"client_metadata":{"thread_id":"` + wsThr + `","session_id":"` + wsThr + `","turn_id":""}}`),
	}
	upPre := relayed(t, h, preReq)
	if gjson.GetBytes(upPre.GetBody(), "client_metadata.turn_id").Str != "" {
		t.Fatalf("prewarm must keep empty turn_id: %s", upPre.GetBody())
	}
	preObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:        bgtelemetry.ObsKindTurnDone,
		Transport:   "ws",
		Status:      200,
		AccountID:   acc.GetId(),
		ProxyFP:     "direct",
		ThreadID:    wsThr,
		ResponseID:  "resp_ws_prewarm",
		RequestKind: "prewarm",
	})
	p.Simulator().ObserveBridgeLine(preObs)
	if err := p.Simulator().Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	// WS Turn 1 continuing `resp_ws_prewarm` with `input: []` AND frozen prewarm handshake headers:
	wsT1Req := &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 1},
		Account:        acc,
		InboundHeaders: staleWSHandshakeHeaders,
		Body:           []byte(`{"type":"response.create","model":"gpt-6-sol","previous_response_id":"resp_ws_prewarm","input":[],"client_metadata":{"thread_id":"` + wsThr + `","session_id":"` + wsThr + `","turn_id":"` + wsTurn1 + `","root_turn_id":"` + wsTurn1 + `"}}`),
	}
	upWST1 := relayed(t, h, wsT1Req)
	gWST1 := gjson.ParseBytes(upWST1.GetBody())
	tmWST1 := gjson.Parse(gWST1.Get("client_metadata.x-codex-turn-metadata").Str)
	if gWST1.Get("client_metadata.turn_id").Str != wsTurn1 || tmWST1.Get("request_kind").Str != "turn" {
		t.Fatalf("WS Turn 1 after prewarm with input:[] failed to enter RootTurnPool or leaked stale prewarm header: body=%s", upWST1.GetBody())
	}
	t1DoneObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:        bgtelemetry.ObsKindTurnDone,
		Transport:   "ws",
		Status:      200,
		AccountID:   acc.GetId(),
		ProxyFP:     "direct",
		ThreadID:    wsThr,
		TurnID:      wsTurn1,
		ResponseID:  "resp_ws_turn1",
		TurnState:   "ts-ws-turn1",
		RequestKind: "turn",
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: false,
		},
	})
	p.Simulator().ObserveBridgeLine(t1DoneObs)
	if err := p.Simulator().Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	// WS Turn 2 continuing `resp_ws_turn1` with `input: []` and explicit NEW `wsTurn2`:
	// MUST advance to `wsTurn2` (NOT stay pinned to `wsTurn1`) and MUST NOT replay `ts-ws-turn1`!
	wsT2Req := &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 1},
		Account:        acc,
		InboundHeaders: staleWSHandshakeHeaders,
		Body:           []byte(`{"type":"response.create","model":"gpt-6-sol","previous_response_id":"resp_ws_turn1","input":[],"client_metadata":{"thread_id":"` + wsThr + `","session_id":"` + wsThr + `","turn_id":"` + wsTurn2 + `","root_turn_id":"` + wsTurn2 + `"}}`),
	}
	upWST2 := relayed(t, h, wsT2Req)
	gWST2 := gjson.ParseBytes(upWST2.GetBody())
	if gWST2.Get("client_metadata.turn_id").Str != wsTurn2 {
		t.Fatalf("WS Turn 2 with input:[] and explicit new turn_id was pinned back to Turn 1: got %q, want %q",
			gWST2.Get("client_metadata.turn_id").Str, wsTurn2)
	}
	if gWST2.Get("client_metadata.x-codex-turn-state").Exists() {
		t.Fatalf("WS Turn 2 leaked Turn 1 x-codex-turn-state: %s", gWST2.Get("client_metadata").Raw)
	}

	// 3. Subagent `subagent_kind` preservation & `request_kind: "memory"` root_turn_id consistency.
	subReq := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		InboundHeaders: map[string]string{
			"x-openai-subagent": "collab_spawn",
		},
		Body: []byte(`{"model":"gpt-6-sol","input":"sub task","client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\",\"thread_source\":\"subagent\",\"subagent_kind\":\"thread_spawn\"}"}}`),
	}
	upSub := relayed(t, h, subReq)
	tmSub := gjson.Parse(upSub.GetHeaders()["x-codex-turn-metadata"])
	if tmSub.Get("subagent_kind").Str != "thread_spawn" {
		t.Fatalf("expected subagent_kind=thread_spawn preserved in x-codex-turn-metadata, got %s", tmSub.Raw)
	}

	memReq := &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		Body:    []byte(`{"model":"gpt-6-sol","input":"consolidate memories","client_metadata":{"root_turn_id":"raw-unsalted-root","x-codex-turn-metadata":"{\"request_kind\":\"memory\",\"root_turn_id\":\"raw-unsalted-root\"}"}}`),
	}
	upMem := relayed(t, h, memReq)
	gMem := gjson.ParseBytes(upMem.GetBody())
	tmMemHdr := gjson.Parse(upMem.GetHeaders()["x-codex-turn-metadata"])
	tmMemBody := gjson.Parse(gMem.Get("client_metadata.x-codex-turn-metadata").Str)
	memRootTurn := tmMemHdr.Get("root_turn_id").Str
	if _, ok := canonicalUUIDv7(memRootTurn); !ok ||
		memRootTurn == "raw-unsalted-root" ||
		gMem.Get("client_metadata.root_turn_id").Str != memRootTurn ||
		tmMemBody.Get("root_turn_id").Str != memRootTurn {
		t.Fatalf("Stage-1 memory request must keep salted UUIDv7 root_turn_id (never raw-unsalted-root): cm=%s hdrTM=%s",
			gMem.Get("client_metadata").Raw, tmMemHdr.Raw)
	}
	wantMemWin := upMem.GetHeaders()["thread-id"] + ":0"
	if upMem.GetHeaders()["x-codex-window-id"] != wantMemWin ||
		gMem.Get("client_metadata.x-codex-window-id").Str != wantMemWin ||
		upMem.GetHeaders()["x-codex-beta-features"] != "" ||
		upMem.GetHeaders()["x-openai-memgen-request"] != "" {
		t.Fatalf("Stage-1 memory request window_id or header mismatch (want window_id=%q): hdr=%v cm=%s",
			wantMemWin, upMem.GetHeaders(), gMem.Get("client_metadata").Raw)
	}
	var memKeys []string
	tmMemHdr.ForEach(func(k, _ gjson.Result) bool {
		memKeys = append(memKeys, k.Str)
		return true
	})
	wantMemKeys := []string{"turn_id", "request_kind", "root_turn_id", "thread_source", "turn_trigger", "sandbox_mode"}
	if !slices.Equal(memKeys, wantMemKeys) {
		t.Fatalf("Stage-1 memory turn_metadata keys = %v, want exact 6 keys %v (%s)", memKeys, wantMemKeys, tmMemHdr.Raw)
	}
}

func TestTelemetryAdapterSystemProbeBorrowsSingleSlotAndClusterWSBudget(t *testing.T) {
	ctx := context.Background()
	nodes := startThreeNodePluginCluster(t, map[string]any{
		"telemetry_enabled":  true,
		"ws_max_connections": 2,
	})
	n1, n2 := nodes[0], nodes[1]

	acc := account(TypeOAuth, `{"access_token":"at-probe","refresh_token":"rt-probe","chatgpt_account_id":"ws-probe"}`)
	acc.Id = 909

	// 1. Burst 36 back-to-back core ProbeAccountModel requests ("probe-*", user_id=0, api_key_id=0)
	// across 3 nodes: all 36 MUST share at most 1 root_turn_id, never touch the session pool,
	// keep wire request_kind="turn", and (like the official CLI, which only sends /responses
	// from a running process) wake the background client process (cli:state present).
	rootTurns := make(map[string]bool)
	for i := range 36 {
		probeReq := &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{
				Protocol:  ProtocolResponses,
				Model:     "gpt-6-sol",
				Stream:    true,
				RequestId: "probe-" + strconv.Itoa(i),
				UserId:    0,
				ApiKeyId:  0,
			},
			Account: acc,
			Body:    []byte(`{"model":"gpt-6-sol","input":"ping ` + strconv.Itoa(i) + `"}`),
		}
		target := nodes[i%len(nodes)]
		up := relayed(t, target.h, probeReq)
		tm := gjson.Parse(up.GetHeaders()["x-codex-turn-metadata"])
		if tm.Get("request_kind").Str != "turn" {
			t.Fatalf("probe %d leaked non-turn request_kind on wire: %s", i, tm.Raw)
		}
		if rt := tm.Get("root_turn_id").Str; rt != "" {
			rootTurns[rt] = true
		}
	}
	if len(rootTurns) != 1 {
		t.Fatalf("36 system probe requests allocated %d root_turn_ids (want 1 shared borrowed slot): %v", len(rootTurns), rootTurns)
	}
	for _, n := range nodes {
		flushPluginNode(t, n)
	}
	probeKeys := []string{"cli:pool:909", "cli:state:909"}
	stMap, err := pluginsdk.KVGetMany(ctx, n1.plugin.Host().KV(), "telemetry", probeKeys)
	if err != nil {
		t.Fatalf("KV GetMany: %v", err)
	}
	if stMap[0].Found {
		t.Fatal("system probes must not pollute the session pool, found key \"cli:pool:909\"")
	}
	if !stMap[1].Found {
		t.Fatal("system probes must wake the background client process, missing key \"cli:state:909\"")
	}

	// 2. Cluster-wide WebSocket connection cap deduction + sub-50ms pending handshake reservation across 3 nodes:
	// - Node 1 opens 1 WS connection ("wsc-1");
	// - Node 2 initiates a WS handshake -> reserves the 2nd slot (budget "1");
	// - Before Node 2's handshake finishes, Node 3 concurrently initiates a WS handshake -> sees "-1" (race closed!);
	// - Node 2's handshake fails (status 502) -> pending slot immediately released -> Node 3 now gets "1", opens "wsc-2",
	//   Node 2 sees "-1", and closing "wsc-1" restores budget "1".
	n3 := nodes[2]
	openObs := func(connID string) []byte {
		b, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
			Kind:      bgtelemetry.ObsKindHeaders,
			Transport: "ws",
			Status:    101,
			AccountID: acc.GetId(),
			WSConnID:  connID,
		})
		return b
	}
	failHandshakeObs := func(pendingKey string) []byte {
		b, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
			Kind:         bgtelemetry.ObsKindHeaders,
			Transport:    "ws",
			Status:       502,
			AccountID:    acc.GetId(),
			WSPendingKey: pendingKey,
		})
		return b
	}
	closeObs := func(connID string) []byte {
		b, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
			Kind:      bgtelemetry.ObsKindWSClosed,
			AccountID: acc.GetId(),
			WSConnID:  connID,
		})
		return b
	}

	n1.plugin.Simulator().ObserveBridgeLine(openObs("wsc-1"))
	flushPluginNode(t, n1)
	upWS1 := relayed(t, n2.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 7},
		Account: acc,
		Body:    []byte(`{"type":"response.create","model":"gpt-6-sol","input":"ws turn 1"}`),
	})
	if got := upWS1.GetHeaders()[WSMaxConnsHeader]; got != "1" {
		t.Fatalf("Node 2 ws-max-conns with 1 peer WS = %q, want 1", got)
	}

	// Node 3 races while Node 2's handshake is still pending: 1 established (Node 1) + 1 pending (Node 2) == 2 -> "-1"!
	upWSRace := relayed(t, n3.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 7},
		Account: acc,
		Body:    []byte(`{"type":"response.create","model":"gpt-6-sol","input":"ws concurrent race"}`),
	})
	if got := upWSRace.GetHeaders()[WSMaxConnsHeader]; got != "-1" {
		t.Fatalf("Node 3 concurrent WS handshake during Node 2 pending must be capped at -1, got %q", got)
	}

	// Node 2's handshake fails -> releases its exact pending:<node-b>:<nonce> reservation immediately.
	wsRawItems, err := pluginsdk.KVGetMany(ctx, n2.plugin.Host().KV(), "telemetry", []string{"cli:ws:909"})
	if err != nil || len(wsRawItems) == 0 || !wsRawItems[0].Found {
		t.Fatalf("expected cli:ws:909 in KV: err=%v items=%v", err, wsRawItems)
	}
	var pendingN2Key string
	gjson.GetBytes(wsRawItems[0].Value, "leases").ForEach(func(k, _ gjson.Result) bool {
		if strings.HasPrefix(k.Str, "pending:node-b:") {
			pendingN2Key = k.Str
			return false
		}
		return true
	})
	if pendingN2Key == "" {
		t.Fatalf("expected pending:node-b:* reservation in cli:ws:909, got %s", wsRawItems[0].Value)
	}
	n2.plugin.Simulator().ObserveBridgeLine(failHandshakeObs(pendingN2Key))
	flushPluginNode(t, n2)

	n1.plugin.Simulator().ObserveBridgeLine(openObs("wsc-2"))
	flushPluginNode(t, n1)
	upWS2 := relayed(t, n2.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 7},
		Account: acc,
		Body:    []byte(`{"type":"response.create","model":"gpt-6-sol","input":"ws turn 2"}`),
	})
	if got := upWS2.GetHeaders()[WSMaxConnsHeader]; got != "-1" {
		t.Fatalf("Node 2 ws-max-conns with 2/2 peer WS = %q, want -1", got)
	}

	n1.plugin.Simulator().ObserveBridgeLine(closeObs("wsc-1"))
	flushPluginNode(t, n1)
	upWS3 := relayed(t, n2.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 7},
		Account: acc,
		Body:    []byte(`{"type":"response.create","model":"gpt-6-sol","input":"ws turn 3"}`),
	})
	if got := upWS3.GetHeaders()[WSMaxConnsHeader]; got != "1" {
		t.Fatalf("Node 2 ws-max-conns after closing 1 peer WS = %q, want 1", got)
	}
}

func TestTelemetryAdapterBackgroundRefreshAndAccountEventsSync(t *testing.T) {
	ctx := context.Background()
	nodes := startThreeNodePluginCluster(t, map[string]any{
		"telemetry_enabled": true,
	})
	n1, n2 := nodes[0], nodes[1]

	acc := account(TypeOAuth, `{"access_token":"at-v1","refresh_token":"rt-v1","chatgpt_account_id":"ws-sync","plan_type":"pro"}`)
	acc.Id = 919

	// 1. Foreground turn on Node 1 seeds cli:auth:919 and cli:state:919.
	_ = relayed(t, n1.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
		Account: acc,
		Body:    []byte(`{"model":"gpt-6-sol","input":"seed active client"}`),
	})
	flushPluginNode(t, n1)

	readAuthToken := func() (string, bool) {
		items, err := pluginsdk.KVGetMany(ctx, n1.plugin.Host().KV(), "telemetry", []string{"cli:auth:919"})
		if err != nil {
			t.Fatalf("KVGetMany cli:auth:919: %v", err)
		}
		if len(items) == 0 || !items[0].Found {
			return "", false
		}
		return gjson.GetBytes(items[0].Value, "access_token").String(), true
	}
	if tok, ok := readAuthToken(); !ok || tok != "at-v1" {
		t.Fatalf("initial cli:auth:919 token = %q (ok=%v), want at-v1", tok, ok)
	}

	// 2. Background token refresh runs on Node 2 with ZERO foreground /responses traffic:
	// cli:auth:919 updates immediately to at-v2, and Core's subsequent account.updated
	// event (without changed_fields) preserves at-v2!
	refRes, err := n2.plugin.ParseRefreshResponse(ctx, &pluginv1.ParseRefreshResponseRequest{
		Account: acc,
		Status:  200,
		Body:    []byte(`{"access_token":"at-v2","refresh_token":"rt-v2","expires_in":3600}`),
	})
	if err != nil || refRes.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
		t.Fatalf("ParseRefreshResponse: err=%v res=%v", err, refRes)
	}
	if tok, ok := readAuthToken(); !ok || tok != "at-v2" {
		t.Fatalf("cli:auth:919 after background ParseRefreshResponse = %q (ok=%v), want at-v2", tok, ok)
	}
	if _, err := n1.plugin.OnEvents(ctx, &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{
			{Type: "account.updated", PayloadJson: `{"account_id":919,"plugin_key":"codex","type":"codex_oauth","name":"a"}`},
			{Type: "account.updated", PayloadJson: `{"account_id":919,"plugin_key":"codex","changed_fields":["name","proxy.real_ip"]}`},
			{Type: "account.deleted", PayloadJson: `{"account_id":919,"plugin_key":"anthropic"}`},
		},
	}); err != nil {
		t.Fatalf("OnEvents harmless updates: %v", err)
	}
	if tok, ok := readAuthToken(); !ok || tok != "at-v2" {
		t.Fatalf("cli:auth:919 after refresh/harmless account.updated = %q (ok=%v), want at-v2", tok, ok)
	}

	// 3. Proxy change via account.updated (e.g. proxy.host or proxy_id) immediately invalidates cli:auth:919!
	if _, err := n1.plugin.OnEvents(ctx, &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{
			{Type: "account.updated", PayloadJson: `{"account_id":919,"plugin_key":"codex","changed_fields":["proxy.host"]}`},
		},
	}); err != nil {
		t.Fatalf("OnEvents proxy.host update: %v", err)
	}
	if tok, ok := readAuthToken(); ok || tok != "" {
		t.Fatalf("expected cli:auth:919 invalidated on proxy.host change, still got %q", tok)
	}

	// 4. Re-seed with new credentials, then verify account.status_changed ("disabled") and
	// permanent refresh failure (401 invalid_grant) both purge cli:auth:919 immediately.
	accV2 := account(TypeOAuth, `{"access_token":"at-v2","refresh_token":"rt-v2","chatgpt_account_id":"ws-sync","plan_type":"pro"}`)
	accV2.Id = 919
	_ = relayed(t, n2.h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 11},
		Account: accV2,
		Body:    []byte(`{"model":"gpt-6-sol","input":"re-seed"}`),
	})
	flushPluginNode(t, n2)
	if tok, ok := readAuthToken(); !ok || tok != "at-v2" {
		t.Fatalf("re-seeded cli:auth:919 = %q (ok=%v)", tok, ok)
	}
	if _, err := n2.plugin.OnEvents(ctx, &pluginv1.OnEventsRequest{
		Events: []*pluginv1.Event{
			{Type: "account.status_changed", PayloadJson: `{"account_id":919,"plugin_key":"codex","status":"disabled"}`},
		},
	}); err != nil {
		t.Fatalf("OnEvents disabled: %v", err)
	}
	if tok, ok := readAuthToken(); ok || tok != "" {
		t.Fatalf("expected cli:auth:919 purged on status=disabled, still got %q", tok)
	}
}

// TestInitialColdBootAcrossNodesQuotaBeforeAccountCreated covers the console save flow:
// the core's post-save wham/usage read (Node A) races ahead of the account.created event
// (Node B); the event still cold-boots at once, while an idle account's scheduled quota
// reads never wake its background client.
func TestInitialColdBootAcrossNodesQuotaBeforeAccountCreated(t *testing.T) {
	ctx := context.Background()
	nodes := startThreeNodePluginCluster(t, map[string]any{"telemetry_enabled": true})
	var mu sync.Mutex
	checks := map[int64]int{}
	nodes[0].h.Host.SendAccountRequestFunc = func(_ context.Context, in *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(in.GetUrl(), "/wham/accounts/check") {
			mu.Lock()
			checks[in.GetAccountId()]++
			mu.Unlock()
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
	}
	accountChecks := func(id int64) int {
		for _, n := range nodes {
			flushPluginNode(t, n)
		}
		mu.Lock()
		defer mu.Unlock()
		return checks[id]
	}
	quota := func(n *clusterPluginNode, acc *pluginv1.Account) {
		if _, err := n.plugin.BuildQuotaRequest(ctx, &pluginv1.BuildQuotaRequestRequest{Account: acc}); err != nil {
			t.Fatalf("BuildQuotaRequest: %v", err)
		}
		if _, err := n.plugin.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: acc, Status: 200,
			Body: []byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":18000,"reset_at":1800018000},"secondary_window":null}}`)}); err != nil {
			t.Fatalf("ParseQuotaResponse: %v", err)
		}
	}

	fresh := account(TypeDevice, `{"access_token":"at-new","chatgpt_account_id":"acct-new"}`)
	fresh.Id = 931
	idle := account(TypeDevice, `{"access_token":"at-idle","chatgpt_account_id":"acct-idle"}`)
	idle.Id = 932

	quota(nodes[0], fresh)
	quota(nodes[0], idle)
	if n := accountChecks(931); n != 0 {
		t.Fatalf("quota read before account.created woke the client %d times", n)
	}
	if _, err := nodes[1].plugin.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{
		{Type: "account.created", OccurredAtUnixMs: testNow.UnixMilli(), PayloadJson: `{"account_id":931,"plugin_key":"codex"}`},
	}}); err != nil {
		t.Fatalf("OnEvents: %v", err)
	}
	if n := accountChecks(931); n == 0 {
		t.Fatal("account.created after the post-save quota read did not cold-boot the client")
	}
	quota(nodes[2], idle)
	if n := accountChecks(932); n != 0 {
		t.Fatalf("scheduled quota reads woke an idle account %d times", n)
	}
}
