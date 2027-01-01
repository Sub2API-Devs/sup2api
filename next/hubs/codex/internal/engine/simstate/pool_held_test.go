package simstate

import (
	"slices"
	"testing"
	"time"
)

func heldParams(nowMs int64, size int, threadID string) PoolResolveParams {
	return PoolResolveParams{
		Cfg: NormalizePoolConfig(size, 240, 5, 10), NowMs: nowMs, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		LogicalThreadID: "conv", LogicalSessionID: threadID, TurnID: MintUUIDv7WithMinTs(nowMs), HistoryInit: "new",
		UserTurnDigests: []string{"d"}, ClaimFirstTurn: true, Held: &HeldThread{ThreadID: threadID, SessionID: threadID},
	}
}

func occupiedSlots(s *AccountPoolState) (ids []string) {
	for _, sl := range s.SessionSlots {
		if sl != nil {
			ids = append(ids, sl.ID)
		}
	}
	return ids
}

func TestHeldThreadKeepsItsSlot(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	var s AccountPoolState
	open := heldParams(now, 2, "")
	open.Held, open.LogicalSessionID = nil, ""
	handshake, _ := s.Resolve(open)

	// A frame of the turn the slot is in flight for, then one just before the slot would idle out.
	nearExpiry := now + open.Cfg.SessionTTL.Milliseconds() - 1
	for _, at := range []int64{now + 1, nearExpiry} {
		if d, _ := s.Resolve(heldParams(at, 2, handshake.ThreadID)); d.ThreadID != handshake.ThreadID || d.SessionID != handshake.SessionID || d.SessionSlotNew {
			t.Fatalf("decision = %+v, want thread %s", d, handshake.ThreadID)
		}
		if got := occupiedSlots(&s); !slices.Equal(got, []string{handshake.ThreadID}) {
			t.Fatalf("slots = %v", got)
		}
	}
	if left := s.SessionSlots[0].IdleDeadlineMs; left != nearExpiry+open.Cfg.SessionTTL.Milliseconds() {
		t.Fatalf("the slot was not renewed: idle deadline %d", left)
	}

	// An evicted thread is seated again under its own ID, without pushing anyone out.
	s.SessionSlots, s.SessionRoutes = nil, nil
	if s.CanSatisfyFromL1(heldParams(nearExpiry, 2, handshake.ThreadID)) {
		t.Fatal("an evicted thread counts as present")
	}
	s.Resolve(heldParams(nearExpiry, 2, handshake.ThreadID))
	if got := occupiedSlots(&s); !slices.Equal(got, []string{handshake.ThreadID}) {
		t.Fatalf("slots after the eviction = %v", got)
	}
}
