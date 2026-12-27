package simstate

import (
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
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			if r.Depth > 0 {
				return r.Depth
			}
			if strings.HasPrefix(k, "sub_thr:") {
				return 1
			}
			return 0
		}
	}
	return 0
}

func (s *AccountPoolState) sessionSlotOrRouteUsesID(candidate string) bool {
	if candidate == "" {
		return false
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	for _, r := range s.SessionRoutes {
		if r.ID != "" && strings.EqualFold(r.ID, candidate) {
			return true
		}
	}
	return false
}

func (s *AccountPoolState) sessionThreadUsesID(candidate string) bool {
	if candidate == "" {
		return false
	}
	if s.ProbeThreadID != "" && strings.EqualFold(s.ProbeThreadID, candidate) {
		return true
	}
	return s.sessionSlotOrRouteUsesID(candidate)
}

func (s *AccountPoolState) mintUniqueThreadUUID(avoidID string, minTsMs int64) string {
	ts := max(minTsMs, minPoolUUIDv7Ms)
	for {
		id := MintDistinctUUIDv7(avoidID, ts)
		if !s.sessionThreadUsesID(id) {
			return id
		}
		ts++
	}
}
