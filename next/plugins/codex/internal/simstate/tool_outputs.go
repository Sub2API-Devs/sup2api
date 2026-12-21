package simstate

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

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

// ExtractToolOutputs scans a Responses API JSON body's input[] items and extracts
// tool-call output outcomes and content-item counts without retaining any output text.
func ExtractToolOutputs(rawBody []byte) []ObservedToolOutput {
	return codexprim.ExtractToolOutputs(rawBody)
}
