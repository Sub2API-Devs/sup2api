package simstate

import (
	"strings"
)

func evictOldestBySeenAt[V any](m map[string]V, seenAt func(V) int64) bool {
	if len(m) == 0 {
		return false
	}
	var oldestKey string
	var oldestTs int64
	first := true
	for k, v := range m {
		if ts := seenAt(v); first || ts < oldestTs {
			oldestKey, oldestTs, first = k, ts, false
		}
	}
	if first {
		return false
	}
	delete(m, oldestKey)
	return true
}

func (s *AccountPoolState) resolveNonSlotThreadWithDepth(
	routeKey, rawCandidate string, allowPassthrough bool, avoidParentID string, maxThreadTsMs int64, depth int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, changed bool) {
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	parentTs := plausibleUUIDv7TsAt(avoidParentID, nowMs)
	if routeKey != "" {
		r, ok := s.SessionRoutes[routeKey]
		if ok && r.SlotIdx == -1 && r.ID != "" && (avoidParentID == "" || !strings.EqualFold(r.ID, avoidParentID)) && nowMs < r.ExpiresAtMs {
			if (parentTs == 0 || UUIDv7TimestampMs(r.ID) >= parentTs) && (maxThreadTsMs <= 0 || UUIDv7TimestampMs(r.ID) <= maxThreadTsMs) {
				if depth > 0 && r.Depth != depth {
					r.Depth = depth
					s.SessionRoutes[routeKey] = r
					return r.ID, false, true, true
				}
				return r.ID, false, true, false
			}
		}
	}
	s.pruneSessionRoutesAt(nowMs)

	var newID string
	if allowPassthrough && isNonFutureUUIDv7At(rawCandidate, nowMs) &&
		(avoidParentID == "" || !strings.EqualFold(rawCandidate, avoidParentID)) &&
		!s.sessionSlotUsesID(rawCandidate) && UUIDv7TimestampMs(rawCandidate) >= parentTs &&
		(maxThreadTsMs <= 0 || UUIDv7TimestampMs(rawCandidate) <= maxThreadTsMs) {
		newID = strings.ToLower(strings.TrimSpace(rawCandidate))
	} else if maxThreadTsMs >= minPoolUUIDv7Ms {
		newID = MintDistinctUUIDv7(avoidParentID, maxThreadTsMs)
	} else {
		newID = MintDistinctUUIDv7(avoidParentID, max(nowMs, s.SessionLastTs+1, parentTs+1))
	}
	s.SessionLastTs = max(s.SessionLastTs, UUIDv7TimestampMs(newID))
	if routeKey != "" {
		s.SessionRoutes[routeKey] = SessionRoute{
			SlotIdx: -1, ID: newID, SeenAtMs: nowMs, ExpiresAtMs: nowMs + max(ttlMs, int64(30*60_000)), Depth: depth,
		}
	}
	return newID, true, false, true
}

func (s *AccountPoolState) canSatisfyWindowAndHistoryL1(threadID string, winNum int, histInit string) bool {
	if threadID == "" || (winNum <= 0 && histInit == "") {
		return true
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			return winNum <= sl.MaxWindowNumber && (histInit == "" || sl.HistoryInit != "")
		}
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			return winNum <= r.MaxWindowNumber && (histInit == "" || r.HistoryInit != "")
		}
	}
	return true
}

func (s *AccountPoolState) syncWindowAndHistory(threadID string, winNum int, histInit string) (int, string, bool) {
	hi := strings.TrimSpace(histInit)
	if threadID == "" {
		return max(winNum, 0), hi, false
	}
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			if winNum > sl.MaxWindowNumber {
				sl.MaxWindowNumber, changed = winNum, true
			}
			if sl.HistoryInit == "" && hi != "" {
				sl.HistoryInit, changed = hi, true
			}
			return sl.MaxWindowNumber, sl.HistoryInit, changed
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			if winNum > r.MaxWindowNumber {
				r.MaxWindowNumber, changed = winNum, true
			}
			if r.HistoryInit == "" && hi != "" {
				r.HistoryInit, changed = hi, true
			}
			if changed {
				s.SessionRoutes[k] = r
			}
			return r.MaxWindowNumber, r.HistoryInit, changed
		}
	}
	return max(winNum, 0), hi, false
}

func (s *AccountPoolState) isThreadFirstTurnClaimed(threadID string) bool {
	if threadID == "" {
		return true
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			return sl.FirstTurnClaimed
		}
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			return r.FirstTurnClaimed
		}
	}
	return true
}

func (s *AccountPoolState) touchDispatchedThread(threadID string, nowMs int64, markInFlight, claimFirstTurn bool) (bool, bool) {
	if threadID == "" {
		return false, false
	}
	var claimedFirst, changed bool
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			sl.LastSeenAtMs = max(sl.LastSeenAtMs, nowMs)
			if markInFlight {
				nextInf := nowMs + SessionSlotInFlightMs
				if sl.InFlightUntilMs == 0 || nextInf-sl.InFlightUntilMs >= 5_000 {
					sl.InFlightUntilMs, changed = nextInf, true
				} else if sl.InFlightUntilMs < nextInf {
					sl.InFlightUntilMs = nextInf
				}
			}
			if claimFirstTurn && !sl.FirstTurnClaimed {
				sl.FirstTurnClaimed, claimedFirst, changed = true, true, true
			}
			return claimedFirst, changed
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			if claimFirstTurn && !r.FirstTurnClaimed {
				r.FirstTurnClaimed = true
				s.SessionRoutes[k] = r
				return true, true
			}
			return false, false
		}
	}
	return false, false
}

// RollbackFirstTurnClaimed clears FirstTurnClaimed and InFlightUntilMs on local transport failure (status == 0).
func (s *AccountPoolState) RollbackFirstTurnClaimed(threadID string) bool {
	if threadID == "" {
		return false
	}
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) && (sl.FirstTurnClaimed || sl.InFlightUntilMs != 0) {
			sl.FirstTurnClaimed, sl.InFlightUntilMs, changed = false, 0, true
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) && r.FirstTurnClaimed {
			r.FirstTurnClaimed = false
			s.SessionRoutes[k], changed = r, true
		}
	}
	return changed
}

// ClearSlotInFlight clears the soft InFlightUntilMs lease on a SessionSlot when turn_done completes.
func (s *AccountPoolState) ClearSlotInFlight(threadID string) bool {
	if threadID == "" {
		return false
	}
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) && sl.InFlightUntilMs != 0 {
			sl.InFlightUntilMs, changed = 0, true
		}
	}
	return changed
}

func (s *AccountPoolState) sessionSlotUsesID(candidate string) bool {
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	return false
}

func (s *AccountPoolState) pruneSessionRoutesAt(nowMs int64) {
	if len(s.SessionRoutes) < maxPoolRoutesPerMap {
		return
	}
	for k, r := range s.SessionRoutes {
		if (r.SlotIdx == -1 && (r.ID == "" || (nowMs > 0 && nowMs >= r.ExpiresAtMs))) ||
			(r.SlotIdx >= 0 && (r.SlotIdx >= len(s.SessionSlots) || s.SessionSlots[r.SlotIdx] == nil || s.SessionSlots[r.SlotIdx].ID != r.ID)) {
			delete(s.SessionRoutes, k)
		}
	}
	for len(s.SessionRoutes) >= maxPoolRoutesPerMap {
		if !evictOldestBySeenAt(s.SessionRoutes, func(r SessionRoute) int64 { return r.SeenAtMs }) {
			break
		}
	}
}

func mintDistinctFromBoth(avoidA, avoidB string, minTsMs int64) string {
	cand := MintDistinctUUIDv7(avoidA, minTsMs)
	for avoidB != "" && strings.EqualFold(cand, avoidB) {
		cand = MintDistinctUUIDv7(avoidA, minTsMs+1)
	}
	return cand
}

func mintChildTurnCandidate(
	p PoolResolveParams, allowPassthrough bool, rootID, parentTurn string, minTsMs, ownerThreadTs, floorTs, nowMs int64,
) string {
	if allowPassthrough && isTurnPassthroughUUIDv7At(p.TurnID, nowMs) {
		cand := strings.ToLower(strings.TrimSpace(p.TurnID))
		aligned := AlignUUIDv7MinTs(cand, max(minTsMs, ownerThreadTs+1, UUIDv7TimestampMs(rootID)+1, UUIDv7TimestampMs(parentTurn)+1))
		if !strings.EqualFold(aligned, rootID) && (parentTurn == "" || !strings.EqualFold(aligned, parentTurn)) {
			return aligned
		}
	}
	return mintDistinctFromBoth(rootID, parentTurn, floorTs)
}

func (s *AccountPoolState) tryHitUserTurnRoute(
	p PoolResolveParams, turnKey, logicalRoot string, curSeq uint64, contExp, nowMs int64,
) (turnResolution, bool, bool) {
	if turnKey == "" {
		return turnResolution{}, false, false
	}
	route, ok := s.TurnRoutes[turnKey]
	if !ok {
		return turnResolution{}, false, false
	}
	if nowMs >= route.ExpiresAtMs || route.TurnID == "" || route.RootTurnID == "" {
		delete(s.TurnRoutes, turnKey)
		return turnResolution{}, false, true
	}
	if route.SlotIdx >= 0 && route.SlotIdx < len(s.TurnSlots) {
		if sl := s.TurnSlots[route.SlotIdx]; sl != nil && sl.ID == route.RootTurnID {
			sl.LastUsedSeq = curSeq
		}
	}
	route.SeenAtMs = nowMs
	s.TurnRoutes[turnKey] = route
	for _, rk := range []string{logicalRoot, strings.ToLower(strings.TrimSpace(route.RootTurnID))} {
		if rk != "" {
			if lin, lok := s.RootLineage[rk]; lok {
				lin.SeenAtMs = nowMs
				s.RootLineage[rk] = lin
			}
		}
	}
	if p.TurnID != "" {
		lk := strings.ToLower(strings.TrimSpace(p.TurnID))
		if m, mok := s.TurnIDMap[lk]; mok {
			m.SeenAtMs = nowMs
			s.TurnIDMap[lk] = m
		}
	}
	return turnResolution{
		slotIdx: route.SlotIdx, contExp: contExp, rootTurnID: route.RootTurnID,
		parentTurnID: route.ParentTurnID, parentThreadID: route.ParentThreadID,
		borrowedSubagent: route.BorrowedSubagent, turnID: route.TurnID,
		borrowed: route.ParentTurnID != "" || !strings.EqualFold(route.RootTurnID, route.TurnID),
	}, true, false
}

// storeTurnRouteKeys indexes TurnRoutes under p.effectiveTurnRouteKey(), finalTurnID, and
// (for subagents whose effectiveRootTurn differs from logicalRoot) under effectiveRootTurn
// for both finalTurnID and caller p.TurnID ([P0] F-01, [P1] #1).
func (s *AccountPoolState) storeTurnRouteKeys(p PoolResolveParams, logicalRoot, finalTurnID string, route RootTurnRoute) {
	if turnKey := p.effectiveTurnRouteKey(); turnKey != "" {
		s.TurnRoutes[turnKey] = route
	}
	finalLower := strings.ToLower(strings.TrimSpace(finalTurnID))
	callerLower := strings.ToLower(strings.TrimSpace(p.TurnID))
	effRootLower := strings.ToLower(strings.TrimSpace(route.RootTurnID))
	if finalLower != "" {
		if finalLower != callerLower {
			s.TurnRoutes["turn:"+finalLower] = route
			if p.IsSubagent && logicalRoot != "" {
				s.TurnRoutes["sub:"+logicalRoot+":"+finalLower] = route
			}
		}
		if p.IsSubagent && effRootLower != "" && effRootLower != logicalRoot {
			s.TurnRoutes["sub:"+effRootLower+":"+finalLower] = route
		}
	}
	if p.IsSubagent && callerLower != "" && effRootLower != "" && effRootLower != logicalRoot {
		s.TurnRoutes["sub:"+effRootLower+":"+callerLower] = route
	}
}
