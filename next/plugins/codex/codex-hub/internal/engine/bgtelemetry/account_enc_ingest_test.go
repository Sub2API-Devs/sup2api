package bgtelemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
)

func TestIngestAccountEncRingSubagentAuxAndRectifyEvictionCluster(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.newNodeHost(t, "node-a")
	hostB := ch.newNodeHost(t, "node-b")

	endpoints := Endpoints{
		ChatGPT:     "http://127.0.0.1:18080/backend-api",
		StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
	}
	svcA := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a", Endpoints: endpoints})
	svcB := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b", Endpoints: endpoints})
	defer func() {
		_ = svcA.Shutdown(context.Background())
		_ = svcB.Shutdown(context.Background())
	}()

	ch.mu.Lock()
	ch.subs = append(ch.subs, svcA.BroadcastHandler(), svcB.BroadcastHandler())
	ch.mu.Unlock()

	ctx := context.Background()
	const acctA int64 = 7
	const acctB int64 = 8

	subAgentMsgFernet := "gAAAAABnINGEST_SUB_MSG_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJK"
	subReasoningFernet := "gAAAAABnINGEST_SUB_RS_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKL"
	auxCompactFernet := "gAAAAABnINGEST_AUX_CMP_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJK"
	subRSID := "rs_0e88285508d70202016b0fb8740000000000000000000002bb"

	hSubMsg := codexprim.ShortSHA256Hex(subAgentMsgFernet, 16)
	hSubRS := codexprim.ShortSHA256Hex(subReasoningFernet, 16)
	hAuxCmp := codexprim.ShortSHA256Hex(auxCompactFernet, 16)

	// Warm Node A's L1 account ring so OnStdoutLine also exercises RecordAccountEncHashesL1Fast.
	_, _ = svcA.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:       acctA,
			LogicalThreadID: "parent-thread-B",
			TurnID:          simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli()),
		},
	})

	// 1. Subagent thread-A completes on Node A emitting agent_message + reasoning encrypted items.
	obsSubagent, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       acctA,
		ThreadID:        "subagent-thread-A",
		LogicalThreadID: "subagent-thread-A",
		TurnID:          "subagent-turn-1",
		ResponseID:      "resp_" + "a1b2c3d4e5f60718293a4b5c6d7e8f90",
		CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorIDBinding,
					ItemID:     "amsg_sub_01",
					RawJSON:    fmt.Sprintf(`{"id":"amsg_sub_01","type":"agent_message","content":[{"type":"output_text","text":"subagent report"},{"type":"encrypted_content","encrypted_content":%q}]}`, subAgentMsgFernet),
				},
				{
					AnchorKind: simstate.ReasoningAnchorCallDirect,
					Anchor:     "call_sub_01",
					ItemID:     subRSID,
					RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, subRSID, subReasoningFernet),
				},
			},
		},
	})
	svcA.OnStdoutLine(obsSubagent)

	// 2. Auxiliary turn (isAux == true, empty LogicalThreadID/ThreadID!) completes on Node A:
	//    MUST register encrypted hash in cli:enc:7 while NEVER writing to parent-thread-B's thr:rs ([P0] F-02)!
	obsAux, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       acctA,
		RequestKind:     "aux_helper",
		AuxHelper:       true,
		CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorIDBinding,
					ItemID:     "cmp_aux_01",
					RawJSON:    fmt.Sprintf(`{"id":"cmp_aux_01","type":"compaction","encrypted_content":%q}`, auxCompactFernet),
				},
			},
		},
	})
	svcA.OnStdoutLine(obsAux)
	if err := svcA.WaitAsync(ctx); err != nil {
		t.Fatalf("svcA.WaitAsync: %v", err)
	}

	// Verify [P0] F-02: parent-thread-B's thr:rs was NOT touched in L1 or KV by subagent-thread-A or aux_helper,
	// while ReasoningIDMapL1 merges account-wide hotEnc / cli:enc:7 ([P1-1]).
	if _, okL1 := svcA.store.PeekL1(simstate.KeyReasoningCache(acctA, "parent-thread-B")); okL1 {
		t.Fatal("[P0] F-02 violation: parent-thread-B L1 thr:rs polluted by subagent/aux")
	}
	if _, foundKV, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyReasoningCache(acctA, "parent-thread-B")); foundKV {
		t.Fatal("[P0] F-02 violation: parent-thread-B KV thr:rs polluted by subagent/aux")
	}
	if mergedL1 := svcA.stateMgr.ReasoningIDMapL1(acctA, "parent-thread-B"); mergedL1[hSubRS] != subRSID {
		t.Fatalf("ReasoningIDMapL1 missing account-wide subagent rs_* ID: %+v", mergedL1)
	}

	// 3. Parent thread-B on peer Node B sees all 3 account-wide encrypted hashes in PrepareOutput.ReasoningIDsByEncHash!
	outParent, err := svcB.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             acctA,
			LogicalThreadID:       "parent-thread-B",
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 25),
			PrepareTurnContext: simstate.PrepareTurnContext{
				PresentReasoningEncHashes: []string{hSubMsg, hSubRS, hAuxCmp},
			},
		},
	})
	if err != nil {
		t.Fatalf("svcB parent PrepareRequest: %v", err)
	}
	if val, ok := outParent.ReasoningIDsByEncHash[hSubMsg]; !ok || val != "" {
		t.Fatalf("parent missing subagent agent_message hash: ok=%v val=%q", ok, val)
	}
	if val, ok := outParent.ReasoningIDsByEncHash[hAuxCmp]; !ok || val != "" {
		t.Fatalf("parent missing aux compaction hash: ok=%v val=%q", ok, val)
	}
	if outParent.ReasoningIDsByEncHash[hSubRS] != subRSID {
		t.Fatalf("parent subagent reasoning rs_* ID = %q, want %q", outParent.ReasoningIDsByEncHash[hSubRS], subRSID)
	}

	// 4. Different account acctB MUST NOT trust acctA's encrypted tokens!
	outAcctB, err := svcB.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             acctB,
			LogicalThreadID:       "parent-thread-B",
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 30),
			PrepareTurnContext: simstate.PrepareTurnContext{
				PresentReasoningEncHashes: []string{hSubMsg, hSubRS, hAuxCmp},
			},
		},
	})
	if err != nil {
		t.Fatalf("svcB acctB PrepareRequest: %v", err)
	}
	if len(outAcctB.ReasoningIDsByEncHash) != 0 {
		t.Fatalf("acctB must not trust acctA hashes: %+v", outAcctB.ReasoningIDsByEncHash)
	}

	// 5. RectifiedEncHashes observation on Node A evicts bad hash from cli:enc:7 across cluster!
	obsRectified, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       acctA,
		ThreadID:        "parent-thread-B",
		LogicalThreadID: "parent-thread-B",
		TurnID:          "parent-turn-rectify",
		CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			RectifiedEncHashes: []string{hSubMsg},
		},
	})
	svcA.OnStdoutLine(obsRectified)
	if err := svcA.WaitAsync(ctx); err != nil {
		t.Fatalf("svcA.WaitAsync after rectify: %v", err)
	}

	outAfterRectify, err := svcB.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             acctA,
			LogicalThreadID:       "parent-thread-B",
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 40),
			PrepareTurnContext: simstate.PrepareTurnContext{
				PresentReasoningEncHashes: []string{hAuxCmp},
			},
		},
	})
	if err != nil {
		t.Fatalf("svcB PrepareRequest after rectify: %v", err)
	}
	if _, stillHas := outAfterRectify.ReasoningIDsByEncHash[hSubMsg]; stillHas {
		t.Fatal("rectified hSubMsg must be evicted from cli:enc:7 across cluster")
	}
	if _, hasAux := outAfterRectify.ReasoningIDsByEncHash[hAuxCmp]; !hasAux {
		t.Fatal("unrectified hAuxCmp must remain in cli:enc:7")
	}
}

func TestMidStreamEncItemsColdL1InstantVisibilityShutdownDrainAndAccountPurge(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.newNodeHost(t, "node-enc-a")
	hostB := ch.newNodeHost(t, "node-enc-b")

	endpoints := Endpoints{
		ChatGPT:     "http://127.0.0.1:18080/backend-api",
		StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
	}
	svcA := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-enc-a", Endpoints: endpoints})
	svcB := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-enc-b", Endpoints: endpoints})
	defer func() {
		_ = svcA.Shutdown(context.Background())
		_ = svcB.Shutdown(context.Background())
	}()

	ch.mu.Lock()
	ch.subs = append(ch.subs, svcA.BroadcastHandler(), svcB.BroadcastHandler())
	ch.mu.Unlock()

	ctx := context.Background()
	const acct int64 = 99

	spawnMsgFernet := "gAAAAABnMIDSTREAM_SPAWN_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJK"
	streamRSFernet := "gAAAAABnMIDSTREAM_RS____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJK"
	streamRSID := "rs_0e88285508d70202016b0fb8740000000000000000000009aa"
	hSpawn := codexprim.ShortSHA256Hex(spawnMsgFernet, 16)
	hStreamRS := codexprim.ShortSHA256Hex(streamRSFernet, 16)

	// 1. Cold L1 on svcA (NO prior PrepareRequest!): parent stream emits mid-stream enc_items on output_item.done!
	lineEncItems, _ := json.Marshal(BridgeWireObservation{
		Kind:      ObsKindEncItems,
		AccountID: acct,
		ObsPayloadWire: ObsPayloadWire{
			EncItems: []simstate.ReasoningIDBinding{
				{EncHash: hSpawn},
				{EncHash: hStreamRS, ItemID: streamRSID},
			},
		},
	})
	svcA.OnStdoutLine(lineEncItems)

	// WITHOUT WaitAsync: spawned subagent on svcA MUST immediately trust hSpawn & hStreamRS in 0ms!
	outImmediate, err := svcA.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             acct,
			LogicalThreadID:       "subagent-immediate-thr",
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli()),
			PrepareTurnContext: simstate.PrepareTurnContext{
				PresentReasoningEncHashes: []string{hSpawn, hStreamRS},
			},
		},
	})
	if err != nil {
		t.Fatalf("immediate subagent PrepareRequest: %v", err)
	}
	if val, ok := outImmediate.ReasoningIDsByEncHash[hSpawn]; !ok || val != "" {
		t.Fatalf("0ms mid-stream hSpawn missing before WaitAsync: ok=%v val=%q", ok, val)
	}
	if outImmediate.ReasoningIDsByEncHash[hStreamRS] != streamRSID {
		t.Fatalf("0ms mid-stream hStreamRS = %q, want %q", outImmediate.ReasoningIDsByEncHash[hStreamRS], streamRSID)
	}

	// 2. After WaitAsync, durable Valkey CAS & broadcast make peer svcB trust both hashes too!
	if err := svcA.WaitAsync(ctx); err != nil {
		t.Fatalf("svcA.WaitAsync: %v", err)
	}
	outPeerB, err := svcB.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             acct,
			LogicalThreadID:       "subagent-peer-thr",
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 10),
			PrepareTurnContext: simstate.PrepareTurnContext{
				PresentReasoningEncHashes: []string{hSpawn, hStreamRS},
			},
		},
	})
	if err != nil {
		t.Fatalf("svcB PrepareRequest: %v", err)
	}
	if _, ok := outPeerB.ReasoningIDsByEncHash[hSpawn]; !ok {
		t.Fatal("peer svcB missing durable enc_items hSpawn")
	}
	if outPeerB.ReasoningIDsByEncHash[hStreamRS] != streamRSID {
		t.Fatalf("peer svcB hStreamRS = %q, want %q", outPeerB.ReasoningIDsByEncHash[hStreamRS], streamRSID)
	}

	// 3. Shutdown drain persists queued ObsKindEncItems via RecordAccountEncBindings!
	drainFernet := "gAAAAABnDRAIN_ENC_ITEM_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKL"
	hDrain := codexprim.ShortSHA256Hex(drainFernet, 16)
	svcA.ingest.stageDrainedObservationOnShutdown(ctx, BridgeWireObservation{
		Kind:      ObsKindEncItems,
		AccountID: acct,
		ObsPayloadWire: ObsPayloadWire{
			EncItems: []simstate.ReasoningIDBinding{{EncHash: hDrain}},
		},
	})
	rawAfterDrain, foundDrain, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyAccountEncRing(acct))
	if !foundDrain || len(rawAfterDrain) == 0 {
		t.Fatal("expected cli:enc:99 present after stageDrainedObservationOnShutdown")
	}
	var ringAfterDrain simstate.AccountEncRing
	if err := json.Unmarshal(rawAfterDrain, &ringAfterDrain); err != nil || ringAfterDrain.IDMap()[hDrain] != "" {
		t.Fatalf("shutdown drain did not persist enc_items binding: err=%v map=%+v", err, ringAfterDrain.IDMap())
	}
	if _, ok := ringAfterDrain.IDMap()[hDrain]; !ok {
		t.Fatal("hDrain missing from ringAfterDrain")
	}

	// 4. NotifyAccountChanged(credentialOrProxyChanged=true) purges cli:enc:99 + hot overlay across cluster!
	svcA.NotifyAccountChanged(ctx, acct, true)
	for name, svc := range map[string]*Service{"svcA": svcA, "svcB": svcB} {
		outPurged, perr := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID:             acct,
				LogicalThreadID:       "post-purge-thr",
				SynthesizedThreadUUID: true,
				SynthesizedTurnUUID:   true,
				TurnID:                simstate.MintUUIDv7WithMinTs(ch.clock().UnixMilli() + 20),
				PrepareTurnContext: simstate.PrepareTurnContext{
					PresentReasoningEncHashes: []string{hSpawn, hStreamRS, hDrain},
				},
			},
		})
		if perr != nil {
			t.Fatalf("%s PrepareRequest after purge: %v", name, perr)
		}
		if len(outPurged.ReasoningIDsByEncHash) != 0 {
			t.Fatalf("%s retained stale encrypted hashes after NotifyAccountChanged purge: %+v", name, outPurged.ReasoningIDsByEncHash)
		}
	}
}
