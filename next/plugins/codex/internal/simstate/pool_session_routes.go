package simstate

import (
	"cmp"
	"strings"
)

func (s *AccountPoolState) hasLiveSessionRoute(logicalID, avoidID string, poolSize int, nowMs int64) bool {
	if logicalID == "" || len(s.SessionRoutes) == 0 {
		return false
	}
	r, ok := s.SessionRoutes[logicalID]
	if !ok {
		return false
	}
	if r.SlotIdx == -1 {
		return r.ID != "" && (avoidID == "" || !strings.EqualFold(r.ID, avoidID)) && nowMs < r.ExpiresAtMs
	}
	if r.SlotIdx < 0 || r.SlotIdx >= min(poolSize, len(s.SessionSlots)) {
		return false
	}
	sl := s.SessionSlots[r.SlotIdx]
	if sl == nil || sl.ID != r.ID || (avoidID != "" && strings.EqualFold(sl.ID, avoidID)) {
		return false
	}
	return nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs
}

func (s *AccountPoolState) lookupLiveRouteThreadID(logicalID, avoidID string, poolSize int, nowMs int64) string {
	if !s.hasLiveSessionRoute(logicalID, avoidID, poolSize, nowMs) {
		return ""
	}
	return s.SessionRoutes[logicalID].ID
}

func (s *AccountPoolState) resolveExistingParentThread(parentLogical string, poolSize int, nowMs int64) string {
	if parentLogical == "" {
		return ""
	}
	if s.hasLiveSessionRoute(parentLogical, "", poolSize, nowMs) {
		return s.SessionRoutes[parentLogical].ID
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, parentLogical) && nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs {
			return sl.ID
		}
	}
	if s.hasLiveSessionRoute("sub_thr:"+parentLogical, "", 0, nowMs) {
		return s.SessionRoutes["sub_thr:"+parentLogical].ID
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, parentLogical) && nowMs < r.ExpiresAtMs {
			return r.ID
		}
	}
	return ""
}

func (s *AccountPoolState) threadSubagentDepth(threadID string) int {
	if threadID == "" {
		return 0
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			return max(r.Depth, 1)
		}
	}
	return 0
}

func (s *AccountPoolState) activeCrossThreadBorrowParent(p PoolResolveParams) string {
	if p.Cfg.TurnPoolSize <= 0 || p.isTurnPoolExempt() {
		return ""
	}
	tk := p.effectiveTurnRouteKey()
	if tk == "" {
		return ""
	}
	if r, ok := s.TurnRoutes[tk]; ok && p.NowMs < r.ExpiresAtMs && r.ParentThreadID != "" {
		return r.ParentThreadID
	}
	return ""
}

func (s *AccountPoolState) assignBorrowedOverflowSession(
	p PoolResolveParams,
	thrLogical, parentSlotID string,
	ttlMs int64,
	decision *PoolDecision,
	dirty *bool,
) string {
	decision.SessionPooled = p.Cfg.SessionPoolSize > 0
	decision.ParentThreadID = parentSlotID
	decision.BorrowedSubagent = "collab_spawn"
	childDepth := s.threadSubagentDepth(parentSlotID) + 1
	decision.SubagentDepth = childDepth
	subKey := "sub_thr:" + cmp.Or(thrLogical, p.TurnID, "sub")
	cID, cNew, cReused, cChanged := s.resolveNonSlotThreadWithDepth(
		subKey, "", false, parentSlotID, 0, childDepth, ttlMs, p.NowMs,
	)
	decision.ThreadID, decision.SessionSlotNew, decision.SessionReused = cID, cNew, cReused
	decision.SessionID = formatNonSlotSessionID(p.LogicalSessionID, thrLogical, decision.ThreadID)
	*dirty = *dirty || cChanged
	return parentSlotID
}

func (s *AccountPoolState) preferredInFlightOverflowParent(logicalID, avoidID string, nowMs int64) string {
	if logicalID == "" {
		return ""
	}
	lin, ok := s.RootLineage[strings.ToLower(strings.TrimSpace(logicalID))]
	if !ok || nowMs >= lin.ExpiresAtMs || lin.SlotIdx < 0 || lin.SlotIdx >= len(s.TurnSlots) {
		return ""
	}
	tsl := s.TurnSlots[lin.SlotIdx]
	if tsl == nil || nowMs >= tsl.ExpiresAtMs || tsl.OwnerSession == "" || (avoidID != "" && strings.EqualFold(tsl.OwnerSession, avoidID)) {
		return ""
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, tsl.OwnerSession) && nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs {
			return sl.ID
		}
	}
	return ""
}
