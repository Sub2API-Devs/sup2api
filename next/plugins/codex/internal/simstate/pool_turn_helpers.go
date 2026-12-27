package simstate

import (
	"strings"
)

func (s *AccountPoolState) mintUserRootTurnID(p PoolResolveParams, allowPassthrough bool, minTsMs, nowMs int64) string {
	floor := max(nowMs, minTsMs, s.TurnLastTs+1)
	var rootID string
	if allowPassthrough && isTurnPassthroughUUIDv7At(p.TurnID, nowMs) {
		cand := strings.ToLower(strings.TrimSpace(p.TurnID))
		if UUIDv7TimestampMs(cand) >= minTsMs && !s.turnSlotUsesID(cand) {
			rootID = cand
		} else if aligned := AlignUUIDv7MinTs(cand, floor); !s.turnSlotUsesID(aligned) {
			rootID = aligned
		}
	}
	if rootID == "" {
		rootID = MintUUIDv7WithMinTs(floor)
	}
	s.TurnLastTs = clampTurnLastTs(s.TurnLastTs, UUIDv7TimestampMs(rootID), floor)
	return rootID
}

func (s *AccountPoolState) resolveSubagentRootLineage(
	p PoolResolveParams, logicalRoot string, allowPassthrough bool, ownerSession string,
	minTsMs int64, curSeq uint64, ttlMs, contExp int64,
) (slotIdx int, effectiveRoot string, slotNew, changed bool) {
	nowMs := p.NowMs
	candKeys := []string{
		logicalRoot,
		strings.ToLower(strings.TrimSpace(p.ParentTurnID)),
		strings.ToLower(strings.TrimSpace(p.ParentThreadID)),
	}
	if strings.TrimSpace(p.ParentThreadID) != "" && ownerSession != "" {
		candKeys = append(candKeys, strings.ToLower(strings.TrimSpace(ownerSession)))
	}
	for _, candKey := range candKeys {
		if candKey == "" {
			continue
		}
		lin, ok := s.RootLineage[candKey]
		if !ok || nowMs >= lin.ExpiresAtMs {
			continue
		}
		if lin.SlotIdx >= 0 && lin.SlotIdx < len(s.TurnSlots) {
			if sl := s.TurnSlots[lin.SlotIdx]; sl != nil && sl.ID == lin.RootTurnID {
				sl.LastUsedSeq = curSeq
			}
		}
		lin.SeenAtMs = nowMs
		s.RootLineage[candKey] = lin
		return lin.SlotIdx, lin.RootTurnID, false, false
	}

	if origPT := strings.ToLower(strings.TrimSpace(p.ParentTurnID)); origPT != "" {
		if mapped, ok := s.TurnIDMap[origPT]; ok && nowMs < mapped.ExpiresAtMs && mapped.RootTurnID != "" {
			return s.findTurnSlotByID(mapped.RootTurnID, curSeq), mapped.RootTurnID, false, false
		}
	}

	// When ParentThreadID != "" is specified, prefer borrowing an active RootTurnSlot matching OwnerSession == ParentThreadID.
	if strings.TrimSpace(p.ParentThreadID) != "" && ownerSession != "" {
		if matchIdx := s.findLatestOwnerTurnSlot(ownerSession); matchIdx >= 0 {
			sl := s.TurnSlots[matchIdx]
			sl.LastUsedSeq = curSeq
			if logicalRoot != "" {
				s.RootLineage[logicalRoot] = RootLineageEntry{SlotIdx: matchIdx, RootTurnID: sl.ID, ExpiresAtMs: contExp, SeenAtMs: nowMs}
			}
			return matchIdx, sl.ID, false, true
		}
	}

	for idx := range p.Cfg.TurnPoolSize {
		if s.TurnSlots[idx] != nil {
			continue
		}
		floor := max(nowMs, minTsMs, s.TurnLastTs+1)
		var rootID string
		if allowPassthrough && isTurnPassthroughUUIDv7At(p.RootTurnID, nowMs) &&
			UUIDv7TimestampMs(p.RootTurnID) >= minTsMs && !s.turnSlotUsesID(p.RootTurnID) {
			rootID = strings.ToLower(strings.TrimSpace(p.RootTurnID))
		} else {
			rootID = MintUUIDv7WithMinTs(floor)
		}
		s.TurnLastTs = clampTurnLastTs(s.TurnLastTs, UUIDv7TimestampMs(rootID), floor)
		s.TurnSlots[idx] = &RootTurnSlot{
			ID: rootID, OwnerSession: ownerSession, LastTurnID: rootID,
			CreatedAtMs: nowMs, ExpiresAtMs: nowMs + ttlMs, LastUsedSeq: curSeq,
		}
		if logicalRoot != "" {
			s.RootLineage[logicalRoot] = RootLineageEntry{SlotIdx: idx, RootTurnID: rootID, ExpiresAtMs: contExp, SeenAtMs: nowMs}
		}
		return idx, rootID, true, true
	}

	targetIdx := pickBorrowTurnSlot(s.TurnSlots, ownerSession)
	sl := s.TurnSlots[targetIdx]
	sl.LastUsedSeq = curSeq
	if logicalRoot != "" {
		s.RootLineage[logicalRoot] = RootLineageEntry{SlotIdx: targetIdx, RootTurnID: sl.ID, ExpiresAtMs: contExp, SeenAtMs: nowMs}
	}
	return targetIdx, sl.ID, false, true
}

func (s *AccountPoolState) findTurnSlotByID(rootTurnID string, curSeq uint64) int {
	for i, sl := range s.TurnSlots {
		if sl != nil && strings.EqualFold(sl.ID, rootTurnID) {
			sl.LastUsedSeq = curSeq
			return i
		}
	}
	return -1
}

func (s *AccountPoolState) findLatestOwnerTurnSlot(ownerSession string) int {
	matchIdx := -1
	var matchSeq uint64
	for i, sl := range s.TurnSlots {
		if sl != nil && !sl.IsHelper && strings.EqualFold(sl.OwnerSession, ownerSession) && (matchIdx < 0 || sl.LastUsedSeq >= matchSeq) {
			matchIdx, matchSeq = i, sl.LastUsedSeq
		}
	}
	return matchIdx
}

func (s *AccountPoolState) resolveSubagentParentTurn(
	p PoolResolveParams, effectiveRoot string, allowPassthrough bool, rootTs, parentThreadTsMs, contExp, nowMs int64,
) (string, bool) {
	origPT := strings.TrimSpace(p.ParentTurnID)
	if origPT == "" {
		return "", false
	}
	lk := strings.ToLower(origPT)
	if mapped, ok := s.TurnIDMap[lk]; ok && nowMs < mapped.ExpiresAtMs {
		mapped.SeenAtMs = nowMs
		s.TurnIDMap[lk] = mapped
		return mapped.TurnID, false
	}
	if strings.EqualFold(origPT, effectiveRoot) {
		return effectiveRoot, false
	}
	var eff string
	changed := false
	if allowPassthrough && IsPlausibleUUIDv7At(origPT, nowMs) {
		eff = AlignUUIDv7MinTs(lk, rootTs)
	} else {
		eff = MintDistinctUUIDv7(effectiveRoot, max(nowMs, max(rootTs, parentThreadTsMs)+1))
		changed = true
	}
	if !strings.EqualFold(lk, eff) && (!p.SynthesizedTurnUUID || strings.TrimSpace(p.RawClientTurnID) != "") {
		s.TurnIDMap[lk] = MappedTurnEntry{TurnID: eff, RootTurnID: effectiveRoot, ExpiresAtMs: contExp, SeenAtMs: nowMs}
		changed = true
	}
	return eff, changed
}

func (s *AccountPoolState) storeLineageKeys(slotIdx int, rootTurnID string, contExp, nowMs int64, rawKeys ...string) {
	for _, rk := range rawKeys {
		if k := strings.ToLower(strings.TrimSpace(rk)); k != "" {
			s.RootLineage[k] = RootLineageEntry{SlotIdx: slotIdx, RootTurnID: rootTurnID, ExpiresAtMs: contExp, SeenAtMs: nowMs}
		}
	}
}

func (s *AccountPoolState) recordTurnIDRewrite(p PoolResolveParams, origTurn, finalTurn, rootTurn string, contExp, nowMs int64) {
	if finalTurn == "" {
		return
	}
	rawClientTurn := strings.ToLower(strings.TrimSpace(p.RawClientTurnID))
	if p.SynthesizedTurnUUID && rawClientTurn == "" {
		return
	}
	entry := MappedTurnEntry{TurnID: finalTurn, RootTurnID: rootTurn, ExpiresAtMs: contExp, SeenAtMs: nowMs}
	origKey := strings.ToLower(strings.TrimSpace(origTurn))
	if origKey != "" && !strings.EqualFold(origKey, finalTurn) {
		s.TurnIDMap[origKey] = entry
	}
	if rawClientTurn != "" && !strings.EqualFold(rawClientTurn, origKey) && !strings.EqualFold(rawClientTurn, finalTurn) {
		s.TurnIDMap[rawClientTurn] = entry
	}
}

func (s *AccountPoolState) turnSlotUsesID(candidate string) bool {
	for _, sl := range s.TurnSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	return s.HelperTurn != nil && strings.EqualFold(s.HelperTurn.ID, candidate)
}

func pickBorrowTurnSlot(slots []*RootTurnSlot, ownerSession string) int {
	bestSameIdx, bestUserIdx, bestAnyIdx := -1, -1, 0
	var bestSameSeq, bestUserSeq, bestAnySeq uint64
	hasAny := false
	for idx, sl := range slots {
		if sl == nil {
			continue
		}
		if !hasAny || sl.LastUsedSeq < bestAnySeq {
			bestAnyIdx, bestAnySeq, hasAny = idx, sl.LastUsedSeq, true
		}
		if sl.IsHelper {
			continue
		}
		if ownerSession != "" && strings.EqualFold(sl.OwnerSession, ownerSession) && (bestSameIdx < 0 || sl.LastUsedSeq < bestSameSeq) {
			bestSameIdx, bestSameSeq = idx, sl.LastUsedSeq
		}
		if bestUserIdx < 0 || sl.LastUsedSeq < bestUserSeq {
			bestUserIdx, bestUserSeq = idx, sl.LastUsedSeq
		}
	}
	if bestSameIdx >= 0 {
		return bestSameIdx
	}
	if bestUserIdx >= 0 {
		return bestUserIdx
	}
	return bestAnyIdx
}

func pruneBoundedMap[V any](m map[string]V, capLimit int, nowMs int64, expOf, seenOf func(V) int64) {
	if capLimit <= 0 || len(m) < capLimit {
		return
	}
	for k, v := range m {
		if nowMs >= expOf(v) {
			delete(m, k)
		}
	}
	for len(m) >= capLimit {
		if !evictOldestBySeenAt(m, seenOf) {
			break
		}
	}
}

func (s *AccountPoolState) pruneTurnMaps(nowMs int64) {
	pruneBoundedMap(s.TurnRoutes, maxPoolRoutesPerMap, nowMs, func(v RootTurnRoute) int64 { return v.ExpiresAtMs }, func(v RootTurnRoute) int64 { return v.SeenAtMs })
	pruneBoundedMap(s.RootLineage, maxPoolRoutesPerMap, nowMs, func(v RootLineageEntry) int64 { return v.ExpiresAtMs }, func(v RootLineageEntry) int64 { return v.SeenAtMs })
	pruneBoundedMap(s.TurnIDMap, maxTurnIDMapEntries, nowMs, func(v MappedTurnEntry) int64 { return v.ExpiresAtMs }, func(v MappedTurnEntry) int64 { return v.SeenAtMs })
}

func (s *AccountPoolState) snapshotTurnIDMap(nowMs int64) map[string]string {
	if len(s.TurnIDMap) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.TurnIDMap))
	for k, v := range s.TurnIDMap {
		if nowMs < v.ExpiresAtMs {
			out[k] = v.TurnID
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
