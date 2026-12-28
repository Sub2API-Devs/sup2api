package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

func TestTurnBoundInFlightClearingAndParentThreadTurnBorrowAffinity(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 901
	tA, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "thr-a", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 2,
	})
	if err != nil {
		t.Fatalf("thr-a turn 1: %v", err)
	}
	curNow = curNow.Add(10 * time.Millisecond)
	tB, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "thr-b", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 2,
	})
	if err != nil {
		t.Fatalf("thr-b turn 1: %v", err)
	}

	// Start turn 2 on thr-a; stale turn 1 completion MUST NOT clear thr-a's active in-flight lease!
	curNow = curNow.Add(10 * time.Millisecond)
	tA2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "thr-a", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 2,
	})
	if err != nil {
		t.Fatalf("thr-a turn 2: %v", err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, tA.PoolDecision.ThreadID, tA.PoolDecision.TurnID)
	rawPool, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctID))
	var ps AccountPoolState
	_ = json.Unmarshal(rawPool, &ps)
	if ps.SessionSlots[0].InFlightUntilMs <= curNow.UnixMilli() || ps.SessionSlots[0].ActiveTurnID != tA2.PoolDecision.TurnID {
		t.Fatalf("stale turn completion wrongly cleared newer ActiveTurnID: %+v", ps.SessionSlots[0])
	}
	// Matching turn 2 completion clears InFlightUntilMs and ActiveTurnID.
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, tA2.PoolDecision.ThreadID, tA2.PoolDecision.TurnID)
	rawPool, _, _ = host.KV().Get(ctx, Namespace, KeyPool(acctID))
	ps = AccountPoolState{}
	_ = json.Unmarshal(rawPool, &ps)
	if ps.SessionSlots[0].InFlightUntilMs != 0 || ps.SessionSlots[0].ActiveTurnID != "" {
		t.Fatalf("matching turn completion did not clear InFlightUntilMs: %+v", ps.SessionSlots[0])
	}

	// Subagent specifying ParentThreadID="thr-b" (even via resolved ThreadID when RootLineage has a fresh sub root)
	// MUST prefer borrowing thr-b's active RootTurnSlot over thr-a's!
	curNow = curNow.Add(10 * time.Millisecond)
	subB, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "sub-child-b", ParentThreadID: tB.PoolDecision.ThreadID,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsSubagent: true,
		RootTurnID: "unmapped-sub-root-b", TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()),
		SessionPoolSize: 2, TurnPoolSize: 2,
	})
	if err != nil {
		t.Fatalf("subagent on thr-b: %v", err)
	}
	if subB.PoolDecision.RootTurnID != tB.PoolDecision.RootTurnID || !subB.PoolDecision.TurnBorrowed {
		t.Fatalf("subagent with ParentThreadID=thr-b borrowed wrong RootTurnID=%q, want thr-b's %q",
			subB.PoolDecision.RootTurnID, tB.PoolDecision.RootTurnID)
	}
}

func TestPredecessorResponseIDsGuardianAndLastStepFailedUnlatch0180(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 902
	const logical = "conv-0180-lineage"
	const resp1 = "resp_11111111111111111111111111111111"
	const resp3 = "resp_333333333333333333333333333333333333333333333333"
	const respOtherThr = "resp_44444444444444444444444444444444"

	// 1. Synthesized Step 1 of new user turn -> PredecessorResponseIDs == [] (non-nil!), HasPredecessorResponseIDs == true.
	step1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), RequestKind: "turn", SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("step1: %v", err)
	}
	if !step1.HasPredecessorResponseIDs || step1.PredecessorResponseIDs == nil || len(step1.PredecessorResponseIDs) != 0 {
		t.Fatalf("step1 expected non-nil empty PredecessorResponseIDs=[], got has=%v ids=%#v",
			step1.HasPredecessorResponseIDs, step1.PredecessorResponseIDs)
	}
	if b, _ := json.Marshal(step1.PredecessorResponseIDs); string(b) != "[]" {
		t.Fatalf("step1 PredecessorResponseIDs JSON = %s, want []", b)
	}

	// Record Step 1 success with resp1 + lineage.
	mgr.PersistResponseLineage(ctx, acctID, resp1, NewResponseLineage(
		logical, step1.Meta.FinalThreadID, step1.Meta.FinalSessionID, step1.Meta.FinalTurnID,
		step1.PoolDecision.RootTurnID, "", "ts-1", false,
	))
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, logical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		return ApplyObsFieldsToMeta(meta, "ts-1", resp1, false, false)
	})

	// 2. Step 2 continuation -> PredecessorResponseIDs == [resp1].
	curNow = curNow.Add(20 * time.Millisecond)
	step2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), IsToolContinuation: true, RequestKind: "turn",
		SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil || !step2.HasPredecessorResponseIDs || !slices.Equal(step2.PredecessorResponseIDs, []string{resp1}) {
		t.Fatalf("step2 expected [%s], got has=%v ids=%v err=%v", resp1, step2.HasPredecessorResponseIDs, step2.PredecessorResponseIDs, err)
	}

	// 3. Step 2 fails -> Step 3 continuation omits PredecessorResponseIDs; then Step 3 succeeds WITHOUT turnState ("")
	// and ApplyObsFieldsToMeta MUST unlatch LastStepFailed=false so Step 4 gets [resp3]!
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, logical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		return ApplyObsFieldsToMeta(meta, "", "", true, false)
	})
	curNow = curNow.Add(20 * time.Millisecond)
	step3AfterFail, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), IsToolContinuation: true, RequestKind: "turn",
		SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil || step3AfterFail.HasPredecessorResponseIDs || step3AfterFail.PredecessorResponseIDs != nil {
		t.Fatalf("step3 after failed step2 must omit PredecessorResponseIDs, got has=%v ids=%v",
			step3AfterFail.HasPredecessorResponseIDs, step3AfterFail.PredecessorResponseIDs)
	}
	// Complete step 3 with empty turnState ("") and valid resp3 -> unlatches LastStepFailed!
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, logical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		return ApplyObsFieldsToMeta(meta, "", resp3, false, false)
	})
	curNow = curNow.Add(20 * time.Millisecond)
	step4Recovered, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), IsToolContinuation: true, RequestKind: "turn",
		SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil || !step4Recovered.HasPredecessorResponseIDs || !slices.Equal(step4Recovered.PredecessorResponseIDs, []string{resp3}) {
		t.Fatalf("step4 after LastStepFailed unlatch expected [%s], got has=%v ids=%v",
			resp3, step4Recovered.HasPredecessorResponseIDs, step4Recovered.PredecessorResponseIDs)
	}

	// 4. Explicit ClientPredecessorRespIDs & RawGuardianParentRespID validation + CrossAccountFailover stripping.
	mgr.PersistResponseLineage(ctx, acctID, respOtherThr, NewResponseLineage(
		"other-logical", "01970000-0000-7000-8000-000000000999", "01970000-0000-7000-8000-000000000999",
		MintUUIDv7WithMinTs(curNow.UnixMilli()), "", "", "", false,
	))
	validExplicit, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 5), RequestKind: "turn", SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{
			HasClientPredecessorRespIDs: true,
			ClientPredecessorRespIDs:    []string{resp1},
			RawGuardianParentRespID:     respOtherThr,
		},
	})
	if err != nil || !validExplicit.HasPredecessorResponseIDs || !slices.Equal(validExplicit.PredecessorResponseIDs, []string{resp1}) ||
		!validExplicit.GuardianParentResponseOK {
		t.Fatalf("valid explicit predecessor/guardian failed: %+v err=%v", validExplicit, err)
	}

	// Wrong-thread predecessor ID fails validation -> omitted!
	badThreadPred, _ := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 10), RequestKind: "turn", SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{
			HasClientPredecessorRespIDs: true,
			ClientPredecessorRespIDs:    []string{resp1, respOtherThr},
			RawGuardianParentRespID:     "resp_missing_000000000000000000000000",
		},
	})
	if badThreadPred.HasPredecessorResponseIDs || badThreadPred.PredecessorResponseIDs != nil || badThreadPred.GuardianParentResponseOK {
		t.Fatalf("wrong-thread predecessor or missing guardian should be rejected: %+v", badThreadPred)
	}

	// CrossAccountFailover (ForceSalted) strips both PredecessorResponseIDs and GuardianParentResponseOK!
	failoverOut, _ := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 15), RequestKind: "turn", SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{
			ForceSalted:                 true,
			HasClientPredecessorRespIDs: true,
			ClientPredecessorRespIDs:    []string{resp1},
			RawGuardianParentRespID:     resp1,
		},
	})
	if failoverOut.HasPredecessorResponseIDs || failoverOut.PredecessorResponseIDs != nil || failoverOut.GuardianParentResponseOK {
		t.Fatalf("CrossAccountFailover leaked predecessor/guardian IDs: %+v", failoverOut)
	}
}

func TestReasoningCacheCapacity64AndEvictEncHashes(t *testing.T) {
	if MaxReasoningCacheEntries != 64 || MaxReasoningCacheBytes != 48*1024 {
		t.Fatalf("unexpected reasoning cache limits: entries=%d bytes=%d", MaxReasoningCacheEntries, MaxReasoningCacheBytes)
	}
	ctx := context.Background()
	curNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acctID int64 = 903
	const logical = "long-coding-turn"
	hashes := make([]string, 50)
	obs := make([]ReasoningObservedItem, 0, 50)
	for i := range 50 {
		enc := fmt.Sprintf("gAAAAABnSTEP%03d_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV", i)
		rsID := fmt.Sprintf("rs_0e88285508d70202016b0fb874%024x", i+1)
		hashes[i] = codexprim.ShortSHA256Hex(enc, 16)
		obs = append(obs, ReasoningObservedItem{
			AnchorKind: ReasoningAnchorCallDirect,
			Anchor:     fmt.Sprintf("call_%03d", i),
			ItemID:     rsID,
			RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, rsID, enc),
		})
	}
	mgrA.MergeReasoningItems(ctx, acctID, logical, obs, curNow.UnixMilli())

	// Warm Node B L1 and verify all 50 entries (> old 24 cap!) are retained with Flake rs_* IDs.
	outBefore, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:             MintUUIDv7WithMinTs(curNow.UnixMilli()),
		PrepareTurnContext: PrepareTurnContext{PresentReasoningEncHashes: []string{hashes[0], hashes[49]}},
	})
	if err != nil {
		t.Fatalf("PrepareTurnState before evict: %v", err)
	}
	if outBefore.ReasoningIDsByEncHash[hashes[0]] == "" || outBefore.ReasoningIDsByEncHash[hashes[49]] == "" {
		t.Fatalf("early rs_* Flake ID dropped at 50 entries: h0=%q h49=%q",
			outBefore.ReasoningIDsByEncHash[hashes[0]], outBefore.ReasoningIDsByEncHash[hashes[49]])
	}

	// Evict poisoned hashes[0] and hashes[25] on Node A -> must evict both Entries and IDBindings across KV!
	mgrA.EvictReasoningEncHashes(ctx, acctID, logical, []string{hashes[0], hashes[25]})
	if idMapA := mgrA.ReasoningIDMapL1(acctID, logical); idMapA[hashes[0]] != "" || idMapA[hashes[25]] != "" || idMapA[hashes[49]] == "" {
		t.Fatalf("unexpected L1 IDMap after EvictReasoningEncHashes: h0=%q h25=%q h49=%q",
			idMapA[hashes[0]], idMapA[hashes[25]], idMapA[hashes[49]])
	}
	if _, stillHas0 := mgrA.ReasoningIDMapL1(acctID, logical)[hashes[0]]; stillHas0 {
		t.Fatal("evicted enc_hash still present as empty entry in ThreadReasoningCache.Entries")
	}

	// Also verify PendingTurnStats new fields (SamplingRetryCount, NumInputImages) serialize and Clone cleanly.
	agg := PendingTurnAggregate{
		PendingTurnMeta:  PendingTurnMeta{TurnID: "t-stats"},
		PendingTurnStats: PendingTurnStats{SamplingRequestCount: 3, SamplingRetryCount: 2, NumInputImages: 4},
	}
	cp := agg.Clone()
	rawAgg, err := json.Marshal(cp)
	if err != nil {
		t.Fatalf("marshal PendingTurnAggregate: %v", err)
	}
	var roundTrip PendingTurnAggregate
	if err := json.Unmarshal(rawAgg, &roundTrip); err != nil || roundTrip.SamplingRetryCount != 2 || roundTrip.NumInputImages != 4 {
		t.Fatalf("PendingTurnStats roundTrip mismatch: %+v (err=%v)", roundTrip, err)
	}

	// Verify >48 KiB multi-step reasoning payloads rotate cleanly below kvstore 60 KiB ceiling without freezing thr:rs!
	const heavyLogical = "heavy-reasoning-rotation"
	bigChunk := strings.Repeat("A", 2048)
	var lastHash string
	for step := range 40 {
		enc := fmt.Sprintf("gAAAAABnHEAVY_%03d_%s", step, bigChunk)
		rsID := fmt.Sprintf("rs_0e88285508d70202016b0fb899%024x", step+1)
		lastHash = codexprim.ShortSHA256Hex(enc, 16)
		mgrA.MergeReasoningItems(ctx, acctID, heavyLogical, []ReasoningObservedItem{{
			AnchorKind: ReasoningAnchorCallDirect,
			Anchor:     fmt.Sprintf("call_heavy_%03d", step),
			ItemID:     rsID,
			RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[{"type":"summary_text","text":%q}],"encrypted_content":%q}`, rsID, bigChunk, enc),
		}}, curNow.UnixMilli()+int64(step))
	}
	outHeavy, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: heavyLogical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:             MintUUIDv7WithMinTs(curNow.UnixMilli() + 100),
		PrepareTurnContext: PrepareTurnContext{PresentReasoningEncHashes: []string{lastHash}},
	})
	if err != nil {
		t.Fatalf("PrepareTurnState after heavy rotation: %v", err)
	}
	if outHeavy.ReasoningIDsByEncHash[lastHash] == "" {
		t.Fatalf("thr:rs froze under CAS value-size limit; latest hash %s missing from peer node", lastHash)
	}

	// Verify 15-minute past-skewed client TurnID does NOT pass through even when SynthesizedTurnUUID == false.
	nowMs := curNow.UnixMilli()
	skewedPastTurn := MintUUIDv7WithMinTs(nowMs - 15*60_000)
	outSkew, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "skewed-past-turn-conv",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: false,
		RawClientTurnID: skewedPastTurn, TurnID: skewedPastTurn, RootTurnID: skewedPastTurn,
		SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
	})
	if err != nil {
		t.Fatalf("PrepareTurnState skewed past turn: %v", err)
	}
	if outSkew.PoolDecision.TurnID == skewedPastTurn {
		t.Fatalf("15m past-skewed TurnID must not pass through: %s", outSkew.PoolDecision.TurnID)
	}
	if ts := UUIDv7TimestampMs(outSkew.PoolDecision.TurnID); ts < nowMs || ts > nowMs+1000 {
		t.Fatalf("re-minted TurnID timestamp %d not anchored near nowMs %d", ts, nowMs)
	}
}
