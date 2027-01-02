package bgtelemetry

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestHardeningSlotInFlightAcrossToolGapAndSettingsThrottle(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{
		Host:   ch.baseHost,
		Clock:  ch.clock,
		NodeID: "node-a",
		Endpoints: Endpoints{
			ChatGPT:     "http://127.0.0.1:18080/backend-api",
			StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
		},
	})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	tok1 := makeJWT(1700000100, 1900000100)
	tuiUA := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	// 1. [A2-P1-3] Step 1 with HasPendingToolCalls=true keeps InFlightUntilMs > 0 across client tool-execution gap!
	step1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             7,
			SessionPoolSize:       2,
			TurnPoolSize:          5,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			LogicalThreadID:       "conv-tool-gap",
			TurnID:                "turn-gap-1",
			WindowNumber:          1,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				Model:            "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken:    tok1,
			InstallationID: "inst-tui-7",
			PlanType:       "plus",
			UserAgent:      tuiUA,
			Originator:     "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("Step 1 PrepareRequest: %v", err)
	}

	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID:       7,
		LogicalThreadID: "conv-tool-gap",
		FinalThreadID:   step1.Meta.FinalThreadID,
		FinalTurnID:     step1.Meta.FinalTurnID,
		Model:           "gpt-5.3-codex",
		FeatureFlags:    map[string]bool{"guardianv2": true},
	})

	dur1 := int64(220)
	obsStep1, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       7,
		ThreadID:        step1.Meta.FinalThreadID,
		LogicalThreadID: "conv-tool-gap",
		TurnID:          step1.Meta.FinalTurnID,
		ResponseID:      "resp_tool_step1",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur1},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools: []ObservedToolCall{
				{Kind: "shell", CallID: "call_gap_1", Name: "exec_command"},
			},
		},
	})
	svc.OnStdoutLine(obsStep1)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	readSlotInFlight := func(slotThreadID string) int64 {
		rawPool, ok := svc.Store().GetFresh(ctx, simstate.KeyPool(7), simstate.TTLPool)
		if !ok || len(rawPool) == 0 {
			t.Fatal("missing AccountPoolState in store")
		}
		var ps simstate.AccountPoolState
		if err := json.Unmarshal(rawPool, &ps); err != nil {
			t.Fatalf("unmarshal AccountPoolState: %v", err)
		}
		for _, sl := range ps.SessionSlots {
			if sl != nil && sl.ID == slotThreadID {
				return sl.InFlightUntilMs
			}
		}
		t.Fatalf("slot %q not found in AccountPoolState %+v", slotThreadID, ps.SessionSlots)
		return 0
	}

	inFlightAfterStep1 := readSlotInFlight(step1.Meta.FinalThreadID)
	if inFlightAfterStep1 <= ch.clock().UnixMilli() {
		t.Fatalf("[A2-P1-3] expected slot InFlightUntilMs > nowMs during tool execution gap, got %d (now=%d)",
			inFlightAfterStep1, ch.clock().UnixMilli())
	}

	// Simulate 5-second client tool execution gap, then Step 2 final turn_done clears InFlightUntilMs!
	ch.advance(5 * time.Second)
	step2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             7,
			SessionPoolSize:       2,
			TurnPoolSize:          5,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			LogicalThreadID:       "conv-tool-gap",
			TurnID:                "turn-gap-1",
			WindowNumber:          1,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				Model:            "gpt-5.3-codex",
				ToolOutputs:      []simstate.ObservedToolOutput{{CallID: "call_gap_1", Success: true}},
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken:    tok1,
			InstallationID: "inst-tui-7",
			PlanType:       "plus",
			UserAgent:      tuiUA,
			Originator:     "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("Step 2 PrepareRequest: %v", err)
	}
	dur2 := int64(180)
	obsStep2, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       7,
		ThreadID:        step2.Meta.FinalThreadID,
		LogicalThreadID: "conv-tool-gap",
		TurnID:          step2.Meta.FinalTurnID,
		ResponseID:      "resp_tool_step2",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur2},
	})
	svc.OnStdoutLine(obsStep2)
	_ = svc.Flush(ctx)

	if gotAfterFinal := readSlotInFlight(step1.Meta.FinalThreadID); gotAfterFinal != 0 {
		t.Fatalf("expected final non-tool turn_done to clear InFlightUntilMs=0, got %d", gotAfterFinal)
	}

	// Verify [A4-P2-1] guardian_v2_enabled=true propagated via SyncActiveTurnWire + [A5-P1-1]/[A5-P1-2] TUI bootstrap UA & window_type!
	sawGuardianV2Turn := false
	sawTUIBootstrap := false
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/backend-api/wham/statsig/bootstrap") {
			sawTUIBootstrap = true
			if r.Headers["user-agent"] != "codex_cli_rs/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color" {
				t.Fatalf("[A5-P1-1] expected codex-tui statsig/bootstrap to use WhamUserAgent without client suffix, got %q", r.Headers["user-agent"])
			}
			if wt := gjson.GetBytes(r.Body, "window_type").Str; wt != "app-server" {
				t.Fatalf("[A5-P1-2] expected codex-tui statsig/bootstrap window_type=app-server, got %q", wt)
			}
		}
		if strings.Contains(r.URL, "/analytics-events/events") {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventTurn && ev.Get("event_params.turn_id").Str == step1.Meta.FinalTurnID {
					if !ev.Get("event_params.guardian_v2_enabled").Bool() {
						t.Fatalf("[A4-P2-1] expected guardian_v2_enabled=true on turn event, got %s", ev.Raw)
					}
					sawGuardianV2Turn = true
				}
			}
		}
	}
	if !sawTUIBootstrap || !sawGuardianV2Turn {
		t.Fatalf("expected TUI statsig/bootstrap (%v) and guardian_v2_enabled turn event (%v)", sawTUIBootstrap, sawGuardianV2Turn)
	}

	// 2. [A2-P1-2] Burst of 12 distinct overflow thread_ids on the same (accountID, tokenGeneration) must NOT storm /wham/settings/user!
	for i := range 12 {
		thrID := "01970000-0000-7000-8000-0000000099" + strconv.Itoa(10+i)
		outBurst, bErr := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID:       7,
				SessionPoolSize: 2,
				LogicalThreadID: thrID,
				TurnID:          "01970000-0000-7000-8000-0000000199" + strconv.Itoa(10+i),
				PrepareTurnContext: simstate.PrepareTurnContext{
					TelemetryEnabled: true,
					Model:            "gpt-5.3-codex",
				},
			},
			TurnAuthInput: TurnAuthInput{
				AccessToken: tok1,
				PlanType:    "plus",
				UserAgent:   tuiUA,
				Originator:  "codex-tui",
			},
		})
		if bErr != nil {
			t.Fatalf("burst PrepareRequest %d: %v", i, bErr)
		}
		obsBurst, _ := json.Marshal(BridgeWireObservation{
			Kind:            ObsKindTurnStarted,
			Status:          200,
			AccountID:       7,
			ThreadID:        outBurst.Meta.FinalThreadID,
			LogicalThreadID: thrID,
			TurnID:          outBurst.Meta.FinalTurnID,
			ResponseID:      "resp_burst_" + strconv.Itoa(i),
		})
		svc.OnStdoutLine(obsBurst)
	}
	_ = svc.WaitAsync(ctx)
	if got := countRequests(ch, "/wham/settings/user"); got != 1 {
		t.Fatalf("[A2-P1-2] expected exactly 1 /wham/settings/user across 13 distinct threads in token gen 1, got %d", got)
	}

	// Rotate OAuth token (new tokenGeneration=2) -> next new thread dispatches /wham/settings/user once for gen 2!
	tok2 := makeJWT(1700000900, 1900000900)
	outGen2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:       7,
			LogicalThreadID: "01970000-0000-7000-8000-000000009999",
			TurnID:          "01970000-0000-7000-8000-000000019999",
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				Model:            "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken: tok2,
			PlanType:    "plus",
			UserAgent:   tuiUA,
			Originator:  "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("gen2 PrepareRequest: %v", err)
	}
	obsGen2, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnStarted,
		Status:          200,
		AccountID:       7,
		ThreadID:        outGen2.Meta.FinalThreadID,
		LogicalThreadID: "01970000-0000-7000-8000-000000009999",
		TurnID:          outGen2.Meta.FinalTurnID,
		ResponseID:      "resp_gen2",
	})
	svc.OnStdoutLine(obsGen2)
	_ = svc.WaitAsync(ctx)
	if got := countRequests(ch, "/wham/settings/user"); got != 2 {
		t.Fatalf("expected /wham/settings/user to run once for rotated token generation 2 (total 2), got %d", got)
	}
}

func TestHardeningCalVerNormalizationAndDefaultGuardianV2Flag(t *testing.T) {
	calVerPersona := persona.ResolvePersona(
		"Codex Desktop/26.1215.22330 (Mac OS 15.7.1; arm64) Electron (Codex Desktop; 26.1215.22330)",
		"Codex Desktop",
		"0.180.0",
	)
	if calVerPersona.AppVersion != "26.1215.22330" {
		t.Fatalf("precondition: expected raw parsed AppVersion=26.1215.22330, got %q", calVerPersona.AppVersion)
	}

	// 1. StatsigBootstrapContext.app_version and fallback user JSON appVersion normalize 26.* -> 0.180.0.
	bctx := buildStatsigBootstrapContext(77, accountAuthSnapshot{
		InstallationID: "inst-calver-77",
		Persona:        calVerPersona,
	}, "0.180.0")
	if bctx.AppVersion != "0.180.0" {
		t.Fatalf("[A5-P2-2] StatsigBootstrapContext.AppVersion = %q, want 0.180.0", bctx.AppVersion)
	}
	userJSON := fallbackStatsigUserJSON(bctx)
	if got := gjson.GetBytes(userJSON, "appVersion").Str; got != "0.180.0" {
		t.Fatalf("[A5-P2-2] fallbackStatsigUserJSON appVersion = %q, want 0.180.0", got)
	}

	// 2. SessionMetricTags app.version and OTLP Resource service.version normalize 26.* -> 0.180.0.
	tags := SessionMetricTags(calVerPersona, "gpt-5.3-codex")
	if tags["app.version"] != "0.180.0" {
		t.Fatalf("[A5-P2-2] SessionMetricTags app.version = %q, want 0.180.0", tags["app.version"])
	}
	sh := NewOtelMinuteShard(77, "node-a", 1_000_000_000)
	sh.RecordThreadStarted(calVerPersona, "gpt-5.3-codex", "vscode", 1_000_000_000)
	payloads, err := BuildOTLPMetricPayloads(calVerPersona, sh, 2_000_000_000)
	if err != nil || len(payloads) == 0 {
		t.Fatalf("BuildOTLPMetricPayloads: err=%v len=%d", err, len(payloads))
	}
	if strings.Contains(string(payloads[0]), "26.1215.22330") {
		t.Fatalf("[A5-P2-2] OTLP payload leaked Desktop CalVer 26.1215.22330: %s", string(payloads[0]))
	}
	var svcVer string
	gjson.GetBytes(payloads[0], "resourceMetrics.0.resource.attributes").ForEach(func(_, kv gjson.Result) bool {
		if kv.Get("key").Str == "service.version" {
			svcVer = kv.Get("value.stringValue").Str
		}
		return true
	})
	if svcVer != "0.180.0" {
		t.Fatalf("[A5-P2-2] OTLP resource service.version = %q, want 0.180.0", svcVer)
	}

	// 3. [A4-P2-1] GuardianV2Enabled defaults to false and honors FeatureFlags["guardianv2"].
	dur := int64(100)
	defaultTurn, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: calVerPersona, ThreadID: "01970000-0000-7000-8000-000000000101",
		TurnID: "01970000-0000-7000-8000-000000000201", Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1100,
	}, BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur}})
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload default: %v", err)
	}
	if gjson.GetBytes(defaultTurn, "events.0.event_params.guardian_v2_enabled").Bool() {
		t.Fatalf("expected default guardian_v2_enabled=false: %s", string(defaultTurn))
	}
	enabledTurn, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: calVerPersona, ThreadID: "01970000-0000-7000-8000-000000000101",
		TurnID: "01970000-0000-7000-8000-000000000202", Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1100,
		TurnWireConfig: TurnWireConfig{FeatureFlags: map[string]bool{"guardianv2": true}},
	}, BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur}})
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload enabled: %v", err)
	}
	if !gjson.GetBytes(enabledTurn, "events.0.event_params.guardian_v2_enabled").Bool() {
		t.Fatalf("expected FeatureFlags[guardianv2]=true to emit guardian_v2_enabled=true: %s", string(enabledTurn))
	}
}
