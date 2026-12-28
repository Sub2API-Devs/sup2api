package simstate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestFormatCallerScopeAndResponseLineageIsolation(t *testing.T) {
	if got := FormatCallerScope(0, 0); got != "" {
		t.Fatalf("FormatCallerScope(0, 0) = %q, want empty", got)
	}
	if got := FormatCallerScope(-5, 0); got != "" {
		t.Fatalf("FormatCallerScope(-5, 0) = %q, want empty", got)
	}
	scopeA := FormatCallerScope(101, 501)
	scopeB := FormatCallerScope(202, 602)
	if scopeA != "u:101:k:501" || scopeB != "u:202:k:602" {
		t.Fatalf("unexpected formatted caller scopes: %q / %q", scopeA, scopeB)
	}

	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-scope"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 33
	thrA := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turnA := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)
	const respA = "resp_0123456789abcdef0123456789abcdef"

	lin := NewResponseLineage(thrA, thrA, thrA, turnA, turnA, "", "ts-caller-a", false)
	lin.CallerScope = scopeA
	mgr.PersistResponseLineage(ctx, acctID, respA, lin)

	if _, got := mgr.PrecheckRequestFullScoped(ctx, acctID, scopeA, "", "", "", respA); got == nil || got.ThreadID != thrA {
		t.Fatalf("same-caller PrecheckRequestFullScoped unexpectedly missed: %+v", got)
	}
	if _, got := mgr.PrecheckRequestFull(ctx, acctID, "", "", "", respA); got == nil || got.ThreadID != thrA {
		t.Fatalf("unscoped PrecheckRequestFull wrapper should remain backwards-compatible, got %+v", got)
	}
	if _, got := mgr.PrecheckRequestFullScoped(ctx, acctID, scopeB, "", "", "", respA); got != nil {
		t.Fatalf("cross-caller PrecheckRequestFullScoped leaked Caller A lineage to Caller B: %+v", got)
	}

	// PrepareTurnState must also enforce CallerScope across PreviousResponseID, Guardian, and ClientPredecessorRespIDs.
	outSame, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:       acctID,
		LogicalThreadID: thrA,
		TurnID:          turnA,
		PrepareTurnContext: PrepareTurnContext{
			CallerScope:                 scopeA,
			PreviousResponseID:          respA,
			RawGuardianParentRespID:     respA,
			HasClientPredecessorRespIDs: true,
			ClientPredecessorRespIDs:    []string{respA},
		},
	})
	if err != nil {
		t.Fatalf("same-caller PrepareTurnState: %v", err)
	}
	if outSame.LookupPrevTurn == nil || !outSame.GuardianParentResponseOK || !outSame.HasPredecessorResponseIDs || len(outSame.PredecessorResponseIDs) != 1 {
		t.Fatalf("same-caller PrepareTurnState rejected valid lineage: prev=%+v guardian=%v preds=%v",
			outSame.LookupPrevTurn, outSame.GuardianParentResponseOK, outSame.PredecessorResponseIDs)
	}

	thrB := MintUUIDv7WithMinTs(curNow.UnixMilli() + 20)
	turnB := MintUUIDv7WithMinTs(curNow.UnixMilli() + 25)
	outCross, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:       acctID,
		LogicalThreadID: thrB,
		TurnID:          turnB,
		PrepareTurnContext: PrepareTurnContext{
			CallerScope:                 scopeB,
			PreviousResponseID:          respA,
			RawGuardianParentRespID:     respA,
			HasClientPredecessorRespIDs: true,
			ClientPredecessorRespIDs:    []string{respA},
		},
	})
	if err != nil {
		t.Fatalf("cross-caller PrepareTurnState: %v", err)
	}
	if outCross.LookupPrevTurn != nil || outCross.GuardianParentResponseOK || outCross.HasPredecessorResponseIDs {
		t.Fatalf("cross-caller PrepareTurnState leaked Caller A lineage: prev=%+v guardian=%v hasPreds=%v preds=%v",
			outCross.LookupPrevTurn, outCross.GuardianParentResponseOK, outCross.HasPredecessorResponseIDs, outCross.PredecessorResponseIDs)
	}
}

func TestPurgeAccountRuntimeStateDeletesThreadMetaReasoningAndInitAcrossCluster(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)

	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acct int64 = 88
	kMeta := KeyThreadMeta(acct, "thr-rebind-1")
	kRS := KeyReasoningCache(acct, "thr-rebind-1")
	kInit := KeyThreadInitAccountPrefix(acct) + "thr-rebind-1"

	metaBytes, _ := json.Marshal(ThreadMeta{
		Revision:    3,
		PendingTurn: &PendingTurnAggregate{PendingTurnMeta: PendingTurnMeta{TurnID: "turn-old", ThreadID: "thr-rebind-1"}},
		UpdatedAtMs: curNow.UnixMilli(),
	})
	_ = mgrA.Store().WriteNow(ctx,
		pluginsdk.KVItem{Key: kMeta, Value: metaBytes, TTL: TTLThreadMeta},
		pluginsdk.KVItem{Key: kRS, Value: []byte(`{"updated_at_ms":1}`), TTL: TTLReasoningCache},
		pluginsdk.KVItem{Key: kInit, Value: []byte(`{"init":true}`), TTL: TTLThreadMeta},
	)
	for _, k := range []string{kMeta, kRS, kInit} {
		if _, ok := mgrB.Store().GetFresh(ctx, k, TTLThreadMeta); !ok {
			t.Fatalf("expected peer L1 warm for %s", k)
		}
	}

	mgrA.PurgeAccountRuntimeState(ctx, acct)

	for _, k := range []string{kMeta, kRS, kInit} {
		if _, foundKV, _ := host.KV().Get(ctx, Namespace, k); foundKV {
			t.Fatalf("PurgeAccountRuntimeState left %s in backend KV", k)
		}
		if _, warmA := mgrA.Store().PeekL1(k); warmA {
			t.Fatalf("PurgeAccountRuntimeState left %s in local L1", k)
		}
		inv, _ := json.Marshal(kvstore.BroadcastMsg{
			Event:     BroadcastEventThreadStateSync,
			AccountID: acct,
			Key:       k,
		})
		if _, accepted, err := mgrB.Store().HandleBroadcast(BroadcastTopic, inv); err != nil || !accepted {
			t.Fatalf("peer HandleBroadcast invalidation for %s: accepted=%v err=%v", k, accepted, err)
		}
		if _, warmB := mgrB.Store().PeekL1(k); warmB {
			t.Fatalf("purge broadcast left %s in peer L1", k)
		}
	}
}

func TestPurgeAccountRuntimeStateDeletesResponseLineageAndWSLeasesAcrossCluster(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 19, 30, 0, 0, time.UTC)
	_, host := newTestHost(t)

	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const (
		acct      int64 = 88
		otherAcct int64 = 89
	)
	scopeA := FormatCallerScope(101, 501)
	thr1 := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turn1 := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)
	const (
		resp1     = "resp_rebind_ws_1"
		resp2     = "resp_rebind_ws_2"
		otherResp = "resp_other_acct_1"
	)

	// 1. Record ResponseLineage on acct (plus an isolated otherAcct control entry) and warm L1 on both nodes.
	lin1 := NewResponseLineage(thr1, thr1, thr1, turn1, turn1, "", "ts-rebind-1", false)
	lin1.CallerScope = scopeA
	lin2 := NewResponseLineage(thr1, thr1, thr1, turn1, turn1, "", "ts-rebind-2", false)
	lin2.CallerScope = scopeA
	mgrA.PersistResponseLineage(ctx, acct, resp1, lin1)
	mgrB.PersistResponseLineage(ctx, acct, resp2, lin2)
	mgrA.PersistResponseLineage(ctx, otherAcct, otherResp, lin1)

	for _, rid := range []string{resp1, resp2} {
		if _, prevA := mgrA.PrecheckRequestFullScoped(ctx, acct, scopeA, "", "", "", rid); prevA == nil || prevA.ThreadID != thr1 {
			t.Fatalf("mgrA PrecheckRequestFullScoped(%s) missed before purge: %+v", rid, prevA)
		}
		if _, prevB := mgrB.PrecheckRequestFullScoped(ctx, acct, scopeA, "", "", "", rid); prevB == nil || prevB.ThreadID != thr1 {
			t.Fatalf("mgrB PrecheckRequestFullScoped(%s) missed before purge: %+v", rid, prevB)
		}
	}

	// 2. Reserve WS budgets, register open WS leases, and bind responses on both nodes (+ otherAcct control).
	_, pendA := mgrA.ReserveWSConnectionBudgetForThread(ctx, acct, thr1, 4)
	mgrA.RegisterWSLease(ctx, acct, "conn-a1", pendA, curNow.UnixMilli(), thr1)
	mgrA.RecordWSResponseConn(acct, resp1, "conn-a1")
	_, _ = mgrA.ReserveWSConnectionBudgetForThread(ctx, acct, thr1, 4) // extra pending reservation on node-a

	_, pendB := mgrB.ReserveWSConnectionBudgetForThread(ctx, acct, thr1, 4)
	mgrB.RegisterWSLease(ctx, acct, "conn-b1", pendB, curNow.UnixMilli(), thr1)
	mgrB.RecordWSResponseConn(acct, resp2, "conn-b1")

	_, pendOther := mgrA.ReserveWSConnectionBudgetForThread(ctx, otherAcct, thr1, 4)
	mgrA.RegisterWSLease(ctx, otherAcct, "conn-other", pendOther, curNow.UnixMilli(), thr1)
	mgrA.RecordWSResponseConn(otherAcct, otherResp, "conn-other")

	if !mgrA.HasAnyLiveWSLease(ctx, acct, curNow.UnixMilli()) || !mgrB.HasAnyLiveWSLease(ctx, acct, curNow.UnixMilli()) {
		t.Fatal("expected live WS leases visible on both nodes before purge")
	}
	if !mgrA.IsResponseOnLocalOpenWS(acct, resp1) || !mgrB.IsResponseOnLocalOpenWS(acct, resp2) {
		t.Fatal("expected local open WS response bindings on both nodes before purge")
	}

	// 3. Purge acct on mgrA and deliver the invalidation broadcasts to peer mgrB.
	mgrA.PurgeAccountRuntimeState(ctx, acct)

	kResp1 := KeyResponseLineage(acct, resp1)
	kResp2 := KeyResponseLineage(acct, resp2)
	kWS := KeyWSLeases(acct)
	for _, ev := range []kvstore.BroadcastMsg{
		{Event: BroadcastEventThreadStateSync, AccountID: acct, Key: kResp1},
		{Event: BroadcastEventThreadStateSync, AccountID: acct, Key: kResp2},
		{Event: BroadcastEventWSLeaseSync, AccountID: acct, Key: kWS},
	} {
		raw, _ := json.Marshal(ev)
		msg, accepted, err := mgrB.Store().HandleBroadcast(BroadcastTopic, raw)
		if err != nil || !accepted {
			t.Fatalf("peer HandleBroadcast(%s) failed: accepted=%v err=%v", ev.Key, accepted, err)
		}
		if msg.Event == BroadcastEventWSLeaseSync && len(msg.Value) == 0 {
			if parsedAcct, ok := ParseAccountKeyWithPrefix(msg.Key, PrefixWSLeases); ok {
				mgrB.ClearAccountLocalWSState(parsedAcct)
			}
		}
	}

	// 4. Assert 0 resp:<acct>:* and 0 cli:ws:<acct> in backend KV and L1 on both nodes.
	if remResp, err := mgrA.Store().ListKeysAll(ctx, KeyResponseLineageAccountPrefix(acct), 0); err != nil || len(remResp) != 0 {
		t.Fatalf("expected 0 resp:%d:* keys in backend KV after purge, got %v (err=%v)", acct, remResp, err)
	}
	for _, k := range []string{kResp1, kResp2, kWS} {
		if _, foundKV, _ := host.KV().Get(ctx, Namespace, k); foundKV {
			t.Fatalf("PurgeAccountRuntimeState left %s in backend KV", k)
		}
		if _, warmA := mgrA.Store().PeekL1(k); warmA {
			t.Fatalf("PurgeAccountRuntimeState left %s in mgrA L1", k)
		}
		if _, warmB := mgrB.Store().PeekL1(k); warmB {
			t.Fatalf("purge broadcast left %s in mgrB L1", k)
		}
	}

	for _, rid := range []string{resp1, resp2} {
		if _, prevA := mgrA.PrecheckRequestFullScoped(ctx, acct, scopeA, "", "", "", rid); prevA != nil {
			t.Fatalf("mgrA PrecheckRequestFullScoped(%s) leaked purged lineage: %+v", rid, prevA)
		}
		if _, prevB := mgrB.PrecheckRequestFullScoped(ctx, acct, scopeA, "", "", "", rid); prevB != nil {
			t.Fatalf("mgrB PrecheckRequestFullScoped(%s) leaked purged lineage: %+v", rid, prevB)
		}
	}
	if mgrA.IsResponseOnLocalOpenWS(acct, resp1) || mgrB.IsResponseOnLocalOpenWS(acct, resp2) {
		t.Fatal("expected IsResponseOnLocalOpenWS=false on both nodes after account purge")
	}
	if remBudget := mgrB.RemainingWSConnections(ctx, acct, 4); remBudget != 4 {
		t.Fatalf("RemainingWSConnections after purge = %d, want 4", remBudget)
	}
	mgrA.RenewLocalWSLeases(ctx)
	mgrB.RenewLocalWSLeases(ctx)
	if _, foundKV, _ := host.KV().Get(ctx, Namespace, kWS); foundKV {
		t.Fatal("RenewLocalWSLeases resurrected cli:ws:<acct> after ClearAccountLocalWSState")
	}

	// Verify otherAcct state was untouched.
	if _, prevOther := mgrA.PrecheckRequestFullScoped(ctx, otherAcct, scopeA, "", "", "", otherResp); prevOther == nil {
		t.Fatal("PurgeAccountRuntimeState on acct 88 accidentally deleted acct 89 ResponseLineage")
	}
	if !mgrA.IsResponseOnLocalOpenWS(otherAcct, otherResp) {
		t.Fatal("PurgeAccountRuntimeState on acct 88 accidentally cleared acct 89 local WS state")
	}
}

func TestNewUserTurnClearsTurnStateOnPureImageAndRepeatedAnchor(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-ts-clear"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 41
	thrID := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turn1 := MintUUIDv7WithMinTs(curNow.UnixMilli() + 10)
	turn2 := MintUUIDv7WithMinTs(curNow.UnixMilli() + 20)
	turn3 := MintUUIDv7WithMinTs(curNow.UnixMilli() + 30)

	// Turn 1 runs with ActiveTurnAnchor "uturn:0:aaa" and records TurnState "ts-turn-1".
	out1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
		TurnID: turn1, RootTurnID: turn1, ActiveTurnAnchor: "uturn:0:aaa",
	})
	if err != nil {
		t.Fatalf("Turn 1 PrepareTurnState: %v", err)
	}
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, out1.Meta.LogicalThreadID, curNow.UnixMilli(), nil, func(cur *ThreadMeta, _ bool) bool {
		return ApplyObsFieldsToMeta(cur, "ts-turn-1", "resp_t1", false, false)
	})

	// Turn 2a: Pure-image new user turn (ActiveTurnAnchor == "", new TurnID == turn2) MUST clear meta.TurnState!
	out2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
		TurnID: turn2, RootTurnID: turn2, ActiveTurnAnchor: "",
	})
	if err != nil {
		t.Fatalf("Turn 2 PrepareTurnState: %v", err)
	}
	// Tool continuation on Turn 2 (when Turn 2 Step 1 did not emit a new turn-state) MUST NOT replay Turn 1's stale "ts-turn-1"!
	out2Cont, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
		TurnID: out2.Meta.FinalTurnID, RootTurnID: out2.Meta.FinalTurnID, IsToolContinuation: true,
	})
	if err != nil {
		t.Fatalf("Turn 2 continuation PrepareTurnState: %v", err)
	}
	if out2Cont.ReplayTurnState != "" {
		t.Fatalf("pure-image Turn 2 failed to clear Turn 1 TurnState; leaked ReplayTurnState=%q", out2Cont.ReplayTurnState)
	}

	// Record a new TurnState on Turn 2, then run Turn 3 with IDENTICAL ActiveTurnAnchor "uturn:0:aaa" and new TurnID == turn3.
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, out2.Meta.LogicalThreadID, curNow.UnixMilli(), nil, func(cur *ThreadMeta, _ bool) bool {
		return ApplyObsFieldsToMeta(cur, "ts-turn-2", "resp_t2", false, false)
	})
	out3, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
		TurnID: turn3, RootTurnID: turn3, ActiveTurnAnchor: "uturn:0:aaa",
	})
	if err != nil {
		t.Fatalf("Turn 3 PrepareTurnState: %v", err)
	}
	out3Cont, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thrID, RawClientThreadUUID: thrID,
		TurnID: out3.Meta.FinalTurnID, RootTurnID: out3.Meta.FinalTurnID, IsToolContinuation: true,
	})
	if err != nil {
		t.Fatalf("Turn 3 continuation PrepareTurnState: %v", err)
	}
	if out3Cont.ReplayTurnState != "" {
		t.Fatalf("repeated-anchor Turn 3 failed to clear Turn 2 TurnState; leaked ReplayTurnState=%q", out3Cont.ReplayTurnState)
	}
}

func TestCallerScopeIsolatesPoolTurnIDMapAndRootLineage(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 28, 21, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-pool-scope"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 52
	scopeA := FormatCallerScope(101, 501)
	scopeB := FormatCallerScope(202, 602)
	thrA := MintUUIDv7WithMinTs(curNow.UnixMilli())
	thrB := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)

	// Caller A and Caller B both send RawClientTurnID = "turn-1" on the same pooled account.
	outA, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, SessionPoolSize: 4, TurnPoolSize: 4,
		LogicalThreadID: thrA, RawClientThreadUUID: thrA,
		RawClientTurnID: "turn-1", TurnID: "turn-1", RootTurnID: "turn-1",
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeA},
	})
	if err != nil {
		t.Fatalf("Caller A PrepareTurnState: %v", err)
	}
	outB, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, SessionPoolSize: 4, TurnPoolSize: 4,
		LogicalThreadID: thrB, RawClientThreadUUID: thrB,
		RawClientTurnID: "turn-1", TurnID: "turn-1", RootTurnID: "turn-1",
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeB},
	})
	if err != nil {
		t.Fatalf("Caller B PrepareTurnState: %v", err)
	}
	if outA.PoolDecision.TurnID == "" || outB.PoolDecision.TurnID == "" || outA.PoolDecision.TurnID == outB.PoolDecision.TurnID {
		t.Fatalf("expected distinct pooled TurnIDs for Caller A and Caller B, got A=%q B=%q",
			outA.PoolDecision.TurnID, outB.PoolDecision.TurnID)
	}
	if gotB := outB.PoolDecision.TurnIDMap["turn-1"]; gotB != outB.PoolDecision.TurnID {
		t.Fatalf("Caller B TurnIDMap[\"turn-1\"] = %q, want %q (map=%v)", gotB, outB.PoolDecision.TurnID, outB.PoolDecision.TurnIDMap)
	}
	for k := range outB.PoolDecision.TurnIDMap {
		if k != "turn-1" {
			t.Fatalf("Caller B TurnIDMap leaked unexpected key %q: %v", k, outB.PoolDecision.TurnIDMap)
		}
	}

	// Caller A's subagent referencing ParentTurnID="turn-1" MUST resolve Caller A's RootTurnID & TurnIDMap (NOT Caller B's!).
	subA, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, SessionPoolSize: 4, TurnPoolSize: 4,
		IsSubagent: true, ParentTurnID: "turn-1", RootTurnID: "turn-1",
		RawClientTurnID: "sub-turn-1", TurnID: "sub-turn-1",
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeA, Subagent: "review"},
	})
	if err != nil {
		t.Fatalf("Caller A subagent PrepareTurnState: %v", err)
	}
	if subA.PoolDecision.RootTurnID != outA.PoolDecision.RootTurnID ||
		subA.PoolDecision.ParentTurnID != outA.PoolDecision.TurnID ||
		subA.PoolDecision.TurnIDMap["turn-1"] != outA.PoolDecision.TurnID {
		t.Fatalf("Caller B overwrote Caller A's TurnIDMap/RootLineage: subA=%+v wantRoot=%s wantParent=%s",
			subA.PoolDecision, outA.PoolDecision.RootTurnID, outA.PoolDecision.TurnID)
	}
}
