package simstate

import "strings"

// ApplyObservedToolOutputs marks matching unresolved PendingTools resolved with item counts.
func ApplyObservedToolOutputs(agg *PendingTurnAggregate, outputs []ObservedToolOutput, nowMs int64) bool {
	if agg == nil || len(outputs) == 0 || len(agg.PendingTools) == 0 {
		return false
	}
	changed := false
	for _, out := range outputs {
		cid := strings.TrimSpace(out.CallID)
		if cid == "" {
			continue
		}
		for i := range agg.PendingTools {
			pt := &agg.PendingTools[i]
			if strings.EqualFold(pt.CallID, cid) && !pt.Resolved {
				pt.Resolved, pt.Success = true, out.Success
				pt.TotalItems, pt.TextItems = out.TotalItems, out.TextItems
				pt.ImageItems, pt.AudioItems = out.ImageItems, out.AudioItems
				pt.CompletedAtMs = max(nowMs, pt.StartedAtMs)
				changed = true
			}
		}
	}
	return changed
}
