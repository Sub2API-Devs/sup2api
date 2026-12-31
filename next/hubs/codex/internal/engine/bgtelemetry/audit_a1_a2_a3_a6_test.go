package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestA6ClientStatePendingFlushPersonaNeverLeaksProxyCredentialsAndPreservesProxyFP(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a6"})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	const acctID int64 = 7
	const secretProxy = "http://proxy_admin:ultra_secret_pw@198.51.100.42:9090"
	wantFP := codexprim.ProxyFingerprint(secretProxy)
	tok := makeJWT(1700000100, 1900000100)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turnID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)

	_, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnID, RootTurnID: turnID, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL: secretProxy, TelemetryEnabled: true, Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_a6",
			InstallationID: "77777777-7777-4777-8777-777777777777", PlanType: "plus",
			UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync boot: %v", err)
	}

	// Trigger credential/proxy rotation so oldPersona is saved into ClientState.PendingFlushPersona.
	svc.NotifyAccountChanged(ctx, acctID, true)

	rawState, ok := svc.Store().ReadBackendOnly(ctx, simstate.KeyClientState(acctID))
	if !ok || len(rawState) == 0 {
		t.Fatal("expected cli:state:7 in backend KV after NotifyAccountChanged")
	}
	for _, secret := range []string{"proxy_admin", "ultra_secret_pw", "198.51.100.42"} {
		if strings.Contains(string(rawState), secret) {
			t.Fatalf("cli:state:7 leaked proxy credential %q: %s", secret, string(rawState))
		}
	}
	var st ClientState
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatalf("unmarshal ClientState: %v", err)
	}
	if st.PendingFlushPersona == nil {
		t.Fatal("expected PendingFlushPersona to be populated after active persona rotation")
	}
	if st.PendingFlushPersona.ProxyURL != "" || st.PendingFlushPersona.ProxyFP != wantFP {
		t.Fatalf("PendingFlushPersona = %+v, want empty ProxyURL and ProxyFP=%q", *st.PendingFlushPersona, wantFP)
	}

	ch.mu.Lock()
	before := len(ch.reqs)
	ch.mu.Unlock()

	if _, err := svc.sender.PostOTLPMetrics(ctx, acctID, *st.PendingFlushPersona, []byte(`{"resourceMetrics":[]}`)); err != nil {
		t.Fatalf("PostOTLPMetrics with PendingFlushPersona: %v", err)
	}
	ch.mu.Lock()
	otlpReqs := append([]recordedHTTPReq(nil), ch.reqs[before:]...)
	ch.mu.Unlock()
	if len(otlpReqs) != 1 {
		t.Fatalf("expected 1 OTLP request, got %d", len(otlpReqs))
	}
	obsCtx, okObs := simstate.ParseObsContext(otlpReqs[0].Headers[ObsHeaderName])
	if !okObs || obsCtx.ProxyFP != wantFP {
		t.Fatalf("PostOTLPMetrics ObsContext = %+v (ok=%v), want ProxyFP=%q", obsCtx, okObs, wantFP)
	}
}

func TestA1AccountRebindPurgesPendingTurnsAndBlocksOldIdentityAnalytics(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a1"})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	const acctID int64 = 7
	tokA := makeJWT(1700000100, 1900000100)
	tokB1 := makeJWT(1700000200, 1900000200)
	tokB2 := makeJWT(1700000300, 1900000300)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turnA1 := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)
	turnA2InFlight := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 20)

	// 1. Identity A ("org_identity_A") runs Step 1 ending with HasPendingToolCalls=true -> holds PendingTurn in thr:meta.
	prepA1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnA1, RootTurnID: turnA1, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tokA, ChatGPTAccountID: "org_identity_A",
			InstallationID: "11111111-1111-4111-8111-111111111111", PlanType: "plus",
			UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest A1: %v", err)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync A1 boot: %v", err)
	}
	staleAuthA, okAuthA := svc.auth.LoadFreshClientAuth(ctx, acctID)
	if !okAuthA || staleAuthA.ChatGPTAccountID != "org_identity_A" {
		t.Fatalf("expected active auth for org_identity_A, got ok=%v auth=%+v", okAuthA, staleAuthA)
	}

	obsA1, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prepA1.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prepA1.PoolDecision.TurnID,
		ResponseID:      "resp_a1_step1",
		CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "command", CallID: "call_old_a", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(obsA1)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync A1 step1: %v", err)
	}

	// Also register an in-flight TurnRecord for Identity A before re-bind.
	_, _ = svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 19),
			TurnID: turnA2InFlight, RootTurnID: turnA2InFlight,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tokA, ChatGPTAccountID: "org_identity_A",
			UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync A2 dispatch: %v", err)
	}
	if svc.ActiveTurnRecordCount() == 0 {
		t.Fatal("expected in-flight TurnRecord before NotifyAccountChanged")
	}

	// 2. Re-bind Account 7 to Identity B ("org_identity_B").
	svc.NotifyAccountChanged(ctx, acctID, true)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync after NotifyAccountChanged: %v", err)
	}
	if got := svc.ActiveTurnRecordCount(); got != 0 {
		t.Fatalf("expected 0 active turn records after NotifyAccountChanged(true), got %d", got)
	}
	if remMeta := svc.State().DiscoverAccountThreadMetaKeys(ctx, acctID); len(remMeta) != 0 {
		t.Fatalf("expected 0 thr:meta keys after NotifyAccountChanged(true), got %v", remMeta)
	}

	ch.mu.Lock()
	beforeB := len(ch.reqs)
	ch.mu.Unlock()

	turnB := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 100)
	prepB, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnB, RootTurnID: turnB, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tokB1, ChatGPTAccountID: "org_identity_B",
			InstallationID: "22222222-2222-4222-8222-222222222222", PlanType: "plus",
			UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest B: %v", err)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync B boot: %v", err)
	}

	// Late/queued PostAnalyticsEvents from old Identity A MUST be dropped rather than adopting Identity B's token!
	if !svc.auth.IsOutboundIdentityStale(ctx, acctID, staleAuthA) {
		t.Fatal("expected IsOutboundIdentityStale=true for Identity A snapshot after Identity B activation")
	}
	oldEventPayload := []byte(`{"events":[{"event_type":"codex_turn_event","turn_id":"` + turnA1 + `"}]}`)
	if resp, perr := svc.auth.PostAnalyticsEvents(ctx, acctID, staleAuthA, oldEventPayload); perr == nil || resp != nil {
		t.Fatalf("expected PostAnalyticsEvents for old identity to abort, got resp=%v err=%v", resp, perr)
	}

	// Same-identity token refresh for Identity B (tokB1 -> tokB2) MUST refresh seamlessly!
	svc.SyncRefreshedAccountAuthWithPlan(
		ctx, acctID, tokB1, tokB2, "org_identity_B",
		"22222222-2222-4222-8222-222222222222", "",
		"codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", "codex-tui",
		false, "plus",
	)
	obsB, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prepB.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prepB.PoolDecision.TurnID,
		ResponseID:      "resp_b_final",
		CompletedStatus: "completed",
	})
	svc.OnStdoutLine(obsB)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync B done: %v", err)
	}

	ch.mu.Lock()
	afterReqs := append([]recordedHTTPReq(nil), ch.reqs[beforeB:]...)
	ch.mu.Unlock()

	sawTurnB := false
	for _, r := range afterReqs {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		if strings.Contains(string(r.Body), turnA1) || strings.Contains(string(r.Body), "call_old_a") {
			t.Fatalf("leaked old Identity A analytics event after re-bind to Identity B: %s", string(r.Body))
		}
		if gjson.GetBytes(r.Body, "events.0.event_type").Str == "codex_turn_event" {
			sawTurnB = true
			if r.Headers["authorization"] != "Bearer "+tokB2 || r.Headers["chatgpt-account-id"] != "org_identity_B" {
				t.Fatalf("same-identity refresh failed on Identity B turn event: auth=%q acct=%q",
					r.Headers["authorization"], r.Headers["chatgpt-account-id"])
			}
		}
	}
	if !sawTurnB {
		t.Fatal("expected Identity B's own completed turn event to be sent with refreshed tokB2")
	}
}

func TestA2bTelemetryOffToolCallTurnLeavesZeroPendingTurnAndSetTelemetryEnabledAbortsFlushes(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a2b"})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	if !svc.IsTelemetryEnabled() {
		t.Fatal("expected Service telemetry to default to enabled=true")
	}

	ctx := context.Background()
	const acctID int64 = 7
	tok := makeJWT(1700000100, 1900000100)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turnOff := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)
	turnOn := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 50)

	// 1. Disable telemetry -> run a tool-call turn -> verify protocol continuation updates but PendingTurn is nil and 0 HTTP sent.
	svc.SetTelemetryEnabled(false)
	prepOff, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnOff, RootTurnID: turnOff, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_a2b",
			PlanType: "plus", UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest while disabled: %v", err)
	}
	obsOff, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prepOff.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prepOff.PoolDecision.TurnID,
		TurnState:       "ts-off-1",
		ResponseID:      "resp_off_1",
		CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "command", CallID: "call_off_1", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(obsOff)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync while disabled: %v", err)
	}

	// PostAnalyticsEvents and PostOTLPMetrics must immediately abort when !IsTelemetryEnabled().
	if resp, err := svc.auth.PostAnalyticsEvents(ctx, acctID, accountAuthSnapshot{AccessToken: tok}, []byte(`{}`)); err == nil || resp != nil {
		t.Fatalf("PostAnalyticsEvents must abort when disabled, got resp=%v err=%v", resp, err)
	}
	if resp, err := svc.sender.PostOTLPMetrics(ctx, acctID, accountAuthSnapshot{}.Persona, []byte(`{}`)); err == nil || resp != nil {
		t.Fatalf("PostOTLPMetrics must abort when disabled, got resp=%v err=%v", resp, err)
	}
	ch.mu.Lock()
	reqsWhileOff := len(ch.reqs)
	ch.mu.Unlock()
	if reqsWhileOff != 0 {
		t.Fatalf("expected 0 outbound HTTP requests while telemetry disabled, got %d", reqsWhileOff)
	}

	rawMetaOff, okMeta := svc.Store().GetFresh(ctx, simstate.KeyThreadMeta(acctID, thrID), simstate.TTLThreadMeta)
	if !okMeta {
		t.Fatal("expected thr:meta to exist for protocol continuation state")
	}
	var metaOff simstate.ThreadMeta
	_ = json.Unmarshal(rawMetaOff, &metaOff)
	if metaOff.TurnState != "ts-off-1" || metaOff.LastResponseID != "resp_off_1" {
		t.Fatalf("protocol continuation fields not updated while telemetry off: %+v", metaOff)
	}
	if metaOff.PendingTurn != nil {
		t.Fatalf("PendingTurn must NEVER be stored when telemetry is disabled: %+v", metaOff.PendingTurn)
	}

	// 2. Re-enable telemetry -> run a new turn on the same thread -> 0 old tool-call turn events are emitted!
	svc.SetTelemetryEnabled(true)
	prepOn, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnOn, RootTurnID: turnOn, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_a2b",
			PlanType: "plus", UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest after re-enabling: %v", err)
	}
	if prepOn.Meta.SupersededPending != nil {
		t.Fatalf("unexpected residual SupersededPending from telemetry-off turn: %+v", prepOn.Meta.SupersededPending)
	}
	// Let TurnOn leave a PendingTurn while enabled, then disable telemetry and touch the thread to verify stale PendingTurn clearing.
	obsOnTool, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prepOn.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prepOn.PoolDecision.TurnID,
		CompletedStatus: "completed",
		ObsPayloadWire:  ObsPayloadWire{HasPendingToolCalls: true},
	})
	svc.OnStdoutLine(obsOnTool)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync turnOn tool step: %v", err)
	}

	svc.SetTelemetryEnabled(false)
	turnTouch := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 80)
	_, _ = svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnTouch, RootTurnID: turnTouch, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
	})
	svc.SetTelemetryEnabled(true)
	turnAfterClear := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 120)
	prepAfterClear, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnAfterClear, RootTurnID: turnAfterClear, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_a2b",
			PlanType: "plus", UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest after touch clear: %v", err)
	}
	if prepAfterClear.Meta.SupersededPending != nil {
		t.Fatalf("stale PendingTurn survived touch while telemetry was disabled: %+v", prepAfterClear.Meta.SupersededPending)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync final: %v", err)
	}

	ch.mu.Lock()
	allReqs := append([]recordedHTTPReq(nil), ch.reqs...)
	ch.mu.Unlock()
	for _, r := range allReqs {
		if strings.Contains(r.URL, "/analytics-events/events") && gjson.GetBytes(r.Body, "events.0.event_type").Str == "codex_turn_event" {
			t.Fatalf("expected 0 old codex_turn_event emissions, got: %s", string(r.Body))
		}
	}
}

func TestA3IngestRecordsCallerScopeAndBlocksCrossCallerResponseHijack(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a3"})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	const acctID int64 = 7
	scope1 := simstate.FormatCallerScope(10, 100)
	scope2 := simstate.FormatCallerScope(20, 200)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turnID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)

	prep, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turnID, RootTurnID: turnID,
			PrepareTurnContext: simstate.PrepareTurnContext{
				CallerScope: scope1, TelemetryEnabled: false, Model: "gpt-5.3-codex",
			},
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	const respID = "resp_a3_caller_isolated_01"
	obsLine, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prep.PoolDecision.TurnID,
		ResponseID:      respID,
		CompletedStatus: "completed",
	})
	svc.OnStdoutLine(obsLine)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync: %v", err)
	}

	if _, got := svc.PrecheckRequestFullScoped(ctx, acctID, scope1, "", "", "", respID); got == nil || got.CallerScope != scope1 {
		t.Fatalf("expected Caller 1 PrecheckRequestFullScoped hit with scope %q, got %+v", scope1, got)
	}
	if _, got := svc.PrecheckRequestFullScoped(ctx, acctID, scope2, "", "", "", respID); got != nil {
		t.Fatalf("expected Caller 2 PrecheckRequestFullScoped miss, got %+v", got)
	}
}

func TestTelemetryDisableDrainsQueueAndSuppressesPreTogglePendingTurn(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-toggle-cutoff"})
	svc.SetAnalyticsReporting(true)
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	const acctID int64 = 19
	tok := makeJWT(1700000200, 1900000200)
	thrID := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turn1 := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)
	turn2 := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 50)

	// 1. telemetry=true -> unfinished tool call turn leaves PendingTurn in thr:meta.
	prep1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turn1, RootTurnID: turn1, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_cutoff",
			PlanType: "plus", UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn 1: %v", err)
	}
	dur := int64(40)
	obsTool1, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep1.PoolDecision.ThreadID,
		LogicalThreadID: thrID,
		TurnID:          prep1.PoolDecision.TurnID,
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "command", CallID: "call_pre_toggle_1", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(obsTool1)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync turn 1: %v", err)
	}

	rawMeta, okMeta := svc.Store().GetFresh(ctx, simstate.KeyThreadMeta(acctID, thrID), simstate.TTLThreadMeta)
	if !okMeta {
		t.Fatal("expected thr:meta with PendingTurn after unfinished tool call turn")
	}
	var metaBefore simstate.ThreadMeta
	_ = json.Unmarshal(rawMeta, &metaBefore)
	if metaBefore.PendingTurn == nil {
		t.Fatal("expected non-nil PendingTurn while telemetry=true")
	}

	// Verify queued AsyncSender HTTP tasks are drained and zeroed on SetTelemetryEnabled(false) without stopping workers.
	var dropCalled int
	svc.sender.httpPool.mu.Lock()
	svc.sender.httpPool.accounts[acctID] = &acctHTTPQueue{
		inFlight: maxPerAccountAsyncHTTP,
		queue:    []asyncHTTPJob{{onDrop: func() { dropCalled++ }, fn: func(context.Context) {}}},
	}
	svc.sender.httpPool.totalActive++
	svc.sender.httpPool.mu.Unlock()

	// 2. SetTelemetryEnabled(false) -> drains queue + records disabledCutoffMs.
	svc.SetTelemetryEnabled(false)
	if dropCalled != 1 {
		t.Fatalf("expected queued job onDrop called on SetTelemetryEnabled(false), got %d", dropCalled)
	}
	svc.sender.httpPool.mu.Lock()
	delete(svc.sender.httpPool.accounts, acctID)
	svc.sender.httpPool.totalActive = 0
	svc.sender.httpPool.mu.Unlock()

	// Clear any initial cold-boot requests sent before toggle so we strictly inspect post-toggle requests.
	ch.mu.Lock()
	ch.reqs = nil
	ch.mu.Unlock()

	// 3. SetTelemetryEnabled(true) -> new turn on same thread supersedes pre-toggle PendingTurn -> 0 old analytics events emitted!
	ch.advance(200 * time.Millisecond)
	svc.SetTelemetryEnabled(true)
	prep2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
			TurnID: turn2, RootTurnID: turn2, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_cutoff",
			PlanType: "plus", UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn 2: %v", err)
	}
	if prep2.Meta.SupersededPending == nil {
		t.Fatal("expected pre-toggle PendingTurn to be detached as SupersededPending on first post-toggle turn")
	}
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("Flush after turn 2 prepare: %v", err)
	}

	ch.mu.Lock()
	postToggleReqs := append([]recordedHTTPReq(nil), ch.reqs...)
	ch.mu.Unlock()
	for _, r := range postToggleReqs {
		if strings.Contains(r.URL, "/analytics-events/events") && gjson.GetBytes(r.Body, "events.0.event_type").Str == "codex_turn_event" {
			t.Fatalf("pre-toggle PendingTurn leaked codex_turn_event after telemetry off->on toggle: %s", string(r.Body))
		}
	}

	// Verify resolveObsSessionSource normalizes raw ThreadSource consistently across all 3 ingest_complete sites.
	per := resolveTelemetryPersona("codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", "codex-tui", "0.180.0", false)
	sm := resolveObsSessionSource(per, nil, simstate.ThreadMeta{LastThreadSource: "cli", LastModel: "gpt-6.3-astra"})
	if sm.threadSrc != normalizeAnalyticsThreadSource("cli") || sm.model != "gpt-6.3-astra" || sm.sessSrc == "" {
		t.Fatalf("unexpected resolveObsSessionSource result: %+v", sm)
	}
}
