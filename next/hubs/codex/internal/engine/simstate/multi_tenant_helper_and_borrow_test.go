package simstate

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestHelperTurnCallerScopeIsolationAndFullPoolBorrowZeroMutation(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-iso"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 701
	scopeA := FormatCallerScope(101, 11)
	scopeB := FormatCallerScope(202, 22)

	// 1. HelperTurn is isolated by CallerScope: Tenant A and Tenant B auxiliary calls never share a HelperTurn or aux_thr route.
	auxA1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "shared-helper-seed",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:      MintUUIDv7WithMinTs(curNow.UnixMilli()),
		RequestKind: "thread_title", ThreadSource: "thread_title", PreferBorrow: true,
		SessionPoolSize: 4, TurnPoolSize: 4, TurnTTLMinutes: 10,
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeA},
	})
	if err != nil {
		t.Fatalf("auxA1: %v", err)
	}
	curNow = curNow.Add(10 * time.Millisecond)
	auxB1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "shared-helper-seed",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:      MintUUIDv7WithMinTs(curNow.UnixMilli()),
		RequestKind: "thread_title", ThreadSource: "thread_title", PreferBorrow: true,
		SessionPoolSize: 4, TurnPoolSize: 4, TurnTTLMinutes: 10,
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeB},
	})
	if err != nil {
		t.Fatalf("auxB1: %v", err)
	}
	if auxA1.PoolDecision.TurnID == auxB1.PoolDecision.TurnID ||
		auxA1.PoolDecision.RootTurnID == auxB1.PoolDecision.RootTurnID ||
		auxA1.PoolDecision.ThreadID == auxB1.PoolDecision.ThreadID {
		t.Fatalf("HelperTurn or aux thread leaked across CallerScopes: A=%+v B=%+v", auxA1.PoolDecision, auxB1.PoolDecision)
	}

	// Same CallerScope A reuses its own active HelperTurn cleanly.
	curNow = curNow.Add(10 * time.Millisecond)
	auxA2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "shared-helper-seed",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:      MintUUIDv7WithMinTs(curNow.UnixMilli()),
		RequestKind: "thread_title", ThreadSource: "thread_title", PreferBorrow: true,
		SessionPoolSize: 4, TurnPoolSize: 4, TurnTTLMinutes: 10,
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeA},
	})
	if err != nil {
		t.Fatalf("auxA2: %v", err)
	}
	if auxA2.PoolDecision.RootTurnID != auxA1.PoolDecision.RootTurnID ||
		auxA2.PoolDecision.ThreadID != auxA1.PoolDecision.ThreadID {
		t.Fatalf("same CallerScope A failed to reuse its own HelperTurn: A1=%+v A2=%+v", auxA1.PoolDecision, auxA2.PoolDecision)
	}

	// 2. When all TurnSlots are occupied by Tenant A's active root turns, Tenant C's overflow borrow
	//    (both auxiliary helper and subagent) MUST NOT overwrite Tenant A's LastTurnID or OwnerSession!
	const fullAcctID int64 = 702
	scopeC := FormatCallerScope(303, 33)
	var slotATurns [2]PoolDecision
	for i := range 2 {
		curNow = curNow.Add(15 * time.Millisecond)
		logical := "tenant-a-root-" + string(rune('0'+i))
		outA, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: fullAcctID, LogicalThreadID: logical,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), ActiveTurnAnchor: "anc-" + logical,
			SessionPoolSize: 4, TurnPoolSize: 2, TurnTTLMinutes: 10,
			PrepareTurnContext: PrepareTurnContext{CallerScope: scopeA},
		})
		if err != nil {
			t.Fatalf("tenant A root %d: %v", i, err)
		}
		slotATurns[i] = outA.PoolDecision
	}

	rawBefore, _, _ := host.KV().Get(ctx, Namespace, KeyPool(fullAcctID))
	var beforePool AccountPoolState
	if err := json.Unmarshal(rawBefore, &beforePool); err != nil {
		t.Fatal(err)
	}
	origLastTurn0 := beforePool.TurnSlots[0].LastTurnID
	origOwner0 := beforePool.TurnSlots[0].OwnerSession
	origLastTurn1 := beforePool.TurnSlots[1].LastTurnID
	origOwner1 := beforePool.TurnSlots[1].OwnerSession

	// Tenant C sends an auxiliary helper request and a subagent request against the full 2-slot pool.
	curNow = curNow.Add(20 * time.Millisecond)
	_, err = mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: fullAcctID, LogicalThreadID: "tenant-c-aux",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:      MintUUIDv7WithMinTs(curNow.UnixMilli()),
		RequestKind: "thread_title", ThreadSource: "thread_title", PreferBorrow: true,
		SessionPoolSize: 4, TurnPoolSize: 2, TurnTTLMinutes: 10,
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeC},
	})
	if err != nil {
		t.Fatalf("tenant C overflow aux: %v", err)
	}

	curNow = curNow.Add(20 * time.Millisecond)
	_, err = mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: fullAcctID, LogicalThreadID: "tenant-c-sub",
		ParentThreadID:        MintUUIDv7WithMinTs(curNow.UnixMilli() - 5),
		IsSubagent:            true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID:          MintUUIDv7WithMinTs(curNow.UnixMilli()),
		SessionPoolSize: 4, TurnPoolSize: 2, TurnTTLMinutes: 10,
		PrepareTurnContext: PrepareTurnContext{CallerScope: scopeC, Subagent: "collab_spawn"},
	})
	if err != nil {
		t.Fatalf("tenant C overflow subagent: %v", err)
	}

	rawAfter, _, _ := host.KV().Get(ctx, Namespace, KeyPool(fullAcctID))
	var afterPool AccountPoolState
	if err := json.Unmarshal(rawAfter, &afterPool); err != nil {
		t.Fatal(err)
	}
	if afterPool.TurnSlots[0].LastTurnID != origLastTurn0 || afterPool.TurnSlots[0].OwnerSession != origOwner0 ||
		afterPool.TurnSlots[1].LastTurnID != origLastTurn1 || afterPool.TurnSlots[1].OwnerSession != origOwner1 {
		t.Fatalf("cross-tenant overflow borrow mutated Tenant A's active TurnSlots!\nbefore: [%+v, %+v]\nafter:  [%+v, %+v]\nslotATurns=%+v",
			beforePool.TurnSlots[0], beforePool.TurnSlots[1],
			afterPool.TurnSlots[0], afterPool.TurnSlots[1], slotATurns)
	}
}
