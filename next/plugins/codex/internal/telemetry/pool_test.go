package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPoolUUIDv7PassthroughOverflowBorrowAndSubagentLineage(t *testing.T) {
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	curNow := now
	eng := NewEngine(EngineConfig{
		Clock: func() time.Time { return curNow },
	})
	defer func() { _ = eng.Shutdown(context.Background()) }()
	ctx := context.Background()

	clientThread := MintUUIDv7WithMinTs(curNow.UnixMilli() - 5000)
	clientTurns := make([]string, 6)
	for i := range clientTurns {
		clientTurns[i] = MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(i*10))
	}

	// 1. Canonical client UUIDv7 with free slot passes through UNCHANGED with root_turn_id == turn_id!
	out0, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              clientTurns[0],
		RootTurnID:          clientTurns[0],
		SessionPoolSize:     4,
		SessionTTLMinutes:   240,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn 0: %v", err)
	}
	if out0.CrossAccountFailover {
		t.Fatal("first account binding must not report CrossAccountFailover")
	}
	if out0.PoolDecision.ThreadID != clientThread {
		t.Fatalf("ThreadID = %q, want passthrough %q", out0.PoolDecision.ThreadID, clientThread)
	}
	if out0.PoolDecision.TurnID != clientTurns[0] || out0.PoolDecision.RootTurnID != clientTurns[0] {
		t.Fatalf("Turn 0 = (turn=%q, root=%q), want exact %q", out0.PoolDecision.TurnID, out0.PoolDecision.RootTurnID, clientTurns[0])
	}

	// Tool continuation of Turn 0 reuses the exact slot without taking another slot.
	out0Cont, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              clientTurns[0],
		RootTurnID:          clientTurns[0],
		IsToolContinuation:  true,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("PrepareRequest turn 0 continuation: %v", err)
	}
	if out0Cont.PoolDecision.TurnID != clientTurns[0] || out0Cont.PoolDecision.TurnSlotNew {
		t.Fatalf("continuation allocated new turn slot: %+v", out0Cont.PoolDecision)
	}

	// Prewarm & memory requests are exempt from RootTurnPool slots.
	for _, exempt := range []PrepareInput{
		{
			AccountID:       101,
			LogicalThreadID: clientThread,
			IsPrewarm:       true,
			RequestKind:     "prewarm",
			SessionPoolSize: 4,
			TurnPoolSize:    5,
		},
		{
			AccountID:       101,
			LogicalThreadID: clientThread,
			TurnID:          MintUUIDv7WithMinTs(curNow.UnixMilli() + 99),
			RequestKind:     "memory",
			SessionPoolSize: 4,
			TurnPoolSize:    5,
		},
	} {
		if _, err := eng.PrepareRequest(ctx, exempt); err != nil {
			t.Fatalf("exempt request: %v", err)
		}
	}

	// Turns 1..4 fill the remaining 4 slots of the 5-slot RootTurnPool, each preserving client UUIDv7.
	for i := 1; i < 5; i++ {
		res, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:           101,
			LogicalThreadID:     clientThread,
			RawClientThreadUUID: clientThread,
			TurnID:              clientTurns[i],
			RootTurnID:          clientTurns[i],
			SessionPoolSize:     4,
			TurnPoolSize:        5,
			TurnTTLMinutes:      10,
		})
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		if res.PoolDecision.TurnID != clientTurns[i] || res.PoolDecision.RootTurnID != clientTurns[i] {
			t.Fatalf("turn %d did not preserve canonical UUIDv7: %+v", i, res.PoolDecision)
		}
	}

	// Turn 5 (6th root turn inside 10m window) overflows and borrows an existing root_turn_id (turn_id != root_turn_id).
	curNow = curNow.Add(2 * time.Minute)
	out5, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              clientTurns[5],
		RootTurnID:          clientTurns[5],
		SessionPoolSize:     4,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("overflow turn 5: %v", err)
	}
	if !out5.PoolDecision.TurnBorrowed || out5.PoolDecision.RootTurnID == out5.PoolDecision.TurnID {
		t.Fatalf("expected overflow borrow with turn_id != root_turn_id, got %+v", out5.PoolDecision)
	}

	// Subagent child & grandchild spawned under overflow Turn 5 resolve parent_turn_id via turn_id_map!
	childThread := MintUUIDv7WithMinTs(curNow.UnixMilli() + 500)
	childRawTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 600)
	childOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     childThread,
		RawClientThreadUUID: childThread,
		ParentThreadID:      clientThread,
		TurnID:              childRawTurn,
		RootTurnID:          clientTurns[5],
		ParentTurnID:        clientTurns[5],
		IsSubagent:          true,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("child subagent: %v", err)
	}
	if childOut.PoolDecision.RootTurnID != out5.PoolDecision.RootTurnID {
		t.Fatalf("child RootTurnID = %q, want %q", childOut.PoolDecision.RootTurnID, out5.PoolDecision.RootTurnID)
	}
	if childOut.PoolDecision.ParentTurnID != out5.PoolDecision.TurnID {
		t.Fatalf("child ParentTurnID = %q, want mapped parent %q", childOut.PoolDecision.ParentTurnID, out5.PoolDecision.TurnID)
	}

	grandChildThread := MintUUIDv7WithMinTs(curNow.UnixMilli() + 700)
	grandChildTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 800)
	grandOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     grandChildThread,
		RawClientThreadUUID: grandChildThread,
		ParentThreadID:      childThread,
		TurnID:              grandChildTurn,
		RootTurnID:          clientTurns[5],
		ParentTurnID:        childRawTurn,
		IsSubagent:          true,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("grandchild subagent: %v", err)
	}
	if grandOut.PoolDecision.ParentTurnID != childOut.PoolDecision.TurnID {
		t.Fatalf("grandchild ParentTurnID = %q, want child turn %q", grandOut.PoolDecision.ParentTurnID, childOut.PoolDecision.TurnID)
	}

	// Fixed 10m window MUST expire on schedule even after borrow at t+2m!
	curNow = now.Add(10*time.Minute + time.Second)
	freshTurn := MintUUIDv7WithMinTs(curNow.UnixMilli())
	afterWindow, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              freshTurn,
		RootTurnID:          freshTurn,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("after 10m fixed window: %v", err)
	}
	if afterWindow.PoolDecision.TurnBorrowed || afterWindow.PoolDecision.TurnID != freshTurn {
		t.Fatalf("fixed 10m turn window should have expired and admitted freshTurn directly: %+v", afterWindow.PoolDecision)
	}

	// Cross-account failover check: Account 202 receiving Account 101's canonical clientThread
	// gets CrossAccountFailover = true, mints an isolated ThreadID/TurnID, and does NOT overwrite Account 101!
	failoverOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           202,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              freshTurn,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("failover Account 202: %v", err)
	}
	if !failoverOut.CrossAccountFailover {
		t.Fatal("expected CrossAccountFailover = true on Account 202")
	}
	if failoverOut.PoolDecision.ThreadID == clientThread || failoverOut.PoolDecision.TurnID == freshTurn {
		t.Fatalf("Account 202 must not reuse Account 101 raw UUIDv7 on failover: %+v", failoverOut.PoolDecision)
	}

	// Account 101 still owns clientThread (CrossAccountFailover == false)!
	backTo101, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           101,
		LogicalThreadID:     clientThread,
		RawClientThreadUUID: clientThread,
		TurnID:              freshTurn,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("back to Account 101: %v", err)
	}
	if backTo101.CrossAccountFailover {
		t.Fatal("Account 101 ownership must not have been overwritten by Account 202")
	}

	// Non-UUID rawThreadID must NEVER touch thr:owner or trigger false failover.
	for _, nonUUID := range []string{"chatcmpl-12345", "not-a-uuid", fmt.Sprintf(" %s ", clientThread)} {
		res, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:           202,
			LogicalThreadID:     "logical-non-uuid",
			RawClientThreadUUID: nonUUID,
			SessionPoolSize:     0,
			TurnPoolSize:        0,
		})
		if err != nil {
			t.Fatalf("nonUUID %q: %v", nonUUID, err)
		}
		if res.CrossAccountFailover {
			t.Fatalf("non-canonical UUID %q must not trigger CrossAccountFailover", nonUUID)
		}
	}
}

func TestSixConcurrentSessionsSharingFourSlotsIsolateThreadMeta(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	eng := NewEngine(EngineConfig{
		Clock: func() time.Time { return curNow },
	})
	defer func() { _ = eng.Shutdown(context.Background()) }()

	const acctID int64 = 301
	logicalThreads := make([]string, 6)
	firstTurns := make([]string, 6)
	finalThreads := make([]string, 6)

	for i := range 6 {
		logicalThreads[i] = MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(i*10))
		firstTurns[i] = MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(100+i*10))
		out, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:           acctID,
			LogicalThreadID:     logicalThreads[i],
			RawClientThreadUUID: logicalThreads[i],
			RawClientTurnID:     firstTurns[i],
			TurnID:              firstTurns[i],
			RootTurnID:          firstTurns[i],
			ActiveTurnAnchor:    fmt.Sprintf("anchor-s%d-t1", i),
			UserTurnDigests:     []string{fmt.Sprintf("dig-s%d-u1", i)},
			SessionPoolSize:     4,
			SessionTTLMinutes:   240,
			TurnPoolSize:        10,
			TurnTTLMinutes:      10,
		})
		if err != nil {
			t.Fatalf("session %d PrepareRequest: %v", i, err)
		}
		finalThreads[i] = out.PoolDecision.ThreadID
		curNow = curNow.Add(time.Millisecond)
	}

	// Session 0 and Session 4 MUST share the exact same outbound SessionSlot[0] (LRU overflow),
	// and Session 1 and Session 5 MUST share SessionSlot[1].
	if finalThreads[4] != finalThreads[0] {
		t.Fatalf("session 4 expected to borrow session 0 slot %q, got %q", finalThreads[0], finalThreads[4])
	}
	if finalThreads[5] != finalThreads[1] {
		t.Fatalf("session 5 expected to borrow session 1 slot %q, got %q", finalThreads[1], finalThreads[5])
	}

	// Deliver distinct sticky TurnState & PendingTurn tool-call observations for ALL 6 sessions
	// (intentionally omitting logical_thread_id on session 4 to also prove turn-record correlation!).
	for i := range 6 {
		obsPayload := map[string]any{
			"kind":                   "turn_done",
			"transport":              "http",
			"url":                    "https://chatgpt.com/backend-api/codex/responses",
			"status":                 200,
			"account_id":             acctID,
			"thread_id":              finalThreads[i],
			"turn_id":                firstTurns[i],
			"turn_state":             fmt.Sprintf("ts-sticky-s%d", i),
			"completed_status":       "completed",
			"has_pending_tool_calls": true,
			"duration_ms":            100 + i*10,
		}
		if i != 4 {
			obsPayload["logical_thread_id"] = logicalThreads[i]
		}
		line, _ := json.Marshal(obsPayload)
		eng.OnStdoutLine(line)
	}
	if err := eng.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Interleave tool continuations on Session 0 and Session 4 (sharing finalThreads[0]) with synthesized turn UUIDs:
	// each MUST recover its own ReplayTurnState, LastTurnID, TurnEpochs, and PendingTurn without overwriting the other!
	for _, idx := range []int{0, 4, 1, 5} {
		shiftedSynthTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(500+idx))
		cont, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:             acctID,
			LogicalThreadID:       logicalThreads[idx],
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                shiftedSynthTurn,
			ActiveTurnAnchor:      fmt.Sprintf("anchor-s%d-t1", idx),
			UserTurnDigests:       []string{fmt.Sprintf("dig-s%d-u1", idx)},
			IsToolContinuation:    true,
			SessionPoolSize:       4,
			TurnPoolSize:          10,
		})
		if err != nil {
			t.Fatalf("session %d continuation: %v", idx, err)
		}
		wantTS := fmt.Sprintf("ts-sticky-s%d", idx)
		if cont.ReplayTurnState != wantTS {
			t.Fatalf("session %d ReplayTurnState = %q, want %q", idx, cont.ReplayTurnState, wantTS)
		}
		if cont.PoolDecision.TurnID != firstTurns[idx] {
			t.Fatalf("session %d LastTurnID = %q, want isolated %q", idx, cont.PoolDecision.TurnID, firstTurns[idx])
		}
		if len(cont.TurnHistory) != 1 || cont.TurnHistory[0] != firstTurns[idx] {
			t.Fatalf("session %d TurnHistory = %v, want [%s]", idx, cont.TurnHistory, firstTurns[idx])
		}
	}

	// Start Round 2 on Session 4: Session 0's Round 1 TurnEpochs and TurnState MUST remain untouched!
	turn4Round2 := MintUUIDv7WithMinTs(curNow.UnixMilli() + 900)
	r2Out4, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		LogicalThreadID:     logicalThreads[4],
		RawClientThreadUUID: logicalThreads[4],
		RawClientTurnID:     turn4Round2,
		TurnID:              turn4Round2,
		RootTurnID:          turn4Round2,
		ActiveTurnAnchor:    "anchor-s4-t2",
		UserTurnDigests:     []string{"dig-s4-u1", "dig-s4-u2"},
		SessionPoolSize:     4,
		TurnPoolSize:        10,
	})
	if err != nil {
		t.Fatalf("session 4 round 2: %v", err)
	}
	if len(r2Out4.TurnHistory) != 2 || r2Out4.TurnHistory[0] != firstTurns[4] || r2Out4.TurnHistory[1] != turn4Round2 {
		t.Fatalf("session 4 round 2 TurnHistory = %v, want [%s %s]", r2Out4.TurnHistory, firstTurns[4], turn4Round2)
	}

	cont0Again, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:          acctID,
		LogicalThreadID:    logicalThreads[0],
		TurnID:             firstTurns[0],
		ActiveTurnAnchor:   "anchor-s0-t1",
		UserTurnDigests:    []string{"dig-s0-u1"},
		IsToolContinuation: true,
		SessionPoolSize:    4,
		TurnPoolSize:       10,
	})
	if err != nil {
		t.Fatalf("session 0 continuation after session 4 round 2: %v", err)
	}
	if cont0Again.ReplayTurnState != "ts-sticky-s0" || len(cont0Again.TurnHistory) != 1 || cont0Again.TurnHistory[0] != firstTurns[0] {
		t.Fatalf("session 0 ThreadMeta polluted by session 4: ts=%q hist=%v", cont0Again.ReplayTurnState, cont0Again.TurnHistory)
	}
}

func TestPreferBorrowNeverProducesSelfParentThreadAcrossPoolSizes(t *testing.T) {
	ctx := context.Background()
	for _, sessionPoolSize := range []int{0, 1, 4} {
		t.Run(fmt.Sprintf("session_pool_%d", sessionPoolSize), func(t *testing.T) {
			curNow := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
			eng := NewEngine(EngineConfig{
				Clock: func() time.Time { return curNow },
			})
			defer func() { _ = eng.Shutdown(context.Background()) }()

			acctID := int64(400 + sessionPoolSize)
			mainThread := MintUUIDv7WithMinTs(curNow.UnixMilli())
			mainTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 10)

			// Seed an active RootTurnSlot on mainThread.
			mainOut, err := eng.PrepareRequest(ctx, PrepareInput{
				AccountID:           acctID,
				LogicalThreadID:     mainThread,
				RawClientThreadUUID: mainThread,
				RawClientTurnID:     mainTurn,
				TurnID:              mainTurn,
				RootTurnID:          mainTurn,
				SessionPoolSize:     sessionPoolSize,
				TurnPoolSize:        5,
				TurnTTLMinutes:      10,
			})
			if err != nil {
				t.Fatalf("seed main turn: %v", err)
			}

			// Issue PreferBorrow calls both with same logical thread and distinct logical thread, plus repeat L1 hits.
			for callIdx, auxThr := range []string{mainThread, mainThread, MintUUIDv7WithMinTs(curNow.UnixMilli() + 50)} {
				auxOut, err := eng.PrepareRequest(ctx, PrepareInput{
					AccountID:             acctID,
					LogicalThreadID:       auxThr,
					SynthesizedThreadUUID: true,
					SynthesizedTurnUUID:   true,
					PreferBorrow:          true,
					TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(100+callIdx)),
					SessionPoolSize:       sessionPoolSize,
					TurnPoolSize:          5,
					TurnTTLMinutes:        10,
				})
				if err != nil {
					t.Fatalf("PreferBorrow call %d: %v", callIdx, err)
				}
				if !auxOut.PoolDecision.TurnBorrowed || auxOut.PoolDecision.RootTurnID != mainOut.PoolDecision.RootTurnID {
					t.Fatalf("call %d expected to borrow active RootTurnID %q, got %+v", callIdx, mainOut.PoolDecision.RootTurnID, auxOut.PoolDecision)
				}
				if auxOut.PoolDecision.ParentThreadID == "" {
					t.Fatalf("call %d expected non-empty ParentThreadID when borrowing active turn slot", callIdx)
				}
				if auxOut.PoolDecision.ThreadID == auxOut.PoolDecision.ParentThreadID {
					t.Fatalf("call %d produced forbidden self-parent ThreadID == ParentThreadID == %q (SessionPoolSize=%d)",
						callIdx, auxOut.PoolDecision.ThreadID, sessionPoolSize)
				}
			}

			// Also verify after the 10m fixed turn window expires (with no turn ID / thr-keyed aux route),
			// PreferBorrow never resurrects a stale ParentThreadID equal to ThreadID!
			curNow = curNow.Add(11 * time.Minute)
			postExpiry, err := eng.PrepareRequest(ctx, PrepareInput{
				AccountID:       acctID,
				LogicalThreadID: mainThread,
				PreferBorrow:    true,
				SessionPoolSize: sessionPoolSize,
				TurnPoolSize:    5,
				TurnTTLMinutes:  10,
			})
			if err != nil {
				t.Fatalf("post-expiry PreferBorrow: %v", err)
			}
			if postExpiry.PoolDecision.ParentThreadID != "" &&
				postExpiry.PoolDecision.ThreadID == postExpiry.PoolDecision.ParentThreadID {
				t.Fatalf("post-expiry PreferBorrow produced ThreadID == ParentThreadID == %q", postExpiry.PoolDecision.ThreadID)
			}
		})
	}
}

func TestTurnIDMapZeroRedundancyThreeLevelGrandchildWithoutRootAndYear2099Clamp(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	eng := NewEngine(EngineConfig{
		Clock: func() time.Time { return curNow },
	})
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// 1. Normal 1..5 native UUIDv7 turns write ZERO entries into AccountPoolState.TurnIDMap,
	// AND 3-level Root -> Child -> Grandchild (where Grandchild omits RootTurnID) inherits exact RootTurnID!
	const acctNative int64 = 501
	rootThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	var turn0 string
	for i := range 5 {
		tid := MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(10+i*10))
		if i == 0 {
			turn0 = tid
		}
		out, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:           acctNative,
			LogicalThreadID:     rootThr,
			RawClientThreadUUID: rootThr,
			RawClientTurnID:     tid,
			TurnID:              tid,
			RootTurnID:          tid,
			SessionPoolSize:     4,
			TurnPoolSize:        5,
			TurnTTLMinutes:      10,
		})
		if err != nil {
			t.Fatalf("native turn %d: %v", i, err)
		}
		if len(out.PoolDecision.TurnIDMap) != 0 {
			t.Fatalf("native passthrough turn %d wrote redundant TurnIDMap entries: %+v", i, out.PoolDecision.TurnIDMap)
		}
	}

	childThr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 200)
	childTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 210)
	childOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctNative,
		LogicalThreadID:     childThr,
		RawClientThreadUUID: childThr,
		ParentThreadID:      rootThr,
		RawClientTurnID:     childTurn,
		TurnID:              childTurn,
		RootTurnID:          turn0,
		ParentTurnID:        turn0,
		IsSubagent:          true,
		Subagent:            "collab_spawn",
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("native child subagent: %v", err)
	}
	if childOut.PoolDecision.RootTurnID != turn0 || childOut.PoolDecision.ParentTurnID != turn0 || childOut.PoolDecision.TurnID != childTurn {
		t.Fatalf("native child lineage mismatch: got %+v, want root=%s parent=%s turn=%s", childOut.PoolDecision, turn0, turn0, childTurn)
	}
	if len(childOut.PoolDecision.TurnIDMap) != 0 {
		t.Fatalf("native child passthrough wrote redundant TurnIDMap: %+v", childOut.PoolDecision.TurnIDMap)
	}

	// Grandchild OMITS RootTurnID ("") -> must still inherit turn0 via ParentTurnID / ParentThreadID lineage!
	grandThr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 300)
	grandTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 310)
	grandOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctNative,
		LogicalThreadID:     grandThr,
		RawClientThreadUUID: grandThr,
		ParentThreadID:      childThr,
		RawClientTurnID:     grandTurn,
		TurnID:              grandTurn,
		RootTurnID:          "", // OMITTED by grandchild!
		ParentTurnID:        childTurn,
		IsSubagent:          true,
		Subagent:            "collab_spawn",
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("native grandchild subagent: %v", err)
	}
	if grandOut.PoolDecision.RootTurnID != turn0 {
		t.Fatalf("grandchild (with empty RootTurnID) RootTurnID = %q, want inherited root %q", grandOut.PoolDecision.RootTurnID, turn0)
	}
	if grandOut.PoolDecision.ParentTurnID != childTurn {
		t.Fatalf("grandchild ParentTurnID = %q, want %q", grandOut.PoolDecision.ParentTurnID, childTurn)
	}
	if len(grandOut.PoolDecision.TurnIDMap) != 0 {
		t.Fatalf("native grandchild passthrough wrote redundant TurnIDMap: %+v", grandOut.PoolDecision.TurnIDMap)
	}

	// 2. Stateless synthesized turn_id requests (SynthesizedTurnUUID=true, RawClientTurnID="") write 0 TurnIDMap entries even across 8 overflow turns!
	const acctStateless int64 = 502
	statelessThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	for i := range 8 {
		synthTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(500+i*10))
		out, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:             acctStateless,
			LogicalThreadID:       statelessThr,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			RawClientTurnID:       "",
			TurnID:                synthTurn,
			SessionPoolSize:       4,
			TurnPoolSize:          5,
			TurnTTLMinutes:        10,
		})
		if err != nil {
			t.Fatalf("stateless turn %d: %v", i, err)
		}
		if len(out.PoolDecision.TurnIDMap) != 0 {
			t.Fatalf("stateless synthesized turn %d polluted TurnIDMap: %+v", i, out.PoolDecision.TurnIDMap)
		}
	}

	// 3. Year-2099 (>+5m future) client UUIDv7 is rejected from passthrough, rewritten in TurnIDMap,
	// and NEVER poisons SessionLastTs or TurnLastTs (subsequent normal 2026 UUIDv7 still passes through verbatim!).
	const acctFuture int64 = 503
	ts2099 := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	futureThread := MintUUIDv7WithMinTs(ts2099)
	futureTurn := MintUUIDv7WithMinTs(ts2099 + 100)

	futOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctFuture,
		LogicalThreadID:     futureThread,
		RawClientThreadUUID: futureThread,
		RawClientTurnID:     futureTurn,
		TurnID:              futureTurn,
		RootTurnID:          futureTurn,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("future 2099 PrepareRequest: %v", err)
	}
	if futOut.PoolDecision.ThreadID == futureThread || futOut.PoolDecision.TurnID == futureTurn {
		t.Fatalf("year-2099 UUIDv7 must NOT pass through: %+v", futOut.PoolDecision)
	}
	if UUIDv7TimestampMs(futOut.PoolDecision.ThreadID) > curNow.UnixMilli()+maxFutureUUIDv7SkewMs ||
		UUIDv7TimestampMs(futOut.PoolDecision.TurnID) > curNow.UnixMilli()+maxFutureUUIDv7SkewMs {
		t.Fatalf("minted replacement UUIDv7 was poisoned by year-2099 clock: %+v", futOut.PoolDecision)
	}
	if mapped, ok := futOut.PoolDecision.LookupTurnID(futureTurn); !ok || mapped != futOut.PoolDecision.TurnID {
		t.Fatalf("explicit rewritten future turn_id missing from TurnIDMap: got (%q, %v), want %q", mapped, ok, futOut.PoolDecision.TurnID)
	}

	// Also verify 3-level Root (rewritten 2099) -> Child (rewritten 2099) -> Grandchild (omits RootTurnID)!
	futureChildTurn := MintUUIDv7WithMinTs(ts2099 + 200)
	futChild, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:       acctFuture,
		LogicalThreadID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 20),
		ParentThreadID:  futureThread,
		RawClientTurnID: futureChildTurn,
		TurnID:          futureChildTurn,
		RootTurnID:      futureTurn,
		ParentTurnID:    futureTurn,
		IsSubagent:      true,
		SessionPoolSize: 4,
		TurnPoolSize:    5,
	})
	if err != nil {
		t.Fatalf("future child: %v", err)
	}
	futGrand, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:       acctFuture,
		LogicalThreadID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 30),
		ParentThreadID:  futChild.PoolDecision.ThreadID,
		RawClientTurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 40),
		TurnID:          MintUUIDv7WithMinTs(curNow.UnixMilli() + 40),
		RootTurnID:      "", // Omitted!
		ParentTurnID:    futureChildTurn,
		IsSubagent:      true,
		SessionPoolSize: 4,
		TurnPoolSize:    5,
	})
	if err != nil {
		t.Fatalf("future grandchild: %v", err)
	}
	if futGrand.PoolDecision.RootTurnID != futOut.PoolDecision.RootTurnID ||
		futGrand.PoolDecision.ParentTurnID != futChild.PoolDecision.TurnID {
		t.Fatalf("rewritten 3-level grandchild lineage mismatch: got %+v, want root=%s parent=%s",
			futGrand.PoolDecision, futOut.PoolDecision.RootTurnID, futChild.PoolDecision.TurnID)
	}

	// Prove monotonic clock was NOT locked at 2099: a normal 2026 client UUIDv7 right after passes through unchanged!
	normal2026Thr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 1000)
	normal2026Turn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 1050)
	normalOut, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctFuture,
		LogicalThreadID:     normal2026Thr,
		RawClientThreadUUID: normal2026Thr,
		RawClientTurnID:     normal2026Turn,
		TurnID:              normal2026Turn,
		RootTurnID:          normal2026Turn,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("subsequent normal 2026 PrepareRequest: %v", err)
	}
	if normalOut.PoolDecision.ThreadID != normal2026Thr || normalOut.PoolDecision.TurnID != normal2026Turn {
		t.Fatalf("monotonic clock was poisoned by 2099 input; normal 2026 UUIDv7 failed passthrough: %+v", normalOut.PoolDecision)
	}
}

func TestPoolExplicitSubagentPoolSize1PrewarmTurnPool0AndMultiStepStability(t *testing.T) {
	now := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	eng := NewEngine(EngineConfig{
		Clock: func() time.Time { return now },
	})
	defer func() { _ = eng.Shutdown(context.Background()) }()

	ctx := context.Background()
	for idx, sessSize := range []int{0, 1} {
		acctID := int64(820 + idx)
		parentThr := MintUUIDv7WithMinTs(now.UnixMilli() + 10)
		parentTurn := MintUUIDv7WithMinTs(now.UnixMilli() + 20)
		childLogicalThr := MintUUIDv7WithMinTs(now.UnixMilli() + 30)
		childTurn := MintUUIDv7WithMinTs(now.UnixMilli() + 40)

		rootOut, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:           acctID,
			LogicalThreadID:     parentThr,
			RawClientThreadUUID: parentThr,
			RawClientTurnID:     parentTurn,
			TurnID:              parentTurn,
			RootTurnID:          parentTurn,
			SessionPoolSize:     sessSize,
			TurnPoolSize:        5,
		})
		if err != nil {
			t.Fatalf("sessSize=%d root: %v", sessSize, err)
		}

		// 1. Prewarm early return must still enforce ThreadID != ParentThreadID!
		preOut, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:       acctID,
			LogicalThreadID: childLogicalThr,
			ParentThreadID:  parentThr,
			IsSubagent:      true,
			IsPrewarm:       true,
			RequestKind:     "prewarm",
			SessionPoolSize: sessSize,
			TurnPoolSize:    5,
		})
		if err != nil {
			t.Fatalf("sessSize=%d subagent prewarm: %v", sessSize, err)
		}
		if preOut.PoolDecision.ThreadID == "" || strings.EqualFold(preOut.PoolDecision.ThreadID, preOut.PoolDecision.ParentThreadID) {
			t.Fatalf("sessSize=%d subagent prewarm self-parented: %+v", sessSize, preOut.PoolDecision)
		}

		// 2. TurnPoolSize == 0 early return must also enforce ThreadID != ParentThreadID even if LogicalThreadID == ParentThreadID!
		tp0Out, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:       acctID,
			LogicalThreadID: parentThr,
			ParentThreadID:  parentThr,
			RawClientTurnID: childTurn,
			TurnID:          childTurn,
			RootTurnID:      rootOut.PoolDecision.RootTurnID,
			ParentTurnID:    rootOut.PoolDecision.TurnID,
			IsSubagent:      true,
			SessionPoolSize: sessSize,
			TurnPoolSize:    0,
		})
		if err != nil {
			t.Fatalf("sessSize=%d subagent TurnPoolSize=0: %v", sessSize, err)
		}
		if tp0Out.PoolDecision.ThreadID == "" || strings.EqualFold(tp0Out.PoolDecision.ThreadID, tp0Out.PoolDecision.ParentThreadID) {
			t.Fatalf("sessSize=%d subagent TurnPoolSize=0 self-parented: %+v", sessSize, tp0Out.PoolDecision)
		}

		// 3. Multi-step tool continuation on SessionPoolSize=0/1 must reuse the exact same distinct child ThreadID!
		step1, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:       acctID,
			LogicalThreadID: childLogicalThr,
			ParentThreadID:  parentThr,
			RawClientTurnID: childTurn,
			TurnID:          childTurn,
			RootTurnID:      parentTurn,
			ParentTurnID:    parentTurn,
			IsSubagent:      true,
			SessionPoolSize: sessSize,
			TurnPoolSize:    5,
		})
		if err != nil {
			t.Fatalf("sessSize=%d subagent step1: %v", sessSize, err)
		}
		step2, err := eng.PrepareRequest(ctx, PrepareInput{
			AccountID:          acctID,
			LogicalThreadID:    childLogicalThr,
			ParentThreadID:     parentThr,
			RawClientTurnID:    childTurn,
			TurnID:             childTurn,
			RootTurnID:         parentTurn,
			ParentTurnID:       parentTurn,
			IsSubagent:         true,
			IsToolContinuation: true,
			SessionPoolSize:    sessSize,
			TurnPoolSize:       5,
		})
		if err != nil {
			t.Fatalf("sessSize=%d subagent step2: %v", sessSize, err)
		}
		if step1.PoolDecision.ThreadID != preOut.PoolDecision.ThreadID || step2.PoolDecision.ThreadID != step1.PoolDecision.ThreadID {
			t.Fatalf("sessSize=%d subagent ThreadID drifted across prewarm/step1/step2: pre=%s step1=%s step2=%s",
				sessSize, preOut.PoolDecision.ThreadID, step1.PoolDecision.ThreadID, step2.PoolDecision.ThreadID)
		}
	}
}
