package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

func TestH2InFlightConcurrentTurn1CollisionNeverClobbersActiveSlot(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-h2"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 910
	const sharedLogical = "shared-turn1-logical"
	detTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() - 50)

	// Stream 1 starts Turn 1 and stays actively in-flight.
	s1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       sharedLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                detTurn,
		ActiveTurnAnchor:      "uturn:0:hello",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			UserTurnDigests: []string{"deadbeef01234567"},
		},
	})
	if err != nil {
		t.Fatalf("stream 1: %v", err)
	}
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, sharedLogical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		meta.TurnState = "ts-stream1-active"
		meta.PendingTurn = &PendingTurnAggregate{PendingTurnMeta: PendingTurnMeta{TurnID: s1.PoolDecision.TurnID, ThreadID: s1.PoolDecision.ThreadID}}
		return true
	})

	// Stream 2 arrives 5ms later with identical Turn-1 opening prompt while Stream 1 is still streaming!
	curNow = curNow.Add(5 * time.Millisecond)
	s2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       sharedLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                detTurn,
		ActiveTurnAnchor:      "uturn:0:hello",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			UserTurnDigests: []string{"deadbeef01234567"},
		},
	})
	if err != nil {
		t.Fatalf("stream 2: %v", err)
	}
	if !s2.PoolDecision.CollisionForked || s2.PoolDecision.ThreadID == s1.PoolDecision.ThreadID ||
		s2.PoolDecision.TurnID == s1.PoolDecision.TurnID || s2.Meta.LogicalThreadID == sharedLogical {
		t.Fatalf("concurrent Turn 1 clobbered active Stream 1 slot:\ns1=%+v\ns2=%+v (meta2=%+v)",
			s1.PoolDecision, s2.PoolDecision, s2.Meta)
	}

	// Verify Stream 1's SessionSlot[0] ActiveTurnID AND thr:meta:<acct>:<sharedLogical> remain 100% untouched!
	rawMeta, _, _ := host.KV().Get(ctx, Namespace, KeyThreadMeta(acctID, sharedLogical))
	var meta1 ThreadMeta
	_ = json.Unmarshal(rawMeta, &meta1)
	if meta1.LastFinalThreadID != s1.PoolDecision.ThreadID || meta1.LastTurnID != s1.PoolDecision.TurnID ||
		meta1.TurnState != "ts-stream1-active" || meta1.PendingTurn == nil {
		t.Fatalf("Stream 2 corrupted Stream 1 ThreadMeta: %+v", meta1)
	}

	// Complete Stream 1 -> Step 2 tool continuation replays "ts-stream1-active", Turn 1 retry & Turn 2 follow-up hit Slot 0!
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, s1.PoolDecision.ThreadID, s1.PoolDecision.TurnID)
	curNow = curNow.Add(15 * time.Millisecond)
	cont1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       sharedLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		IsToolContinuation:    true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
		ActiveTurnAnchor:      "uturn:0:hello",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			HasHistory:      true,
			UserTurnDigests: []string{"deadbeef01234567"},
		},
	})
	if err != nil || cont1.PoolDecision.ThreadID != s1.PoolDecision.ThreadID || cont1.ReplayTurnState != "ts-stream1-active" {
		t.Fatalf("Step 2 tool continuation lost Slot 0 or TurnState: dec=%+v ts=%q err=%v",
			cont1.PoolDecision, cont1.ReplayTurnState, err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, cont1.PoolDecision.ThreadID, cont1.PoolDecision.TurnID)

	curNow = curNow.Add(20 * time.Millisecond)
	retry1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       sharedLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                detTurn,
		ActiveTurnAnchor:      "uturn:0:hello",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			UserTurnDigests: []string{"deadbeef01234567"},
		},
	})
	if err != nil || retry1.PoolDecision.ThreadID != s1.PoolDecision.ThreadID || retry1.PoolDecision.CollisionForked {
		t.Fatalf("Turn 1 retry after completion failed to hit Slot 0: %+v err=%v", retry1.PoolDecision, err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, retry1.PoolDecision.ThreadID, retry1.PoolDecision.TurnID)

	curNow = curNow.Add(20 * time.Millisecond)
	turn2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       sharedLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
		ActiveTurnAnchor:      "uturn:1:followup",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			HasHistory:      true,
			UserTurnDigests: []string{"deadbeef01234567", "cafebabe76543210"},
		},
	})
	if err != nil || turn2.PoolDecision.ThreadID != s1.PoolDecision.ThreadID || turn2.PoolDecision.CollisionForked {
		t.Fatalf("Turn 2 follow-up lost Slot 0: dec=%+v err=%v", turn2.PoolDecision, err)
	}
}

func TestH2ReasoningCacheNeverFailOpenAndNonRSIDBindings(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-rs"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	// 1. ReasoningCacheChecked MUST be true on empty LogicalThreadID, AuxHelper, Probe, and Test fast-paths.
	for name, in := range map[string]PrepareInput{
		"empty_logical": {AccountID: 920, LogicalThreadID: ""},
		"zero_account":  {AccountID: 0, LogicalThreadID: "thr-zero"},
		"aux_helper":    {AccountID: 920, LogicalThreadID: "thr-aux", PreferBorrow: true},
		"probe":         {AccountID: 920, LogicalThreadID: "thr-probe", IsProbe: true},
		"test_ephem":    {AccountID: 920, LogicalThreadID: "thr-test", PrepareTurnContext: PrepareTurnContext{Ephemeral: true}},
	} {
		out, err := mgr.PrepareTurnState(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !out.ReasoningCacheChecked || out.ReasoningIDsByEncHash == nil {
			t.Fatalf("%s was fail-open: ReasoningCacheChecked=%v mapNil=%v",
				name, out.ReasoningCacheChecked, out.ReasoningIDsByEncHash == nil)
		}
	}

	// 2. Non-rs_ id_binding items (compaction, message, function_call encrypted_function_args, >192KiB empty raw_json).
	cmpFernet := "gAAAAABnCMP_BINDING_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	argFernet := "gAAAAABnARG_BINDING_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	trimmedFernet := "gAAAAABnTRIMMED_RAW_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	rsFernet := "gAAAAABnVALID_FLAKE_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	validFlake := "rs_0e88285508d70202016b0fb874000000000000000000000099"

	hCmp := codexprim.ShortSHA256Hex(cmpFernet, 16)
	hArg := codexprim.ShortSHA256Hex(argFernet, 16)
	hTrim := codexprim.ShortSHA256Hex(trimmedFernet, 16)
	hRS := codexprim.ShortSHA256Hex(rsFernet, 16)

	encodedArgsJSON, _ := json.Marshal(fmt.Sprintf(`{"tok":%q}`, argFernet))
	mgr.MergeReasoningItems(ctx, 920, "thr-bindings", []ReasoningObservedItem{
		{AnchorKind: "id_binding", Anchor: hCmp, ItemID: "cmp_001", RawJSON: fmt.Sprintf(`{"type":"compaction","encrypted_content":%q}`, cmpFernet)},
		{AnchorKind: "id_binding", Anchor: "", ItemID: "fc_001", RawJSON: fmt.Sprintf(`{"type":"function_call","arguments":%s,"encrypted_function_args":["tok"]}`, encodedArgsJSON)},
		{AnchorKind: "id_binding", Anchor: hTrim, ItemID: "1", RawJSON: ""},
		{AnchorKind: "id_binding", Anchor: hRS, ItemID: validFlake, RawJSON: ""},
	}, curNow.UnixMilli())

	out, err := mgr.PrepareTurnState(ctx, PrepareInput{AccountID: 920, LogicalThreadID: "thr-bindings"})
	if err != nil {
		t.Fatalf("PrepareTurnState: %v", err)
	}
	for _, h := range []string{hCmp, hArg, hTrim} {
		val, ok := out.ReasoningIDsByEncHash[h]
		if !ok || val != "" {
			t.Fatalf("non-rs hash %s expected present with empty value, got ok=%v val=%q", h, ok, val)
		}
	}
	if out.ReasoningIDsByEncHash[hRS] != validFlake {
		t.Fatalf("valid rs_* binding = %q, want %q", out.ReasoningIDsByEncHash[hRS], validFlake)
	}
}

func TestH2RootTurnPoolCrossThreadEvictionAndPrePoolContinuationRestore(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-p1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	// 1. [A2-P1-1] 6 independent user threads on TurnPoolSize=5: UserF evicts oldest TurnSlot cleanly
	// without grafting onto UserA's RootTurnID / ParentTurnID; UserA's tool continuation still hits TurnRoutes;
	// explicit intra-thread ParentTurnID on UserF chains within UserF's thread.
	const acctTurn int64 = 930
	var userAThr, userATurn, userFThr, userFTurn string
	for i := range 6 {
		curNow = curNow.Add(10 * time.Millisecond)
		logical := fmt.Sprintf("indep-user-%d", i)
		out, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctTurn, LogicalThreadID: logical,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
		})
		if err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
		if out.PoolDecision.TurnBorrowed || out.PoolDecision.ParentTurnID != "" ||
			out.PoolDecision.RootTurnID != out.PoolDecision.TurnID {
			t.Fatalf("user %d suffered cross-thread parent_turn_id grafting: %+v", i, out.PoolDecision)
		}
		if i == 0 {
			userAThr, userATurn = out.PoolDecision.ThreadID, out.PoolDecision.TurnID
		}
		if i == 5 {
			userFThr, userFTurn = out.PoolDecision.ThreadID, out.PoolDecision.TurnID
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctTurn, out.PoolDecision.ThreadID, out.PoolDecision.TurnID)
	}
	if userFTurn == userATurn {
		t.Fatalf("UserF TurnID collided with UserA: %s", userFTurn)
	}

	// UserA's tool continuation after TurnSlot[0] eviction AND SessionSlot[0] eviction:
	// [A2-P1-3] MUST restore userAThr & userATurn BEFORE pool resolution without evicting innocent slots!
	rawBeforeCont, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctTurn))
	var poolBefore AccountPoolState
	_ = json.Unmarshal(rawBeforeCont, &poolBefore)
	slotsBefore := make([]string, len(poolBefore.SessionSlots))
	for i, sl := range poolBefore.SessionSlots {
		if sl != nil {
			slotsBefore[i] = sl.ID
		}
	}

	curNow = curNow.Add(30 * time.Millisecond)
	contA, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctTurn, LogicalThreadID: "indep-user-0",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		IsToolContinuation: true, TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()),
		SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
	})
	if err != nil {
		t.Fatalf("UserA continuation after slot eviction: %v", err)
	}
	if contA.PoolDecision.ThreadID != userAThr || contA.PoolDecision.TurnID != userATurn ||
		contA.PoolDecision.RootTurnID != userATurn || contA.PoolDecision.ParentTurnID != "" {
		t.Fatalf("[A2-P1-3] UserA continuation drifted lineage: got=%+v wantThr=%s wantTurn=%s",
			contA.PoolDecision, userAThr, userATurn)
	}
	rawAfterCont, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctTurn))
	var poolAfter AccountPoolState
	_ = json.Unmarshal(rawAfterCont, &poolAfter)
	for i, sl := range poolAfter.SessionSlots {
		if sl == nil || sl.ID != slotsBefore[i] {
			t.Fatalf("[A2-P1-3] UserA continuation evicted innocent SessionSlot %d: before=%q after=%+v",
				i, slotsBefore[i], sl)
		}
	}

	// Explicit intra-thread ParentTurnID chaining on UserF's thread keeps intra-thread chaining.
	curNow = curNow.Add(15 * time.Millisecond)
	chainedF, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctTurn, LogicalThreadID: "indep-user-5",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		ParentTurnID: userFTurn, TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()),
		SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
	})
	if err != nil {
		t.Fatalf("UserF intra-thread chain: %v", err)
	}
	if chainedF.PoolDecision.ThreadID != userFThr || chainedF.PoolDecision.RootTurnID != userFTurn ||
		chainedF.PoolDecision.ParentTurnID != userFTurn || chainedF.PoolDecision.TurnID == userFTurn {
		t.Fatalf("intra-thread explicit ParentTurnID chaining failed: %+v (wantRoot=%s)",
			chainedF.PoolDecision, userFTurn)
	}
}
