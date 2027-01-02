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

func TestProcessRebuildPersistsDisabledCutoffSuppressesPreCutoffTurnsAndShards(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.baseHost
	hostB := ch.newNodeHost(t, "node-b")

	svc1 := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a"})
	svcPeer := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b"})
	svc1.SetAnalyticsReporting(true)
	svcPeer.SetAnalyticsReporting(true)
	ch.subscribe(svc1.BroadcastHandler())
	ch.subscribe(svcPeer.BroadcastHandler())

	ctx := context.Background()
	const acctID int64 = 7
	tok := makeJWT(1700000500, 1900000500)
	authIn := TurnAuthInput{
		AccountType: "codex", AccessToken: tok, ChatGPTAccountID: "org_7",
		InstallationID: "77777777-7777-4777-8777-777777777777", PlanType: "plus",
		UserAgent: "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color", Originator: "codex-tui",
	}

	thrSuperseded := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli())
	turn1A := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 10)
	thrContinued := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 20)
	turn1B := simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli() + 30)

	// 1. Turn 1A Step 1 (on thrSuperseded) and Turn 1B Step 1 (on thrContinued) both leave PendingTurn
	//    in Valkey AND record pre-cutoff OTLP metrics tagged with model "gpt-5.1-pre-cutoff".
	prep1A, err := svc1.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrSuperseded, RawClientThreadUUID: thrSuperseded,
			TurnID: turn1A, RootTurnID: turn1A, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.1-pre-cutoff"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn1A: %v", err)
	}
	prep1B, err := svc1.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrContinued, RawClientThreadUUID: thrContinued,
			TurnID: turn1B, RootTurnID: turn1B, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.1-pre-cutoff"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn1B: %v", err)
	}

	ttft1, dur1 := int64(35), int64(80)
	for _, step1 := range []struct {
		logicalThr, finalThr, finalTurn, respID, callID string
		inTok                                           int64
	}{
		{thrSuperseded, prep1A.PoolDecision.ThreadID, prep1A.PoolDecision.TurnID, "resp_1a_step1", "call_pre_superseded", 500},
		{thrContinued, prep1B.PoolDecision.ThreadID, prep1B.PoolDecision.TurnID, "resp_1b_step1", "call_pre_continued_step1", 900},
	} {
		obsLine, _ := json.Marshal(BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			AccountID:       acctID,
			Status:          200,
			ThreadID:        step1.finalThr,
			LogicalThreadID: step1.logicalThr,
			TurnID:          step1.finalTurn,
			ResponseID:      step1.respID,
			CompletedStatus: "completed",
			ObsTimingWire:   ObsTimingWire{TTFTMs: &ttft1, DurationMs: &dur1},
			ObsPayloadWire: ObsPayloadWire{
				HasPendingToolCalls: true,
				ObservedTools:       []ObservedToolCall{{Kind: "command", CallID: step1.callID, Name: "exec_command"}},
				Usage:               &simstate.UsageObservation{InputTokens: step1.inTok, OutputTokens: 100, TotalTokens: step1.inTok + 100},
			},
		})
		svc1.OnStdoutLine(obsLine)
	}

	// Also flush a pre-cutoff shard on peer node-b in the previous minute AND buffer an unflushed
	// local shard + queued HTTP job on svcPeer so BroadcastEventTelemetryCutoff peer draining is verified.
	prevMin := ch.clock().Unix()/60 - 1
	peerShard := NewOtelMinuteShard(prevMin, "node-b", ch.clock().UnixNano()-10_000_000)
	peerPersona := resolveTelemetryPersona(authIn.UserAgent, authIn.Originator, "0.180.0", false)
	peerShard.RecordTransportFallbackToHTTP(peerPersona, "gpt-5.1-pre-cutoff", "cli", "ws_closed", "200", peerShard.EndNano)
	peerShardBytes, _ := json.Marshal(peerShard)
	kPeerShard := KeyOtelShard(acctID, prevMin, "node-b")
	_ = hostB.KV().Set(ctx, simstate.Namespace, KeyOtelNode(acctID, "node-b"), []byte("1"), TTLOtelNode)
	_ = hostB.KV().Set(ctx, simstate.Namespace, kPeerShard, peerShardBytes, TTLOtelShard)

	svcPeer.shards.Record(acctID, ch.clock(), func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.peer.unflushed_pre_cutoff", 1, nil, ch.clock().UnixNano())
	})
	var peerDropped int
	svcPeer.sender.httpPool.mu.Lock()
	svcPeer.sender.httpPool.accounts[acctID] = &acctHTTPQueue{
		inFlight: maxPerAccountAsyncHTTP,
		queue:    []asyncHTTPJob{{onDrop: func() { peerDropped++ }, fn: func(context.Context) {}}},
	}
	svcPeer.sender.httpPool.totalActive++
	svcPeer.sender.httpPool.mu.Unlock()

	if err := svc1.Flush(ctx); err != nil {
		t.Fatalf("svc1.Flush before disable: %v", err)
	}
	curMin := ch.clock().Unix() / 60
	kNodeAShard := KeyOtelShard(acctID, curMin, "node-a")
	if rawSh, foundSh, _ := hostA.KV().Get(ctx, simstate.Namespace, kNodeAShard); !foundSh || len(rawSh) == 0 {
		t.Fatalf("expected flushed pre-cutoff OtelMinuteShard at %s in Valkey", kNodeAShard)
	}

	// 2. Toggle SetTelemetryEnabled(false) -> verify exact nanosecond cutoff (zero future +1ms drift on repeated calls)
	//    and peer shard/queue draining via BroadcastEventTelemetryCutoff -> SetTelemetryEnabled(true) -> Shutdown process 1.
	ch.advance(50 * time.Millisecond)
	wantCutoffNano := ch.clock().UnixNano()
	svc1.SetTelemetryEnabled(false)
	svc1.SetTelemetryEnabled(false)
	svc1.SetTelemetryEnabled(false)
	cutoffNano1 := svc1.TelemetryDisabledCutoffNano()
	cutoff1 := svc1.TelemetryDisabledCutoffMs()
	if cutoffNano1 != wantCutoffNano {
		t.Fatalf("TelemetryDisabledCutoffNano() = %d, want exact Now().UnixNano() %d (zero future drift)", cutoffNano1, wantCutoffNano)
	}
	if cutoff1 != wantCutoffNano/1_000_000 {
		t.Fatalf("TelemetryDisabledCutoffMs() = %d, want %d", cutoff1, wantCutoffNano/1_000_000)
	}
	if gotPeerNano := svcPeer.TelemetryDisabledCutoffNano(); gotPeerNano != cutoffNano1 {
		t.Fatalf("peer TelemetryDisabledCutoffNano = %d, want %d via BroadcastEventTelemetryCutoff", gotPeerNano, cutoffNano1)
	}
	if peerDropped != 1 {
		t.Fatalf("expected BroadcastEventTelemetryCutoff to drain peer queued HTTP job, peerDropped=%d", peerDropped)
	}
	svcPeer.shards.mu.Lock()
	peerBufferedAfterCutoff := len(svcPeer.shards.shards)
	svcPeer.shards.mu.Unlock()
	if peerBufferedAfterCutoff != 0 {
		t.Fatalf("expected BroadcastEventTelemetryCutoff to clear peer buffered local shards, got %d", peerBufferedAfterCutoff)
	}
	svcPeer.sender.httpPool.mu.Lock()
	delete(svcPeer.sender.httpPool.accounts, acctID)
	svcPeer.sender.httpPool.totalActive = 0
	svcPeer.sender.httpPool.mu.Unlock()

	if rawCutoff, foundCutoff, _ := hostA.KV().Get(ctx, simstate.Namespace, KeyTelemetryDisabledCutoff); !foundCutoff || len(rawCutoff) == 0 {
		t.Fatal("expected KeyTelemetryDisabledCutoff persisted in backend KV")
	}

	ch.advance(50 * time.Millisecond)
	svc1.SetTelemetryEnabled(true)
	if got := svc1.TelemetryDisabledCutoffNano(); got != cutoffNano1 {
		t.Fatalf("SetTelemetryEnabled(true) cleared or changed cutoffNano: got %d, want %d", got, cutoffNano1)
	}
	// Verify ShardBuffer.Record rejects timestamps <= cutoffNano and replaces any pre-cutoff in-memory shard.
	svc1.shards.Record(acctID, time.Unix(0, cutoffNano1), func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.must_be_rejected_at_cutoff", 1, nil, cutoffNano1)
	})
	svc1.shards.mu.Lock()
	rejectedInMem := len(svc1.shards.shards)
	svc1.shards.mu.Unlock()
	if rejectedInMem != 0 {
		t.Fatalf("ShardBuffer.Record failed to reject nowNano <= cutoffNano, shards=%d", rejectedInMem)
	}

	_ = svc1.Shutdown(ctx)
	_ = svcPeer.Shutdown(ctx)

	// 3. Construct brand-new svc2 sharing the same KV host and call SetTelemetryEnabled(true) (as Simulator.Init does).
	ch.advance(100 * time.Millisecond)
	svc2 := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc2.Shutdown(context.Background()) }()
	svc2.SetTelemetryEnabled(true)
	svc2.SetAnalyticsReporting(true)

	if got := svc2.TelemetryDisabledCutoffNano(); got != cutoffNano1 {
		t.Fatalf("rebuilt svc2.TelemetryDisabledCutoffNano() = %d, want persisted %d", got, cutoffNano1)
	}

	// Clear pre-rebuild HTTP log so we inspect strictly post-rebuild requests.
	ch.mu.Lock()
	ch.reqs = nil
	ch.mu.Unlock()

	// 4a-pre: Directly exercise harvestAndExportShards when ONLY pre-cutoff shards exist (!merged.HasMetrics()):
	// it MUST purge kPeerShard from Valkey and emit 0 /otlp/v1/metrics requests!
	svc2.owners.harvestAndExportShards(ctx, acctID, peerPersona, nil, ch.clock(), false)
	if _, foundPeerShard, _ := hostA.KV().Get(ctx, simstate.Namespace, kPeerShard); foundPeerShard {
		t.Fatalf("expected pre-cutoff OTLP shard %s to be silently purged even when !merged.HasMetrics()", kPeerShard)
	}
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/otlp/v1/metrics") {
			t.Fatalf("harvestAndExportShards exported pre-cutoff OTLP shard after rebuild: %s", string(r.Body))
		}
	}
	// Re-seed kPeerShard so the full TriggerOwnerTick harvest below also tests mixed pre-cutoff + post-cutoff shards.
	_ = hostB.KV().Set(ctx, simstate.Namespace, kPeerShard, peerShardBytes, TTLOtelShard)

	// 4a. Send new Turn 2 on thrSuperseded (superseding pre-cutoff PendingTurn) and complete it.
	turn2 := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 10)
	prep2, err := svc2.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrSuperseded, RawClientThreadUUID: thrSuperseded,
			TurnID: turn2, RootTurnID: turn2, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-post-enable"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("svc2.PrepareRequest turn2: %v", err)
	}
	if prep2.Meta.SupersededPending == nil {
		t.Fatal("expected pre-cutoff PendingTurn to be detached as SupersededPending on first post-rebuild turn")
	}
	dur2 := int64(45)
	obsTurn2, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep2.PoolDecision.ThreadID,
		LogicalThreadID: thrSuperseded,
		TurnID:          prep2.PoolDecision.TurnID,
		ResponseID:      "resp_turn2_done",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &dur2},
		ObsPayloadWire: ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 42, OutputTokens: 21, TotalTokens: 63},
		},
	})
	svc2.OnStdoutLine(obsTurn2)
	if err := svc2.Flush(ctx); err != nil {
		t.Fatalf("svc2.Flush turn2 (same-minute pre-cutoff shard overwrite): %v", err)
	}

	// 4b. Cross minute boundary so rebuilt svc2 wakes its owner loop, then send Step 2 of pre-disable Turn 1B;
	//     it MUST NOT merge pre-cutoff Step 1!
	ch.advance(65 * time.Second)
	prep1BStep2, err := svc2.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrContinued, RawClientThreadUUID: thrContinued,
			TurnID: prep1B.PoolDecision.TurnID, RootTurnID: prep1B.PoolDecision.RootTurnID,
			IsToolContinuation: true, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-post-enable"},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("svc2.PrepareRequest turn1B step2: %v", err)
	}
	durStep2 := int64(55)
	obs1BStep2, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		AccountID:       acctID,
		Status:          200,
		ThreadID:        prep1BStep2.PoolDecision.ThreadID,
		LogicalThreadID: thrContinued,
		TurnID:          prep1B.PoolDecision.TurnID,
		ResponseID:      "resp_1b_step2_done",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &durStep2},
		ObsPayloadWire: ObsPayloadWire{
			ObservedTools: []ObservedToolCall{{Kind: "command", CallID: "call_post_continued_step2", Name: "exec_command"}},
			Usage:         &simstate.UsageObservation{InputTokens: 77, OutputTokens: 33, TotalTokens: 110},
		},
	})
	svc2.OnStdoutLine(obs1BStep2)

	if err := svc2.Flush(ctx); err != nil {
		t.Fatalf("svc2.Flush step2: %v", err)
	}
	ch.advance(2 * time.Minute)
	svc2.TriggerOwnerTick(ctx)

	// 5. Verify analytics & OTLP emissions and Valkey shard cleanup.
	if _, foundPeerShard, _ := hostA.KV().Get(ctx, simstate.Namespace, kPeerShard); foundPeerShard {
		t.Fatalf("expected pre-cutoff OTLP shard %s to be silently purged from Valkey on harvest", kPeerShard)
	}

	reqs := ch.snapshotReqs()
	var sawNewTurn2, sawStep2Only, sawPostEnableOTLP bool
	for _, r := range reqs {
		bodyStr := string(r.Body)
		if strings.Contains(r.URL, "/analytics-events/events") {
			if strings.Contains(bodyStr, prep1A.PoolDecision.TurnID) ||
				strings.Contains(bodyStr, "call_pre_superseded") ||
				strings.Contains(bodyStr, "call_pre_continued_step1") ||
				strings.Contains(bodyStr, "gpt-5.1-pre-cutoff") {
				t.Fatalf("leaked pre-cutoff turn analytics after process rebuild: %s", bodyStr)
			}
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str != EventTurn {
					continue
				}
				params := ev.Get("event_params")
				switch params.Get("turn_id").Str {
				case prep2.PoolDecision.TurnID:
					sawNewTurn2 = true
					if gotIn := params.Get("input_tokens").Int(); gotIn != 42 {
						t.Fatalf("Turn 2 input_tokens = %d, want 42", gotIn)
					}
				case prep1B.PoolDecision.TurnID:
					sawStep2Only = true
					if gotReqs := params.Get("sampling_request_count").Int(); gotReqs != 1 {
						t.Fatalf("Step 2 merged pre-cutoff Step 1: sampling_request_count = %d, want 1", gotReqs)
					}
					if gotIn := params.Get("input_tokens").Int(); gotIn != 77 {
						t.Fatalf("Step 2 merged pre-cutoff Step 1 usage: input_tokens = %d, want 77", gotIn)
					}
				}
			}
		}
		if strings.Contains(r.URL, "/otlp/v1/metrics") {
			if strings.Contains(bodyStr, "gpt-5.1-pre-cutoff") || strings.Contains(bodyStr, "codex.transport.fallback_to_http") {
				t.Fatalf("leaked pre-cutoff OTLP metrics after process rebuild: %s", bodyStr)
			}
			if strings.Contains(bodyStr, "gpt-5.3-post-enable") {
				sawPostEnableOTLP = true
			}
		}
	}
	if !sawNewTurn2 {
		t.Fatal("expected post-rebuild Turn 2 codex_turn_event to be emitted")
	}
	if !sawStep2Only {
		t.Fatal("expected post-rebuild Step 2 codex_turn_event (without pre-cutoff Step 1 merge) to be emitted")
	}
	if !sawPostEnableOTLP {
		t.Fatal("expected post-rebuild OTLP metrics for gpt-5.3-post-enable to be exported")
	}
}

func TestNotifyAccountChangedPurgesResponseLineageAndWSLeasesAcrossPeers(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.baseHost
	hostB := ch.newNodeHost(t, "node-b")

	svcA := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a"})
	svcB := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b"})
	svcA.SetAnalyticsReporting(true)
	svcB.SetAnalyticsReporting(true)
	defer func() {
		_ = svcA.Shutdown(context.Background())
		_ = svcB.Shutdown(context.Background())
	}()
	ch.subscribe(svcA.BroadcastHandler())
	ch.subscribe(svcB.BroadcastHandler())

	ctx := context.Background()
	const acctID int64 = 7
	scope := simstate.FormatCallerScope(10, 20)
	thrID := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turnID := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 5)
	const (
		respA = "resp_peer_rebind_a"
		respB = "resp_peer_rebind_b"
	)

	// 1. Seed ResponseLineage + WS leases + open WS response bindings across both peer Services.
	lin := simstate.NewResponseLineage(thrID, thrID, thrID, turnID, turnID, "", "ts-peer-1", false)
	lin.CallerScope = scope
	svcA.State().PersistResponseLineage(ctx, acctID, respA, lin)
	svcB.State().PersistResponseLineage(ctx, acctID, respB, lin)

	for _, rid := range []string{respA, respB} {
		if _, prevA := svcA.PrecheckRequestFullScoped(ctx, acctID, scope, "", "", "", rid); prevA == nil {
			t.Fatalf("svcA PrecheckRequestFullScoped(%s) missed before re-bind", rid)
		}
		if _, prevB := svcB.PrecheckRequestFullScoped(ctx, acctID, scope, "", "", "", rid); prevB == nil {
			t.Fatalf("svcB PrecheckRequestFullScoped(%s) missed before re-bind", rid)
		}
	}

	_, pendA := svcA.ReserveWSConnectionBudgetForThread(ctx, acctID, thrID, 4)
	svcA.State().RegisterWSLease(ctx, acctID, "ws-conn-a", pendA, ch.clock().UnixMilli(), thrID)
	svcA.State().RecordWSResponseConn(acctID, respA, "ws-conn-a")

	_, pendB := svcB.ReserveWSConnectionBudgetForThread(ctx, acctID, thrID, 4)
	svcB.State().RegisterWSLease(ctx, acctID, "ws-conn-b", pendB, ch.clock().UnixMilli(), thrID)
	svcB.State().RecordWSResponseConn(acctID, respB, "ws-conn-b")
	_, _ = svcB.ReserveWSConnectionBudgetForThread(ctx, acctID, thrID, 4)

	if !svcA.IsResponseOnLocalOpenWS(acctID, respA) || !svcB.IsResponseOnLocalOpenWS(acctID, respB) {
		t.Fatal("expected IsResponseOnLocalOpenWS=true on both svcA and svcB before NotifyAccountChanged")
	}

	// 2. Trigger account credential/proxy re-bind on svcA; cluster broadcasts must purge svcB too.
	svcA.NotifyAccountChanged(ctx, acctID, true)

	// 3. Assert 0 resp:<acct>:* and 0 cli:ws:<acct> in backend KV and L1 on both nodes, plus cleared local WS state.
	if remResp, err := svcA.Store().ListKeysAll(ctx, simstate.KeyResponseLineageAccountPrefix(acctID), 0); err != nil || len(remResp) != 0 {
		t.Fatalf("expected 0 resp:%d:* keys in backend KV, got %v (err=%v)", acctID, remResp, err)
	}
	kWS := simstate.KeyWSLeases(acctID)
	for _, k := range []string{simstate.KeyResponseLineage(acctID, respA), simstate.KeyResponseLineage(acctID, respB), kWS} {
		if _, foundKV, _ := hostA.KV().Get(ctx, simstate.Namespace, k); foundKV {
			t.Fatalf("NotifyAccountChanged left %s in backend KV", k)
		}
		if _, warmA := svcA.Store().PeekL1(k); warmA {
			t.Fatalf("NotifyAccountChanged left %s in svcA L1", k)
		}
		if _, warmB := svcB.Store().PeekL1(k); warmB {
			t.Fatalf("NotifyAccountChanged left %s in peer svcB L1", k)
		}
	}
	for _, rid := range []string{respA, respB} {
		if _, prevA := svcA.PrecheckRequestFullScoped(ctx, acctID, scope, "", "", "", rid); prevA != nil {
			t.Fatalf("svcA PrecheckRequestFullScoped(%s) leaked after re-bind: %+v", rid, prevA)
		}
		if _, prevB := svcB.PrecheckRequestFullScoped(ctx, acctID, scope, "", "", "", rid); prevB != nil {
			t.Fatalf("svcB PrecheckRequestFullScoped(%s) leaked after re-bind: %+v", rid, prevB)
		}
	}
	if svcA.IsResponseOnLocalOpenWS(acctID, respA) || svcB.IsResponseOnLocalOpenWS(acctID, respB) {
		t.Fatal("expected IsResponseOnLocalOpenWS=false on both svcA and peer svcB after NotifyAccountChanged")
	}
	if rem := svcB.RemainingWSConnections(ctx, acctID, 4); rem != 4 {
		t.Fatalf("peer svcB RemainingWSConnections = %d, want 4", rem)
	}
	svcB.State().RenewLocalWSLeases(ctx)
	if _, foundKV, _ := hostA.KV().Get(ctx, simstate.Namespace, kWS); foundKV {
		t.Fatal("peer svcB RenewLocalWSLeases resurrected cli:ws:<acct> after NotifyAccountChanged")
	}
}

func TestNotifyAccountChangedResetsTokenMetadataBumpsRebindGenAndPurgesPeerForceStop(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.baseHost
	hostB := ch.newNodeHost(t, "node-b")

	svcA := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a"})
	svcB := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b"})
	svcA.SetAnalyticsReporting(true)
	svcB.SetAnalyticsReporting(true)
	defer func() {
		_ = svcA.Shutdown(context.Background())
		_ = svcB.Shutdown(context.Background())
	}()
	ch.subscribe(svcA.BroadcastHandler())
	ch.subscribe(svcB.BroadcastHandler())

	ctx := context.Background()
	const acctID int64 = 7
	// Account A has a recently refreshed JWT with high iat = 2_000_000_000 (preceded by tokA0 so RetiredTokenHashes is non-empty).
	tokA0 := makeJWT(1_950_000_000, 2_050_000_000)
	tokA1 := makeJWT(2_000_000_000, 2_100_000_000)
	// Account B has a valid OAuth JWT whose iat = 1_900_000_000 is OLDER than Account A's LastTokenIssuedAtSec!
	tokB := makeJWT(1_900_000_000, 1_960_000_000)
	ua := "codex-tui/0.180.0 (Mac OS 15.3.0; arm64) xterm-256color"

	thrA := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli())
	turnA := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 10)
	_, err := svcA.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrA, RawClientThreadUUID: thrA,
			TurnID: turnA, RootTurnID: turnA,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tokA0, ChatGPTAccountID: "org_acct_A",
			InstallationID: "11111111-1111-4111-8111-111111111111", PlanType: "plus",
			UserAgent: ua, Originator: "codex-tui",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest Account A initial: %v", err)
	}
	if err := svcA.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync Account A initial: %v", err)
	}
	svcA.SyncRefreshedAccountAuthWithPlan(ctx, acctID, tokA0, tokA1, "org_acct_A", "11111111-1111-4111-8111-111111111111", "", ua, "codex-tui", false, "plus")

	staleAuthA, okAuthA := svcA.auth.LoadFreshClientAuth(ctx, acctID)
	if !okAuthA || staleAuthA.AccessToken != tokA1 || staleAuthA.IssuedAtSec != 2_000_000_000 {
		t.Fatalf("expected Account A refreshed auth with iat=2000000000, got ok=%v auth=%+v", okAuthA, staleAuthA)
	}

	// Populate peer svcB with an in-flight TurnRecord, a queued AsyncSender HTTP job, and warm KeyStatsigState L1.
	thrPeer := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 20)
	turnPeer := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 25)
	_, _ = svcB.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: thrPeer, RawClientThreadUUID: thrPeer,
			TurnID: turnPeer, RootTurnID: turnPeer,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccountType: "codex", AccessToken: tokA1, ChatGPTAccountID: "org_acct_A",
			UserAgent: ua, Originator: "codex-tui",
		},
	})
	_ = svcB.WaitAsync(ctx)
	if svcB.ActiveTurnRecordCount() == 0 {
		t.Fatal("expected peer svcB to hold in-flight TurnRecord before ForceStop broadcast")
	}
	kStatsig := KeyStatsigState(acctID)
	svcA.owners.saveStatsigState(ctx, acctID, StatsigState{ProcessSessionID: "sess-old-a", Bootstrapped: true})
	if _, okL1 := svcB.Store().GetFresh(ctx, kStatsig, TTLStatsigState); !okL1 {
		t.Fatal("expected peer svcB L1 warm for KeyStatsigState before re-bind")
	}

	var peerJobDropped int
	svcB.sender.httpPool.mu.Lock()
	svcB.sender.httpPool.accounts[acctID] = &acctHTTPQueue{
		inFlight: maxPerAccountAsyncHTTP,
		queue:    []asyncHTTPJob{{onDrop: func() { peerJobDropped++ }, fn: func(context.Context) {}}},
	}
	svcB.sender.httpPool.totalActive++
	svcB.sender.httpPool.mu.Unlock()

	// 2. Re-bind slot 7 on svcA -> resets old JWT metadata, bumps RebindGeneration, and ForceStops peer svcB!
	svcA.NotifyAccountChanged(ctx, acctID, true)
	svcB.sender.httpPool.mu.Lock()
	delete(svcB.sender.httpPool.accounts, acctID)
	svcB.sender.httpPool.totalActive = 0
	svcB.sender.httpPool.mu.Unlock()

	if svcB.ActiveTurnRecordCount() != 0 {
		t.Fatalf("expected peer svcB TurnRecordStore purged on ForceStop broadcast, got %d", svcB.ActiveTurnRecordCount())
	}
	if peerJobDropped != 1 {
		t.Fatalf("expected peer svcB queued AsyncSender HTTP job drained on ForceStop broadcast, dropped=%d", peerJobDropped)
	}
	if _, warmB := svcB.Store().PeekL1(kStatsig); warmB {
		t.Fatal("expected peer svcB KeyStatsigState L1 evicted on NotifyAccountChanged")
	}
	if freshStatsig := svcB.owners.loadStatsigState(ctx, acctID, ch.clock().UnixMilli(), "direct", "ph"); freshStatsig.ProcessSessionID == "sess-old-a" {
		t.Fatal("loadStatsigState resurrected deleted old Account A ProcessSessionID")
	}

	// Even BEFORE Account B sends any request (cli:auth:7 absent and RetiredTokenHashes cleared),
	// RefreshOutboundClientAuth and IsOutboundIdentityStale MUST reject staleAuthA via RebindGeneration!
	if !svcA.auth.IsOutboundIdentityStale(ctx, acctID, staleAuthA) || !svcB.auth.IsOutboundIdentityStale(ctx, acctID, staleAuthA) {
		t.Fatal("expected IsOutboundIdentityStale=true for pre-rebind Account A snapshot before Account B activates")
	}
	if _, okRef := svcA.auth.RefreshOutboundClientAuth(ctx, acctID, staleAuthA); okRef {
		t.Fatal("RefreshOutboundClientAuth accepted pre-rebind Account A snapshot when cli:auth was empty")
	}
	if _, okRefPeer := svcB.auth.RefreshOutboundClientAuth(ctx, acctID, staleAuthA); okRefPeer {
		t.Fatal("peer RefreshOutboundClientAuth accepted pre-rebind Account A snapshot when cli:auth was empty")
	}

	// 3. Account B binds with valid JWT having older iat = 1_900_000_000 (< Account A's 2_000_000_000)
	//    and runs TWO consecutive turns within the <15s auth memo window.
	ch.mu.Lock()
	ch.reqs = nil
	ch.mu.Unlock()

	thrB := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 100)
	for i := range 2 {
		turnB := simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + int64(110+i*10))
		prepB, err := svcA.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: acctID, LogicalThreadID: thrB, RawClientThreadUUID: thrB,
				TurnID: turnB, RootTurnID: turnB,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{
				AccountType: "codex", AccessToken: tokB, ChatGPTAccountID: "org_acct_B",
				InstallationID: "22222222-2222-4222-8222-222222222222", PlanType: "pro",
				UserAgent: ua, Originator: "codex-tui",
			},
		})
		if err != nil {
			t.Fatalf("PrepareRequest Account B turn %d: %v", i+1, err)
		}
		if err := svcA.WaitAsync(ctx); err != nil {
			t.Fatalf("WaitAsync Account B prepare %d: %v", i+1, err)
		}
		savedB, okB := svcA.auth.LoadFreshClientAuth(ctx, acctID)
		if !okB || savedB.AccessToken != tokB || savedB.RebindGeneration == 0 {
			t.Fatalf("Account B older-iat JWT was falsely rejected or missing RebindGeneration: ok=%v saved=%+v", okB, savedB)
		}
		obsB, _ := json.Marshal(BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			AccountID:       acctID,
			Status:          200,
			ThreadID:        prepB.PoolDecision.ThreadID,
			LogicalThreadID: thrB,
			TurnID:          prepB.PoolDecision.TurnID,
			ResponseID:      "resp_b_" + string(rune('1'+i)),
			CompletedStatus: "completed",
		})
		svcA.OnStdoutLine(obsB)
		if err := svcA.WaitAsync(ctx); err != nil {
			t.Fatalf("WaitAsync Account B obs %d: %v", i+1, err)
		}
	}

	turnBEvents := 0
	for _, r := range ch.snapshotReqs() {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		if gjson.GetBytes(r.Body, "events.0.event_type").Str == EventTurn {
			turnBEvents++
			if r.Headers["authorization"] != "Bearer "+tokB || r.Headers["chatgpt-account-id"] != "org_acct_B" {
				t.Fatalf("unexpected Account B analytics auth headers: %+v", r.Headers)
			}
		}
	}
	if turnBEvents != 2 {
		t.Fatalf("expected both Account B turns (including <15s memo hit turn 2) to emit codex_turn_event, got %d", turnBEvents)
	}
}
