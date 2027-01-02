package simstate

import (
	"context"
	"slices"
	"strings"
)

func syncTurnEpochs(epochs []TurnEpoch, userDigests []string, finalTurnID string, isIncrementalWS, isContinuation bool) ([]TurnEpoch, []string) {
	if finalTurnID == "" {
		return epochs, nil
	}
	if isIncrementalWS {
		var curDigest string
		if len(userDigests) > 0 {
			curDigest = userDigests[len(userDigests)-1]
		}
		out := slices.Clone(epochs)
		if len(out) > 0 && (isContinuation || strings.EqualFold(out[len(out)-1].TurnID, finalTurnID)) {
			out[len(out)-1].TurnID = finalTurnID
			if curDigest != "" && out[len(out)-1].AnchorDigest == "" {
				out[len(out)-1].AnchorDigest = curDigest
			}
		} else {
			out = append(out, TurnEpoch{TurnID: finalTurnID, AnchorDigest: curDigest})
		}
		if len(out) > maxTurnEpochsPerThread {
			out = out[len(out)-maxTurnEpochsPerThread:]
		}
		return out, []string{finalTurnID}
	}
	n := len(userDigests)
	if n == 0 {
		return epochs, []string{finalTurnID}
	}
	history := matchHistoricalEpochs(epochs, userDigests, finalTurnID)
	updated := mergeTurnEpochSlice(epochs, userDigests, history)
	if len(updated) > maxTurnEpochsPerThread {
		updated = updated[len(updated)-maxTurnEpochsPerThread:]
	}
	return updated, history
}

func matchHistoricalEpochs(epochs []TurnEpoch, userDigests []string, finalTurnID string) []string {
	n := len(userDigests)
	history := make([]string, n)
	for k := 0; k < n-1; k++ {
		want := userDigests[k]
		if k < len(epochs) && (epochs[k].AnchorDigest == want || epochs[k].AnchorDigest == "") && epochs[k].TurnID != "" {
			history[k] = epochs[k].TurnID
			continue
		}
		for i := len(epochs) - 1; want != "" && i >= 0; i-- {
			if epochs[i].AnchorDigest == want && epochs[i].TurnID != "" {
				history[k] = epochs[i].TurnID
				break
			}
		}
	}
	history[n-1] = finalTurnID
	return history
}

func mergeTurnEpochSlice(epochs []TurnEpoch, userDigests, history []string) []TurnEpoch {
	n := len(userDigests)
	startOffset := -1
	if len(epochs) > 0 && userDigests[0] != "" {
		startOffset = slices.IndexFunc(epochs, func(e TurnEpoch) bool { return e.AnchorDigest == userDigests[0] })
	}
	if startOffset < 0 {
		updated := make([]TurnEpoch, n)
		for k := range n {
			updated[k] = TurnEpoch{TurnID: history[k], AnchorDigest: userDigests[k]}
		}
		return updated
	}
	prefix := slices.Clone(epochs[:startOffset])
	tail := make([]TurnEpoch, n)
	for k := range n {
		tid := history[k]
		if k < n-1 && tid == "" && startOffset+k < len(epochs) && epochs[startOffset+k].AnchorDigest == userDigests[k] {
			tid = epochs[startOffset+k].TurnID
			history[k] = tid
		}
		tail[k] = TurnEpoch{TurnID: tid, AnchorDigest: userDigests[k]}
	}
	return append(prefix, tail...)
}

func computeReplayTurnState(in PrepareInput, meta ThreadMeta, prevLin *ResponseLineage) string {
	if prevLin != nil && prevLin.TurnState != "" {
		return prevLin.TurnState
	}
	if !in.IsToolContinuation || meta.TurnState == "" {
		return ""
	}
	return meta.TurnState
}

// ForgetTurnState clears the sticky turn state of a thread while turnID is still its latest turn. The bridge may
// report the state only later, so the turn is marked as refused.
func (m *Manager) ForgetTurnState(ctx context.Context, accountID int64, logicalThreadID, turnID string) {
	if accountID <= 0 || logicalThreadID == "" || turnID == "" {
		return
	}
	_, _, _ = m.UpdateThreadMetaCAS(ctx, accountID, logicalThreadID, m.store.NowMs(), nil, func(meta *ThreadMeta, exists bool) bool {
		if !exists || !strings.EqualFold(meta.LastTurnID, turnID) {
			return false
		}
		meta.RefusedTurnID, meta.TurnState = turnID, ""
		return true
	})
}
