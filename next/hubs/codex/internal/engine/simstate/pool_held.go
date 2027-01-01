package simstate

import (
	"cmp"
	"strings"
)

// HeldThread is the thread an open WebSocket committed upstream in its handshake
// headers. Requests on that connection keep it: they never allocate a slot of
// their own, whatever their body would resolve to.
type HeldThread struct {
	ThreadID       string
	SessionID      string
	ParentThreadID string
}

// keeps reports whether threadID may be used under h: any thread when nothing is held.
func (h *HeldThread) keeps(threadID string) bool {
	return h == nil || strings.EqualFold(h.ThreadID, strings.TrimSpace(threadID))
}

// assignHeldSession resolves the session of a request to the thread its connection
// holds and returns the thread's parent.
func (s *AccountPoolState) assignHeldSession(p PoolResolveParams, decision *PoolDecision, dirty *bool) (pooledParent string) {
	h := p.Held
	decision.SessionPooled = p.Cfg.SessionPoolSize > 0
	decision.ThreadID, decision.SessionID = h.ThreadID, cmp.Or(h.SessionID, h.ThreadID)
	decision.ParentThreadID = h.ParentThreadID
	decision.SessionReused = true
	*dirty = s.keepThreadAlive(p, h.ThreadID) || *dirty
	decision.SubagentDepth = s.threadSubagentDepth(h.ThreadID)
	return h.ParentThreadID
}

// keepThreadAlive renews the slot of threadID, or seats the thread again when the
// slot was evicted while its connection stayed open.
func (s *AccountPoolState) keepThreadAlive(p PoolResolveParams, threadID string) bool {
	changed := s.expireDeadSessionSlots(p.NowMs)
	for idx, sl := range s.SessionSlots {
		if sl == nil || !strings.EqualFold(sl.ID, threadID) {
			continue
		}
		s.SessionSeq++
		route := SessionRoute{SlotIdx: idx, ID: sl.ID}
		_, _, renewed := s.tryHitExistingRouteEntry(sl.BoundLogical, "", route, s.SessionSeq, p.Cfg.SessionTTL.Milliseconds(), p.NowMs)
		return changed || renewed
	}
	return s.rebindEvictedContinuationThread(p, threadID) || changed
}
