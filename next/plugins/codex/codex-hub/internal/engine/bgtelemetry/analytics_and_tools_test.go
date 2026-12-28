package bgtelemetry

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
)

func testTUIPersona() persona.Persona {
	return persona.ResolvePersona("codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)", "codex-tui", "0.179.0")
}

func TestP1_1ResponseIncompleteAnalyticsTurnStatusAndOTLP(t *testing.T) {
	p := testTUIPersona()
	cases := []struct {
		name             string
		incompleteReason string
		wantStatus       string
		wantErrKind      string
		wantTurnErr      string
	}{
		{
			name:             "incomplete_interrupted",
			incompleteReason: "interrupted",
			wantStatus:       "interrupted",
		},
		{
			name:             "incomplete_content_filter",
			incompleteReason: "content_filter",
			wantStatus:       "failed",
			wantErrKind:      "content_filter",
			wantTurnErr:      `"other"`,
		},
		{
			name:             "incomplete_max_output_tokens",
			incompleteReason: "max_output_tokens",
			wantStatus:       "failed",
			wantErrKind:      "response_incomplete",
			wantTurnErr:      `"other"`,
		},
		{
			name:             "incomplete_empty_reason",
			incompleteReason: "",
			wantStatus:       "failed",
			wantErrKind:      "response_incomplete",
			wantTurnErr:      `"other"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dur := int64(500)
			obs := BridgeWireObservation{
				Kind:             ObsKindTurnDone,
				Transport:        "http",
				Status:           200,
				CompletedStatus:  "incomplete",
				IncompleteReason: tc.incompleteReason,
				ObsTimingWire:    ObsTimingWire{DurationMs: &dur},
			}
			raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
				Persona: p, ThreadID: "01970000-0000-7000-8000-000000000001",
				TurnID: "01970000-0000-7000-8000-000000000002", Model: "gpt-5.3-codex",
				StartedAtMs: 1000, CompletedAtMs: 1500,
			}, obs)
			if err != nil {
				t.Fatalf("BuildTurnEventsPayload: %v", err)
			}
			ep := gjson.GetBytes(raw, "events.0.event_params")
			if got := ep.Get("status").Str; got != tc.wantStatus {
				t.Fatalf("status = %q, want %q", got, tc.wantStatus)
			}
			if ep.Get("codex_error_http_status_code").Type != gjson.Null {
				t.Fatalf("expected codex_error_http_status_code = null, got %s", ep.Get("codex_error_http_status_code").Raw)
			}
			if tc.wantErrKind == "" {
				if ep.Get("codex_error_kind").Type != gjson.Null || ep.Get("turn_error").Type != gjson.Null {
					t.Fatalf("expected null error fields on interrupted, got kind=%s err=%s",
						ep.Get("codex_error_kind").Raw, ep.Get("turn_error").Raw)
				}
			} else {
				if got := ep.Get("codex_error_kind").Str; got != tc.wantErrKind {
					t.Fatalf("codex_error_kind = %q, want %q", got, tc.wantErrKind)
				}
				if got := ep.Get("turn_error").Raw; got != tc.wantTurnErr {
					t.Fatalf("turn_error = %s, want %s", got, tc.wantTurnErr)
				}
			}

			// Verify OTLP codex.sse_event keeps success="true" for response.incomplete.
			sh := NewOtelMinuteShard(100, "node-1", 1_000_000)
			sh.RecordTurnMetricsForSession(p, "gpt-5.3-codex", "", false, obs, nil, reportableObsToolTotal(obs), 1_000_000)
			foundIncompleteTrue := false
			for _, c := range sh.Counters {
				if c.Name == "codex.sse_event" && c.Tags["kind"] == "response.incomplete" && c.Tags["success"] == "true" {
					foundIncompleteTrue = true
				}
			}
			if !foundIncompleteTrue {
				t.Fatalf("expected OTLP codex.sse_event kind=response.incomplete success=true, got %+v", sh.Counters)
			}
		})
	}
}

func TestP1_2ResolveAnalyticsTurnStatusOfficialTriples(t *testing.T) {
	p := testTUIPersona()
	cases := []struct {
		name           string
		status         int
		errCode        string
		wantKind       string
		wantTurnErrRaw string
		wantHTTPStatus *int
	}{
		{"http_400", 400, "invalid_request_error", "invalid_request", `"other"`, nil},
		{"http_401", 401, "", "unexpected_status", `{"httpConnectionFailed":{"httpStatusCode":401}}`, intPtr(401)},
		{"http_403", 403, "", "unexpected_status", `{"httpConnectionFailed":{"httpStatusCode":403}}`, intPtr(403)},
		{"http_429_quota", 429, "usage_limit_reached", "usage_limit_reached", `"usageLimitExceeded"`, nil},
		{"http_429_insufficient_quota", 429, "insufficient_quota", "usage_limit_reached", `"usageLimitExceeded"`, nil},
		{"http_429_retry_limit", 429, "rate_limit_exceeded", "retry_limit", `{"responseTooManyFailedAttempts":{"httpStatusCode":429}}`, intPtr(429)},
		{"http_500", 500, "", "internal_server_error", `"internalServerError"`, nil},
		{"http_529", 529, "", "server_overloaded", `"serverOverloaded"`, nil},
		{"sse_overloaded", 200, "server_is_overloaded", "server_overloaded", `"serverOverloaded"`, nil},
		{"http_502", 502, "", "unexpected_status", `{"httpConnectionFailed":{"httpStatusCode":502}}`, intPtr(502)},
		{"http_503", 503, "", "unexpected_status", `{"httpConnectionFailed":{"httpStatusCode":503}}`, intPtr(503)},
		{"http_504", 504, "", "unexpected_status", `{"httpConnectionFailed":{"httpStatusCode":504}}`, intPtr(504)},
		{"transport_0", 0, "", "retry_limit", `"httpConnectionFailed"`, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
				Persona: p, ThreadID: "01970000-0000-7000-8000-000000000001",
				TurnID: "01970000-0000-7000-8000-000000000002", Model: "gpt-5.3-codex",
				StartedAtMs: 1000, CompletedAtMs: 1200,
			}, BridgeWireObservation{
				Kind: ObsKindTurnDone, Status: tc.status, ErrorCode: tc.errCode, CompletedStatus: "failed",
			})
			if err != nil {
				t.Fatalf("BuildTurnEventsPayload: %v", err)
			}
			if strings.Contains(string(raw), `"unauthorized"`) {
				t.Fatalf("fake codex_error_kind \"unauthorized\" must never be emitted: %s", string(raw))
			}
			ep := gjson.GetBytes(raw, "events.0.event_params")
			if ep.Get("status").Str != "failed" {
				t.Fatalf("status = %q, want failed", ep.Get("status").Str)
			}
			if got := ep.Get("codex_error_kind").Str; got != tc.wantKind {
				t.Fatalf("codex_error_kind = %q, want %q", got, tc.wantKind)
			}
			if got := ep.Get("turn_error").Raw; got != tc.wantTurnErrRaw {
				t.Fatalf("turn_error = %s, want %s", got, tc.wantTurnErrRaw)
			}
			httpField := ep.Get("codex_error_http_status_code")
			if tc.wantHTTPStatus == nil {
				if httpField.Type != gjson.Null {
					t.Fatalf("codex_error_http_status_code = %s, want null", httpField.Raw)
				}
			} else if int(httpField.Int()) != *tc.wantHTTPStatus {
				t.Fatalf("codex_error_http_status_code = %s, want %d", httpField.Raw, *tc.wantHTTPStatus)
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func TestP1_3WebSearchAndImageGenerationCausalAttributionAndToolEventTypeGuard(t *testing.T) {
	p := testTUIPersona()
	dur1, dur2 := int64(300), int64(400)
	actSearch := "search"
	qCnt := uint64(2)

	var agg simstate.PendingTurnAggregate
	agg.TurnID = "01970000-0000-7000-8000-000000000099"
	agg.StartedAtMs = 1000

	// Step 1 emits function tool + web_search_call + image_generation_call under resp_1.
	mergeStepIntoAggregate(&agg, BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, ResponseID: "resp_1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur1},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "shell", CallID: "call_sh1", Name: "exec_command"}},
			WebSearchCalls:      []simstate.ObservedWebSearchCall{{ID: "ws_call_1", Action: &actSearch, QueryCount: &qCnt}},
			ImageGenCalls:       []simstate.ObservedImageGenCall{{CallID: "ig_call_1", Status: "completed", RevisedPromptPresent: true}},
		},
	}, 1300)

	// Client supplies tool output before Step 2.
	simstate.ApplyObservedToolOutputs(&agg, []simstate.ObservedToolOutput{{CallID: "call_sh1", Success: true}}, 1350)

	// Step 2 completes the turn under resp_2; also test a synthetic tool record WITHOUT OriginatingResponseID!
	obsStep2 := BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, ResponseID: "resp_2",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur2},
	}
	mergeStepIntoAggregate(&agg, obsStep2, 1750)
	agg.PendingTools = append(agg.PendingTools, simstate.PendingToolRecord{
		CallID: "call_local_no_orig", ToolName: "update_plan", Kind: "control",
		OriginatingResponseID: "", Resolved: true, Success: true,
	})
	agg.ImageGenCalls = append(agg.ImageGenCalls, simstate.ObservedImageGenCall{
		CallID: "ig_no_orig", Status: "completed", OriginatingResponseID: "",
	})

	// Deliberately omit RootTurnID to also verify [P2-1] fallback to TurnID!
	raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: p, ThreadID: "01970000-0000-7000-8000-000000000011",
		TurnID: agg.TurnID, RootTurnID: "", Model: "gpt-5.3-codex",
		StartedAtMs: agg.StartedAtMs, CompletedAtMs: 1750,
		SamplingRequestCount: agg.SamplingRequestCount,
		ToolRecords:          agg.PendingTools, WebSearchCalls: agg.WebSearchCalls, ImageGenCalls: agg.ImageGenCalls,
	}, applyAggregateToObs(obsStep2, &agg, 1750))
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}

	eventsArr := gjson.GetBytes(raw, "events").Array()
	if len(eventsArr) == 0 || eventsArr[len(eventsArr)-1].Get("event_type").Str != EventTurn {
		t.Fatalf("[P1-5] expected codex_turn_event to be last in events[], got %s", string(raw))
	}
	byItem := make(map[string]gjson.Result)
	for _, ev := range eventsArr {
		ep := ev.Get("event_params")
		if ev.Get("event_type").Str == EventTurn {
			if got := ep.Get("root_turn_id").Str; got != agg.TurnID {
				t.Fatalf("[P2-1] root_turn_id = %q, want fallback %q", got, agg.TurnID)
			}
			continue
		}
		byItem[ep.Get("item_id").Str] = ev
	}

	for _, id := range []string{"call_sh1", "ws_call_1", "ig_call_1"} {
		ev, ok := byItem[id]
		if !ok {
			t.Fatalf("missing emitted detail event for item_id %q in %s", id, string(raw))
		}
		ep := ev.Get("event_params")
		if ep.Get("turn_trigger").Str != "user" || ep.Get("root_turn_id").Str != agg.TurnID {
			t.Fatalf("%s missing turn_trigger or root_turn_id: %s", id, ep.Raw)
		}
		if ep.Get("originating_response_id").Str != "resp_1" || ep.Get("subsequent_response_id").Str != "resp_2" {
			t.Fatalf("%s causal links = (%q -> %q), want (resp_1 -> resp_2)",
				id, ep.Get("originating_response_id").Str, ep.Get("subsequent_response_id").Str)
		}
		if ep.Get("tool_event_type").Str != "model_tool_call" {
			t.Fatalf("%s tool_event_type = %s, want model_tool_call", id, ep.Get("tool_event_type").Raw)
		}
	}
	if byItem["ig_call_1"].Get("event_type").Str != EventImageGeneration || !byItem["ig_call_1"].Get("event_params.revised_prompt_present").Bool() {
		t.Fatalf("expected codex_image_generation_event with revised_prompt_present=true: %s", byItem["ig_call_1"].Raw)
	}

	// Verify ToolEventType is null when OriginatingResponseID == ""!
	for _, id := range []string{"call_local_no_orig", "ig_no_orig"} {
		ep := byItem[id].Get("event_params")
		if ep.Get("originating_response_id").Type != gjson.Null || ep.Get("tool_event_type").Type != gjson.Null {
			t.Fatalf("%s without originating_response_id must have tool_event_type=null, got %s", id, ep.Raw)
		}
	}
}

func TestP1_5AndP2_2UnifiedToolClassifierCollabCountsAndOTLP(t *testing.T) {
	// 1. Exact 9 official collab tools; stop_agent is NOT an official collab tool!
	official9 := []string{
		"spawn_agent", "send_input", "resume_agent", "wait_agent", "close_agent",
		"send_message", "followup_task", "interrupt_agent", "list_agents",
	}
	for _, name := range official9 {
		if cat, canon := ClassifyObservedTool("function", "", name); cat != ToolCategoryCollab || canon != name {
			t.Fatalf("ClassifyObservedTool(%q) = (%q, %q), want (collab, %q)", name, cat, canon, name)
		}
	}
	if cat, _ := ClassifyObservedTool("function", "", "stop_agent"); cat != ToolCategoryBuiltinHarness {
		t.Fatalf("stop_agent must classify as builtin_harness (neither collab nor dynamic), got %q", cat)
	}
	if cat, _ := ClassifyObservedTool("collab", "multi_agent_v1", "stop_agent"); cat != ToolCategoryBuiltinHarness {
		t.Fatalf("multi_agent_v1.stop_agent must classify as builtin_harness, got %q", cat)
	}
	for _, nonControlHarness := range []string{"request_permissions", "tool_suggest"} {
		if cat, _ := ClassifyObservedTool("function", "", nonControlHarness); cat != ToolCategoryBuiltinHarness {
			t.Fatalf("%s must classify as builtin_harness (NOT control or dynamic), got %q", nonControlHarness, cat)
		}
	}
	messageBoardTools := []string{
		"get_channels", "subscribed_channels", "create_channel", "upsert_channel", "append",
		"list_threads", "search_posts", "read_thread", "read_post", "subscribe",
		"unsubscribe", "post", "get_channel_names", "read_board", "list_channels",
	}
	for _, mb := range messageBoardTools {
		for _, ns := range []string{"", "functions", "message_board", "agent_message_board", "multi_agent_v1"} {
			if cat, _ := ClassifyObservedTool("function", ns, mb); cat != ToolCategoryBuiltinHarness {
				t.Fatalf("MessageBoardTool (%q, %q) = %q, want builtin_harness", ns, mb, cat)
			}
		}
	}
	for _, harnessTool := range []string{"skills.list", "memories.add_ad_hoc_note", "multi_env_copy_file", "guardian_board.read_post", "permissions.request_permissions", "mcp_utils.read_mcp_resource"} {
		if cat, _ := ClassifyObservedTool("function", "", harnessTool); cat != ToolCategoryBuiltinHarness {
			t.Fatalf("ClassifyObservedTool(%q) = %q, want builtin_harness", harnessTool, cat)
		}
	}

	// [P2] #4: kind == "dynamic" fast path & exact (namespace, tool_name) allowlists (no whole-namespace wildcards!).
	for _, dyn := range []struct {
		kind, ns, name string
	}{
		{"dynamic", "custom_ns", "sleep"},
		{"dynamic", "custom_ns", "post"},
		{"dynamic", "custom_ns", "spawn_agent"},
		{"function", "notes", "unknown_custom"},
		{"function", "history", "unknown_custom"},
		{"function", "goals", "unknown_custom"},
		{"function", "clock", "unknown_custom"},
		{"function", "skills", "unknown_custom"},
		{"function", "memories", "unknown_custom"},
		{"function", "guardian_board", "post"},
		{"function", "custom_ns", "sleep"},
		{"function", "custom_ns", "post"},
		{"function", "custom_ns", "spawn_agent"},
	} {
		if cat, _ := ClassifyObservedTool(dyn.kind, dyn.ns, dyn.name); cat != ToolCategoryDynamic {
			t.Fatalf("[P2 #4] ClassifyObservedTool(%q, %q, %q) = %q, want dynamic", dyn.kind, dyn.ns, dyn.name, cat)
		}
	}
	if cat, canon := ClassifyObservedTool("function", "notes", "read_file"); cat != ToolCategoryControl || canon != "notes.read_file" {
		t.Fatalf("expected notes.read_file control tool, got (%q, %q)", cat, canon)
	}

	// 2. Builtin harness and control tools increment Total ONLY (0 DynamicTool), and collab list_agents vs target-bearing counts are consistent!
	var agg simstate.PendingTurnAggregate
	agg.TurnID = "01970000-0000-7000-8000-000000000055"
	agg.StartedAtMs = 1000
	twoTargets := uint32(2)
	mergeStepIntoAggregate(&agg, BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, ResponseID: "resp_c1", CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			ObservedTools: []ObservedToolCall{
				{Kind: "function", CallID: "c_list", Name: "list_agents"},
				{Kind: "function", CallID: "c_spawn", Name: "spawn_agent", ReceiverThreadCount: &twoTargets},
				{Kind: "function", CallID: "c_wait", Name: "wait_agent"},
				{Kind: "function", CallID: "c_close", Name: "close_agent"},
				{Kind: "function", CallID: "c_harness", Name: "multi_env_copy_file"},
				{Kind: "function", CallID: "c_skills", Namespace: "skills", Name: "installations"},
				{Kind: "function", CallID: "c_ctrl", Name: "update_plan"},
			},
		},
	}, 1400)
	if agg.Tools.DynamicTool != 0 || agg.Tools.SubagentTool != 4 || agg.Tools.Total != 7 {
		t.Fatalf("unexpected tool counts: %+v (want Total=7, SubagentTool=4, DynamicTool=0)", agg.Tools)
	}

	p := testTUIPersona()
	raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: p, ThreadID: "01970000-0000-7000-8000-000000000010",
		TurnID: agg.TurnID, Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1400, ToolRecords: agg.PendingTools,
	}, applyAggregateToObs(BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed"}, &agg, 1400))
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}

	collabByItem := map[string]gjson.Result{}
	for _, ev := range gjson.GetBytes(raw, "events").Array() {
		if ev.Get("event_type").Str == EventDynamicToolCall {
			t.Fatalf("builtin_harness tools must never emit codex_dynamic_tool_call_event: %s", ev.Raw)
		}
		if ev.Get("event_type").Str == EventCollabAgentToolCall {
			collabByItem[ev.Get("event_params.item_id").Str] = ev.Get("event_params")
		}
	}
	listEP := collabByItem["c_list"]
	if listEP.Get("receiver_thread_count").Int() != 0 || len(listEP.Get("receiver_thread_ids").Array()) != 0 ||
		listEP.Get("agent_state_count").Int() != 0 || listEP.Get("completed_agent_count").Int() != 0 || listEP.Get("failed_agent_count").Int() != 0 {
		t.Fatalf("[P1-5] list_agents must have 0 counts, got %s", listEP.Raw)
	}
	spawnEP := collabByItem["c_spawn"]
	if spawnEP.Get("receiver_thread_count").Int() != 2 || len(spawnEP.Get("receiver_thread_ids").Array()) != 2 ||
		spawnEP.Get("agent_state_count").Int() != 2 || spawnEP.Get("completed_agent_count").Int() != 2 {
		t.Fatalf("[P1-5] spawn_agent counts inconsistent: %s", spawnEP.Raw)
	}

	// 3. Verify parent-side collab OTLP metrics & FailedCounts stream metrics ([P1-4]).
	sh := NewOtelMinuteShard(100, "node-1", 1_000_000)
	sh.RecordCollabToolMetrics(p, "gpt-5.3-codex", "vscode", "v2", false, agg.PendingTools, 1_000_000)
	sh.RecordStreamEvents(SessionMetricTags(p, "gpt-5.3-codex"), false, &StreamEventsObservation{
		Counts:       map[string]uint64{"response.output_text.delta": 5},
		FailedCounts: map[string]uint64{"response.failed": 1},
	}, "", "", 1_000_000)

	seenMetrics := map[string]bool{}
	for _, c := range sh.Counters {
		seenMetrics[c.Name+"|"+c.Tags["success"]] = true
		seenMetrics[c.Name] = true
	}
	for _, h := range sh.Histograms {
		seenMetrics[h.Name] = true
	}
	for _, want := range []string{
		"codex.multi_agent.spawn", "codex.multi_agent.stop_accepted",
		"codex.multi_agent.wait.duration_ms", "codex.multi_agent.result_delivery",
		"codex.sse_event|true", "codex.sse_event|false",
	} {
		if !seenMetrics[want] {
			t.Fatalf("missing expected OTLP metric %q in shard (seen=%v)", want, seenMetrics)
		}
	}
}
