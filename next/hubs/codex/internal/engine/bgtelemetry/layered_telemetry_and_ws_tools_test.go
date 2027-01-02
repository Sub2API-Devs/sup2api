package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestLayeredAccountTelemetryKeepsMandatoryHandshakesAndPersistsCutoff(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{
		Host:                 ch.baseHost,
		Clock:                ch.clock,
		NodeID:               "node-layered",
		OTLPInterval:         30 * time.Second,
		ModelsInterval:       5 * time.Minute,
		ConfigBundleInterval: 5 * time.Minute,
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	tok := makeJWT(1700001000, 1900001000)
	mkAuth := func(org string, inst string) TurnAuthInput {
		return TurnAuthInput{
			AccountType:      "codex",
			AccessToken:      tok,
			ChatGPTAccountID: org,
			InstallationID:   inst,
			PlanType:         "business", // Managed-config plan so wham/config/bundle is also exercised!
			UserAgent:        "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			Originator:       "Codex Desktop",
		}
	}

	// Fresh Service defaults global optional reporting to OFF (false) before any configuration.
	if svc.IsAnalyticsReportingEnabled() || svc.IsAccountReportingEnabled(7) {
		t.Fatalf("expected fresh Service global optional reporting to default to false: global=%v acct7=%v",
			svc.IsAnalyticsReportingEnabled(), svc.IsAccountReportingEnabled(7))
	}

	// Transition global optional reporting ON -> OFF (persisting KeyAnalyticsInheritCutoff); Account 7 = inherit (effective OFF), Account 8 = on (effective ON).
	svc.SetAnalyticsReporting(true)
	svc.SetAnalyticsReporting(false)
	svc.SetAccountTelemetryMode(8, "on")
	if svc.IsAccountReportingEnabled(7) || !svc.IsAccountReportingEnabled(8) {
		t.Fatalf("effective reporting mismatch: acct7=%v acct8=%v", svc.IsAccountReportingEnabled(7), svc.IsAccountReportingEnabled(8))
	}

	thr7 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turn7 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 5)
	prep7, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: thr7, RawClientThreadUUID: thr7,
			TurnID: turn7, RootTurnID: turn7, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-6.3-astra"},
		},
		TurnAuthInput:        mkAuth("org_7", "11111111-1111-4111-8111-111111111111"),
		AccountTelemetryMode: "inherit",
	})
	if err != nil {
		t.Fatalf("PrepareRequest acct 7: %v", err)
	}
	svc.TriggerOwnerTick(ctx)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync acct 7 boot: %v", err)
	}

	// Complete a multi-step tool call turn on Account 7 (effective OFF): MUST leave zero PendingTurn
	// and emit ZERO analytics-events or OTLP metrics, while mandatory boot handshakes + periodic /v1/initialize RUN!
	dur := int64(40)
	obs7, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       7,
		Status:          200,
		ThreadID:        prep7.PoolDecision.ThreadID,
		LogicalThreadID: thr7,
		TurnID:          prep7.PoolDecision.TurnID,
		ResponseID:      "resp_7_step1",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "command", CallID: "call_7", Name: "exec_command"}},
			Usage:               &simstate.UsageObservation{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
		},
	})
	svc.OnStdoutLine(obs7)
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("Flush acct 7: %v", err)
	}

	// Advance past StatsigRefreshInterval (10m ± jitter) + OTLPInterval (< 15m idle timeout)
	// to verify periodic /v1/initialize runs while OTLP stays completely silent!
	ch.advance(12 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync acct 7 periodic: %v", err)
	}

	var sawCheck7, sawBundle7, sawModels7, sawBootstrap7, sawInit7, sawSettings7 bool
	for _, r := range ch.snapshotReqs() {
		if r.AccountID != 7 {
			continue
		}
		switch {
		case strings.Contains(r.URL, "/wham/accounts/check"):
			sawCheck7 = true
		case strings.Contains(r.URL, "/wham/config/bundle"):
			sawBundle7 = true
		case strings.Contains(r.URL, "/codex/models"):
			sawModels7 = true
		case strings.Contains(r.URL, "/statsig/bootstrap"):
			sawBootstrap7 = true
		case strings.Contains(r.URL, "/v1/initialize"):
			sawInit7 = true
		case strings.Contains(r.URL, "/wham/settings/user"):
			sawSettings7 = true
		case strings.Contains(r.URL, "/analytics-events/events"), strings.Contains(r.URL, "/otlp/v1/metrics"):
			t.Fatalf("Account 7 (effective telemetry OFF) leaked optional telemetry to %s: %s", r.URL, string(r.Body))
		}
	}
	if !sawCheck7 || !sawBundle7 || !sawModels7 || !sawBootstrap7 || !sawInit7 || !sawSettings7 {
		t.Fatalf("Account 7 mandatory lifecycle handshakes stopped when optional reporting was OFF! check=%v bundle=%v models=%v bootstrap=%v init=%v settings=%v",
			sawCheck7, sawBundle7, sawModels7, sawBootstrap7, sawInit7, sawSettings7)
	}
	if rawMeta7, found7, _ := ch.baseHost.KV().Get(ctx, simstate.Namespace, simstate.KeyThreadMeta(7, thr7)); found7 {
		var meta7 simstate.ThreadMeta
		_ = json.Unmarshal(rawMeta7, &meta7)
		if meta7.PendingTurn != nil {
			t.Fatalf("Account 7 (effective OFF) must not stash PendingTurn, got %+v", meta7.PendingTurn)
		}
	}

	// Account 8 (telemetry_mode="on" overriding global false): emits analytics & OTLP, then turning it "off"
	// persists KeyAccountTelemetryCutoff to Valkey and suppresses pre-cutoff shards across process rebuild!
	thr8 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turn8 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 5)
	prep8, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 8, LogicalThreadID: thr8, RawClientThreadUUID: thr8,
			TurnID: turn8, RootTurnID: turn8, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-6.3-astra"},
		},
		TurnAuthInput:        mkAuth("org_7", "22222222-2222-4222-8222-222222222222"),
		AccountTelemetryMode: "on",
	})
	if err != nil {
		t.Fatalf("PrepareRequest acct 8: %v", err)
	}
	obs8, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       8,
		Status:          200,
		ThreadID:        prep8.PoolDecision.ThreadID,
		LogicalThreadID: thr8,
		TurnID:          prep8.PoolDecision.TurnID,
		ResponseID:      "resp_8_pre_off",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 50, OutputTokens: 10, TotalTokens: 60},
		},
	})
	svc.OnStdoutLine(obs8)
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("Flush acct 8 pre-off: %v", err)
	}

	// Switch Account 8 to "off" BEFORE owner OTLP harvest -> persists per-account cutoff in Valkey.
	ch.advance(20 * time.Millisecond)
	svc.SetAccountTelemetryMode(8, "off")
	if _, foundCut, _ := ch.baseHost.KV().Get(ctx, simstate.Namespace, KeyAccountTelemetryCutoff(8)); !foundCut {
		t.Fatal("expected KeyAccountTelemetryCutoff(8) persisted in Valkey")
	}
	if _, foundInhCut, _ := ch.baseHost.KV().Get(ctx, simstate.Namespace, KeyAnalyticsInheritCutoff); !foundInhCut {
		t.Fatal("expected KeyAnalyticsInheritCutoff persisted in Valkey")
	}

	// Rebuild a brand-new Service from the same Valkey host, re-enable Account 8, and harvest:
	// pre-cutoff shard from Account 8 MUST be purged without emitting /otlp/v1/metrics!
	_ = svc.Shutdown(ctx)
	ch.advance(2 * time.Minute)
	svc2 := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-layered"})
	defer func() { _ = svc2.Shutdown(context.Background()) }()
	svc2.SetAccountTelemetryMode(8, "on")

	ch.mu.Lock()
	ch.reqs = nil
	ch.mu.Unlock()

	p8 := resolveTelemetryPersona("Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)", "Codex Desktop", "0.180.0", false)
	svc2.owners.harvestAndExportShards(ctx, 8, p8, nil, ch.clock(), true)
	for _, r := range ch.snapshotReqs() {
		if r.AccountID == 8 && strings.Contains(r.URL, "/otlp/v1/metrics") {
			t.Fatalf("rebuilt service exported pre-cutoff Account 8 OTLP shard: %s", string(r.Body))
		}
	}

	// Verify startup hydration InitAccountTelemetryMode("on") across restart when global is false
	// does NOT stamp a spurious restart cutoff over pre-restart unharvested OTLP shards of an already-"on" account!
	ch.advance(2 * time.Minute)
	thr9 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turn9 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 5)
	svc2.InitAccountTelemetryMode(9, "on")
	prep9, err := svc2.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 9, LogicalThreadID: thr9, RawClientThreadUUID: thr9,
			TurnID: turn9, RootTurnID: turn9, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-6.3-astra"},
		},
		TurnAuthInput:        mkAuth("org_9", "99999999-9999-4999-8999-999999999999"),
		AccountTelemetryMode: "on",
	})
	if err != nil {
		t.Fatalf("PrepareRequest acct 9: %v", err)
	}
	obs9, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       9,
		Status:          200,
		ThreadID:        prep9.PoolDecision.ThreadID,
		LogicalThreadID: thr9,
		TurnID:          prep9.PoolDecision.TurnID,
		ResponseID:      "resp_9_pre_restart",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire:  ObsPayloadWire{Usage: &simstate.UsageObservation{InputTokens: 30, OutputTokens: 10, TotalTokens: 40}},
	})
	svc2.OnStdoutLine(obs9)
	if err := svc2.Flush(ctx); err != nil {
		t.Fatalf("Flush acct 9 pre-restart: %v", err)
	}
	_ = svc2.Shutdown(ctx)

	ch.advance(30 * time.Second)
	svc3 := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-layered"})
	defer func() { _ = svc3.Shutdown(context.Background()) }()
	svc3.InitAccountTelemetryMode(9, "on")
	svc3.SetAnalyticsReporting(false)

	ch.mu.Lock()
	ch.reqs = nil
	ch.mu.Unlock()
	svc3.owners.harvestAndExportShards(ctx, 9, p8, nil, ch.clock(), true)
	sawOTLP9 := false
	for _, r := range ch.snapshotReqs() {
		if r.AccountID == 9 && strings.Contains(r.URL, "/otlp/v1/metrics") {
			sawOTLP9 = true
		}
	}
	if !sawOTLP9 {
		t.Fatal("InitAccountTelemetryMode(on) across restart with global=false dropped pre-restart OTLP shard!")
	}
}

func TestControlToolLowercaseAndWSContinuationInheritsPersistentToolsRegistered(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-ws-tools"})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	// 1. Control tool mixed-case name is normalized to lowercase in codex_control_tool_call_event.
	p := resolveTelemetryPersona("Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)", "Codex Desktop", "0.180.0", false)
	dur := int64(25)
	payload, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona:       p,
		ThreadID:      "019c0000-0000-7000-8000-000000000001",
		SessionID:     "019c0000-0000-7000-8000-000000000001",
		TurnID:        "019c0000-0000-7000-8000-000000000002",
		RootTurnID:    "019c0000-0000-7000-8000-000000000002",
		Model:         "gpt-6.3-astra",
		ThreadSource:  "user",
		RequestKind:   "turn",
		StartedAtMs:   1700000000000,
		CompletedAtMs: 1700000000025,
		ToolRecords: []simstate.PendingToolRecord{{
			CallID:                "call_ctrl_1",
			ToolName:              "Update_Plan",
			Kind:                  "control",
			OriginatingResponseID: "resp_1",
			StartedAtMs:           1700000000005,
			CompletedAtMs:         1700000000020,
			Resolved:              true,
			Success:               true,
		}},
	}, BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
	})
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}
	foundControl := false
	for _, ev := range gjson.GetBytes(payload, "events").Array() {
		if ev.Get("event_type").Str == EventControlToolCall {
			foundControl = true
			if got := ev.Get("event_params.tool_name").Str; got != "update_plan" {
				t.Fatalf("control tool_name = %q, want lowercase \"update_plan\"", got)
			}
		}
	}
	if !foundControl {
		t.Fatalf("missing %s in %s", EventControlToolCall, string(payload))
	}

	// 2. WebSocket previous_response_id continuation frame with zero inline ToolExposures inherits
	//    Turn 1's cached persistent thread tool exposure bucket counts!
	ctx := context.Background()
	tok := makeJWT(1700002000, 1900002000)
	authIn := TurnAuthInput{
		AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_ws_tools",
		InstallationID: "33333333-3333-4333-8333-333333333333", PlanType: "pro",
		UserAgent:  "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		Originator: "Codex Desktop",
	}
	thrWS := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turn1 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 5)
	prep1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 33, LogicalThreadID: thrWS, RawClientThreadUUID: thrWS,
			TurnID: turn1, RootTurnID: turn1, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, WebSocket: true, Model: "gpt-6.3-astra"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("WS turn 1 PrepareRequest: %v", err)
	}
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID:        33,
		LogicalThreadID:  thrWS,
		FinalThreadID:    prep1.PoolDecision.ThreadID,
		FinalTurnID:      prep1.PoolDecision.TurnID,
		Model:            "gpt-6.3-astra",
		RequestKind:      "turn",
		IncrementalTools: true,
		ToolExposures: map[string]int{
			"direct": 4, "deferred": 7, "direct_model_only": 0,
			"deferred_model_only": 0, "code_mode_only": 0, "hidden": 0,
		},
	})

	// Turn 2 on the same WS thread with PreviousResponseID and all-zero inline ToolExposures.
	ch.advance(2 * time.Minute)
	_ = svc.shards.DrainOfflineShards(33, ch.clock().Unix()/60)
	turn2 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	prep2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 33, LogicalThreadID: thrWS, RawClientThreadUUID: thrWS,
			TurnID: turn2, RootTurnID: turn2, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled:   true,
				WebSocket:          true,
				PreviousResponseID: "resp_ws_turn1",
				Model:              "gpt-6.3-astra",
			},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("WS turn 2 PrepareRequest: %v", err)
	}
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID:           33,
		LogicalThreadID:     thrWS,
		FinalThreadID:       prep2.PoolDecision.ThreadID,
		FinalTurnID:         prep2.PoolDecision.TurnID,
		Model:               "gpt-6.3-astra",
		RequestKind:         "turn",
		IncrementalTools:    true,
		HasPreviousResponse: true,
		ToolExposures: map[string]int{
			"direct": 0, "deferred": 0, "direct_model_only": 0,
			"deferred_model_only": 0, "code_mode_only": 0, "hidden": 0,
		},
	})

	ch.advance(2 * time.Minute)
	curMin := ch.clock().Unix() / 60
	drained := svc.shards.DrainOfflineShards(33, curMin)
	payloads, err := BuildOTLPMetricPayloadsWithWindow(p, drained, ch.clock().Add(-time.Minute).UnixNano(), ch.clock().UnixNano())
	if err != nil || len(payloads) == 0 {
		t.Fatalf("expected OTLP payloads for WS continuation inherited tools, err=%v len=%d", err, len(payloads))
	}
	var gotDirectSum, gotDeferredSum int64 = -1, -1
	for _, m := range gjson.GetBytes(payloads[0], "resourceMetrics.0.scopeMetrics.0.metrics").Array() {
		if m.Get("name").Str != "codex.tools.registered" {
			continue
		}
		for _, dp := range m.Get("histogram.dataPoints").Array() {
			for _, attr := range dp.Get("attributes").Array() {
				if attr.Get("key").Str == "exposure" {
					switch attr.Get("value.stringValue").Str {
					case "direct":
						gotDirectSum = dp.Get("sum").Int()
					case "deferred":
						gotDeferredSum = dp.Get("sum").Int()
					}
				}
			}
		}
	}
	if gotDirectSum != 4 || gotDeferredSum != 7 {
		t.Fatalf("WS continuation frame failed to inherit Turn 1 tool exposure counts (want direct=4 deferred=7, got direct=%d deferred=%d): %s",
			gotDirectSum, gotDeferredSum, string(payloads[0]))
	}
}
