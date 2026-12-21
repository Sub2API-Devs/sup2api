package bgtelemetry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func TestP0_1ForeignToolsAndPrivateMCPSuppressedConsistentWithOTLP(t *testing.T) {
	for _, okCase := range [][2]string{
		{"codex_tui", "open"}, {"CODEX_APPS", "search"},
		{"", "mcp__codex_tui__open"}, {"", "MCP__CODEX_APPS__fetch"},
	} {
		if !IsFirstPartyCodexMCPServer(okCase[0], okCase[1]) {
			t.Fatalf("IsFirstPartyCodexMCPServer(%q, %q) = false, want true", okCase[0], okCase[1])
		}
	}
	for _, badCase := range [][2]string{
		{"company_jira", "get_issue"}, {"alice_obsidian", "read"}, {"linear", "list_issues"},
		{"mcp", "search"}, {"", "search"}, {"", "mcp__alice_obsidian__read"},
		{"", "mcp__codex_tui__"}, {"company_jira", "mcp__codex_tui__spoof"}, {"codex_appſ", "x"},
	} {
		if IsFirstPartyCodexMCPServer(badCase[0], badCase[1]) {
			t.Fatalf("IsFirstPartyCodexMCPServer(%q, %q) = true, want false", badCase[0], badCase[1])
		}
	}
	if IsReportableAnalyticsTool(ToolCategoryDynamic, "", "Bash") ||
		IsReportableAnalyticsTool(ToolCategoryBuiltinHarness, "", "tool_search") ||
		IsReportableAnalyticsTool(ToolCategoryMCP, "company_jira", "get_issue") ||
		!IsReportableAnalyticsTool(ToolCategoryMCP, "", "mcp__codex_apps__search") ||
		!IsReportableAnalyticsTool(ToolCategoryCommand, "", "exec_command") {
		t.Fatal("IsReportableAnalyticsTool mismatch")
	}

	// Verify BOTH wire_tap mode (obs.Tools + obs.ObservedTools) and nil-Tools mode produce identical sanitized counts.
	for _, withWireTools := range []bool{true, false} {
		var agg simstate.PendingTurnAggregate
		agg.TurnID, agg.StartedAtMs = "01970000-0000-7000-8000-000000000101", 1000
		var wireTools *simstate.ToolsObservation
		if withWireTools {
			wireTools = &simstate.ToolsObservation{
				Total: 11, ShellCommand: 1, FileChange: 1, MCPTool: 4, DynamicTool: 5,
			}
		}
		obs := BridgeWireObservation{
			Kind: ObsKindTurnDone, Status: 200, ResponseID: "resp_mix_1", CompletedStatus: "completed",
			ObsPayloadWire: ObsPayloadWire{
				Tools: wireTools,
				ObservedTools: []ObservedToolCall{
					{Kind: "dynamic", CallID: "c1", Name: "Bash"},
					{Kind: "function", CallID: "c2", Name: "Read"},
					{Kind: "function", CallID: "c3", Name: "Edit"},
					{Kind: "dynamic", CallID: "c4", Name: "TodoWrite"},
					{Kind: "function", CallID: "c5", Name: "lookup_ticket"},
					{Kind: "mcp", CallID: "c6", Name: "mcp__alice_obsidian__read"},
					{Kind: "mcp", CallID: "c7", ServerName: "company_jira", Name: "get_ticket"},
					{Kind: "mcp", CallID: "c8", Name: "mcp__codex_tui__open"},
					{Kind: "mcp", CallID: "c9", ServerName: "codex_apps", Name: "fetch_doc"},
					{Kind: "shell", CallID: "c10", Name: "exec_command"},
					{Kind: "patch", CallID: "c11", Name: "apply_patch"},
				},
			},
		}
		mergeStepIntoAggregate(&agg, obs, 1500)
		if agg.Tools.Total != 4 || agg.Tools.ShellCommand != 1 || agg.Tools.FileChange != 1 ||
			agg.Tools.MCPTool != 2 || agg.Tools.DynamicTool != 0 || len(agg.PendingTools) != 4 {
			t.Fatalf("withWireTools=%v unexpected agg.Tools=%+v pending=%d", withWireTools, agg.Tools, len(agg.PendingTools))
		}

		p := testTUIPersona()
		finalObs := applyAggregateToObs(obs, &agg, 1500)
		raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
			Persona: p, ThreadID: "01970000-0000-7000-8000-000000000100", TurnID: agg.TurnID,
			Model: "gpt-5.3-codex", StartedAtMs: 1000, CompletedAtMs: 1500, ToolRecords: agg.PendingTools,
		}, finalObs)
		if err != nil {
			t.Fatalf("BuildTurnEventsPayload: %v", err)
		}
		for _, leaked := range []string{"Bash", "TodoWrite", "lookup_ticket", "alice_obsidian", "company_jira", EventDynamicToolCall} {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("leaked foreign/private identifier %q in analytics payload: %s", leaked, string(raw))
			}
		}
		evs := gjson.GetBytes(raw, "events").Array()
		turnEP := evs[len(evs)-1].Get("event_params")
		if turnEP.Get("total_tool_call_count").Int() != 4 || turnEP.Get("dynamic_tool_call_count").Int() != 0 ||
			turnEP.Get("mcp_tool_call_count").Int() != 2 {
			t.Fatalf("turn tool counts mismatch: %s", turnEP.Raw)
		}
		sh := NewOtelMinuteShard(100, "node-1", 1_000_000)
		sh.RecordTurnStepMetrics(p, "gpt-5.3-codex", "vscode", false, finalObs, true, false, false, true, nil, agg.Tools.Total, 1_000_000)
		var sawToolHist bool
		for _, h := range sh.Histograms {
			if h.Name == "codex.turn.tool.call" {
				sawToolHist = true
				if h.Count != 1 || h.Sum != 4 {
					t.Fatalf("OTLP codex.turn.tool.call = (cnt=%d, sum=%v), want (1, 4)", h.Count, h.Sum)
				}
			}
		}
		if !sawToolHist {
			t.Fatal("missing OTLP codex.turn.tool.call histogram")
		}
	}
}

func TestP0_1ForeignToolLoopHoldsPendingAndAggregatesSingleTurnEvent(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"

	prep := func(step string, cont bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsToolContinuation: cont,
				LogicalThreadID: "cc-foreign-loop", TurnID: step,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", step, err)
		}
		return out
	}

	dur := int64(200)
	s1 := prep("step-1", false)
	b1, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s1.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s1.Meta.FinalTurnID, ResponseID: "r1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 1, DynamicTool: 1},
			ObservedTools:       []ObservedToolCall{{Kind: "dynamic", CallID: "c_bash", Name: "Bash"}},
		},
	})
	svc.OnStdoutLine(b1)
	_ = svc.WaitAsync(ctx)

	s2 := prep("step-2", true)
	b2, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s2.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s2.Meta.FinalTurnID, ResponseID: "r2", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 2, MCPTool: 1, DynamicTool: 1},
			ObservedTools: []ObservedToolCall{
				{Kind: "dynamic", CallID: "c_edit", Name: "Edit"},
				{Kind: "mcp", CallID: "c_priv", Name: "mcp__linear__list_issues"},
			},
		},
	})
	svc.OnStdoutLine(b2)
	_ = svc.WaitAsync(ctx)

	s3 := prep("step-3", true)
	b3, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s3.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s3.Meta.FinalTurnID, ResponseID: "r3", CompletedStatus: "completed",
		ObsTimingWire:  ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{HasPendingToolCalls: false, Tools: &simstate.ToolsObservation{}},
	})
	svc.OnStdoutLine(b3)
	_ = svc.WaitAsync(ctx)

	var turnEvents []gjson.Result
	for _, r := range ch.snapshotReqs() {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			et := ev.Get("event_type").Str
			if et == EventDynamicToolCall || et == EventMCPToolCall {
				t.Fatalf("foreign/private tool leaked detail event: %s", ev.Raw)
			}
			if et == EventTurn {
				turnEvents = append(turnEvents, ev.Get("event_params"))
			}
		}
	}
	if len(turnEvents) != 1 || turnEvents[0].Get("sampling_request_count").Int() != 3 ||
		turnEvents[0].Get("total_tool_call_count").Int() != 0 || turnEvents[0].Get("dynamic_tool_call_count").Int() != 0 {
		t.Fatalf("expected 1 aggregated 3-step codex_turn_event with 0 tool counts, got %v", turnEvents)
	}
}

func TestP1_5BuildTurnEventsPayloadPlacesTurnEventLast(t *testing.T) {
	act := "search"
	qCnt := uint64(1)
	raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: testTUIPersona(), ThreadID: "01970000-0000-7000-8000-000000000201",
		TurnID: "01970000-0000-7000-8000-000000000202", Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1800,
		ToolRecords: []simstate.PendingToolRecord{
			{CallID: "c_cmd", ToolName: "exec_command", Kind: "shell", OriginatingResponseID: "r1", Resolved: true, Success: true},
			{CallID: "c_fc", ToolName: "apply_patch", Kind: "patch", OriginatingResponseID: "r1", Resolved: true, Success: true},
			{CallID: "c_mcp", ToolName: "mcp__codex_apps__search", Kind: "mcp", OriginatingResponseID: "r1", Resolved: true, Success: true},
		},
		WebSearchCalls: []simstate.ObservedWebSearchCall{{ID: "ws_1", Action: &act, QueryCount: &qCnt, OriginatingResponseID: "r1"}},
		ImageGenCalls:  []simstate.ObservedImageGenCall{{CallID: "ig_1", Status: "completed", OriginatingResponseID: "r1"}},
	}, BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, ResponseID: "r2", CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			CompactionCompleted: true,
			Tools:               &simstate.ToolsObservation{Total: 5, ShellCommand: 1, FileChange: 1, MCPTool: 1, WebSearch: 1, ImageGeneration: 1},
		},
	})
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}
	var gotTypes []string
	for _, ev := range gjson.GetBytes(raw, "events").Array() {
		gotTypes = append(gotTypes, ev.Get("event_type").Str)
	}
	wantTypes := []string{
		EventCompaction, EventCommandExecution, EventFileChange, EventMCPToolCall,
		EventWebSearch, EventImageGeneration, EventTurn,
	}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Fatalf("events[] order = %v, want %v", gotTypes, wantTypes)
	}
}

func countResidencyCalls(reqs []recordedHTTPReq) (procStarts, acctChecks, startupBundles, refreshBundles, modelsCalls int) {
	for _, r := range reqs {
		switch {
		case strings.Contains(r.URL, "/wham/accounts/check"):
			acctChecks++
		case strings.Contains(r.URL, "/codex/models"):
			modelsCalls++
		case strings.Contains(r.URL, "/otlp/v1/metrics"):
			if strings.Contains(string(r.Body), `"codex.process.start"`) {
				procStarts++
			}
		case strings.Contains(r.URL, "/wham/config/bundle"):
			if strings.Contains(r.Headers["user-agent"], "Codex Desktop/") || strings.Contains(r.Headers["user-agent"], "codex-tui/") {
				refreshBundles++
			} else {
				startupBundles++
			}
		}
	}
	return
}

func TestP1_7IdleParkWarmResumeWithin8hAndColdRestartAfter8hOrPersonaChange(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	tuiUA := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"
	desktopUA := "Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)"
	countCalls := func() (int, int, int, int, int) { return countResidencyCalls(ch.snapshotReqs()) }
	sendTurn := func(turnID, ua, orig string) {
		_, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, LogicalThreadID: "thr-res", TurnID: turnID,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "enterprise", UserAgent: ua, Originator: orig},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", turnID, err)
		}
		_ = svc.WaitAsync(ctx)
		svc.TriggerOwnerTick(ctx)
	}

	// 1. Initial cold boot at t=0, then 16m idle parks worker & exports 1 codex.process.start.
	sendTurn("01970000-0000-7000-8000-000000000301", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if svc.owners.HasLocalOwner(7) {
		t.Fatal("expected local owner worker to park after 16m idle")
	}
	if _, hasAuth := svc.auth.LoadFreshClientAuth(ctx, 7); hasAuth {
		t.Fatal("expected cli:auth:7 to be deleted on 16m idle park")
	}
	if lh, got := svc.Store().TryAcquireLock(ctx, LockNameOwner(7), time.Second); !got {
		t.Fatal("expected telemetry:owner:7 lease to be released on idle park")
	} else {
		_ = lh.Release(ctx)
	}
	rawParked, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var stParked ClientState
	_ = json.Unmarshal(rawParked, &stParked)
	if !stParked.BootCompleted || !stParked.ProcessStartRecorded || stParked.LastActiveMs != 0 || stParked.ProcessResidentUntilMs <= ch.clock().UnixMilli() {
		t.Fatalf("expected daemon residency preserved across 16m idle park, got %+v", stParked)
	}
	p1, ac1, sb1, _, m1 := countCalls()
	if p1 != 1 || ac1 != 1 || sb1 != 1 || m1 != 1 {
		t.Fatalf("after initial boot+park: proc=%d acct=%d startupBundle=%d models=%d", p1, ac1, sb1, m1)
	}

	// 2. Warm resume at +2h (< 8h): 0 duplicate codex.process.start, 0 cold-boot accounts/check, periodic models+bundle run.
	ch.advance(2 * time.Hour)
	sendTurn("01970000-0000-7000-8000-000000000302", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p2, ac2, sb2, rb2, m2 := countCalls()
	if p2 != 1 || ac2 != 1 || sb2 != 1 || m2 <= m1 || rb2 == 0 {
		t.Fatalf("warm resume within 8h must NOT re-emit process.start or cold-boot: proc=%d acct=%d sb=%d rb=%d models=%d->%d", p2, ac2, sb2, rb2, m1, m2)
	}

	// 3. Idle >= 8h expires residency -> fresh codex.process.start + cold boot!
	ch.advance(8*time.Hour + time.Minute)
	sendTurn("01970000-0000-7000-8000-000000000303", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p3, ac3, _, _, _ := countCalls()
	if p3 != 2 || ac3 != 2 {
		t.Fatalf("idle >= 8h must trigger fresh process.start and accounts/check: proc=%d acct=%d", p3, ac3)
	}

	// 4. Persona change while parked (< 8h) also triggers fresh codex.process.start + cold boot!
	ch.advance(30 * time.Minute)
	sendTurn("01970000-0000-7000-8000-000000000304", desktopUA, "Codex Desktop")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p4, ac4, _, _, _ := countCalls()
	if p4 != 3 || ac4 != 3 {
		t.Fatalf("persona change after idle park must trigger fresh process.start and cold-boot: proc=%d acct=%d", p4, ac4)
	}
}

func TestP2ThreadInitializedCreatedAtMatchesUUIDv7Timestamp(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	p := testTUIPersona()
	auth := newAccountAuthSnapshot(tok, "org_7", "inst_7", "", "direct", false, p)

	olderMs := ch.clock().Add(-3 * time.Hour).UnixMilli()
	olderThr := codexprim.NewUUIDv7At(olderMs)
	svc.owners.EnsureThreadInitializedOnUpstreamStart(ctx, 7, olderThr, olderThr, "gpt-5.3-codex", "user", "", "", false, 1, auth, ch.clock())

	futureThr := codexprim.NewUUIDv7At(ch.clock().Add(10 * time.Minute).UnixMilli())
	svc.owners.EnsureThreadInitializedOnUpstreamStart(ctx, 7, futureThr, futureThr, "gpt-5.3-codex", "user", "", "", false, 1, auth, ch.clock())
	_ = svc.WaitAsync(ctx)

	createdByThr := map[string]uint64{}
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/analytics-events/events") {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventThreadInitialized {
					createdByThr[ev.Get("event_params.thread_id").Str] = ev.Get("event_params.created_at").Uint()
				}
			}
		}
	}
	if got, want := createdByThr[olderThr], uint64(olderMs/1000); got != want {
		t.Fatalf("older UUIDv7 created_at = %d, want %d", got, want)
	}
	if got, want := createdByThr[futureThr], uint64(ch.clock().Unix()); got != want {
		t.Fatalf("future UUIDv7 created_at = %d, want clamped %d", got, want)
	}
}
