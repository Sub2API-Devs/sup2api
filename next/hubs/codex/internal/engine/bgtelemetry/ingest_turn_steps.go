package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// applyTurnTransportState settles the WebSocket lease of a finished turn and keeps the cookies it brought.
func (p *IngestPool) applyTurnTransportState(
	ctx context.Context, obs BridgeWireObservation, isChatGPT, failed bool, metaThreadID, effectiveThreadID string, now time.Time,
) {
	nowMs := now.UnixMilli()
	if strings.EqualFold(obs.Transport, "ws") {
		p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effectiveThreadID)
		if strings.TrimSpace(obs.WSConnID) != "" && !failed && obs.ResponseID != "" {
			p.stateMgr.RecordWSResponseConn(obs.AccountID, obs.ResponseID, obs.WSConnID)
		}
	}
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct"), obs.URL, obs.SetCookies, now)
	}
}

// settlePoolSlot frees the pool slot of a finished turn, or takes back a first turn that never reached the upstream.
func (p *IngestPool) settlePoolSlot(
	ctx context.Context, obs BridgeWireObservation, isAux, failed, rollbackFirst bool, effectiveThreadID, turnID string,
) {
	if rollbackFirst && effectiveThreadID != "" {
		kInit := KeyThreadInit(obs.AccountID, effectiveThreadID)
		rawInit, okInit := p.store.GetFresh(ctx, kInit, TTLThreadInit)
		if !okInit || !decodeThreadInitState(rawInit).Initialized {
			p.stateMgr.RollbackPoolFirstTurn(ctx, obs.AccountID, effectiveThreadID)
		}
	} else if !isAux && effectiveThreadID != "" && (!obs.HasPendingToolCalls || failed) {
		p.stateMgr.ClearPoolSlotInFlightTurn(ctx, obs.AccountID, effectiveThreadID, turnID)
	}
}

// loadTurnThreadMeta reads the metadata of a thread. known is false when the backend could not be asked; meta then is
// what this process remembers.
func (p *IngestPool) loadTurnThreadMeta(ctx context.Context, accountID int64, metaThreadID string) (meta simstate.ThreadMeta, rawMeta []byte, metaKnown bool) {
	kMeta := simstate.KeyThreadMeta(accountID, metaThreadID)
	raw, found, err := p.store.ReadBackendOnlyWithErr(ctx, kMeta)
	if err == nil {
		metaKnown = true
		if found && len(raw) > 0 {
			rawMeta = raw
			_ = json.Unmarshal(raw, &meta)
		}
	} else if l1Raw, okL1 := p.store.PeekL1(kMeta); okL1 && len(l1Raw) > 0 {
		_ = json.Unmarshal(l1Raw, &meta)
	}
	return meta, rawMeta, metaKnown
}

// recordTurnReasoning keeps the encrypted reasoning items of a turn with its thread.
func (p *IngestPool) recordTurnReasoning(ctx context.Context, obs BridgeWireObservation, isAux bool, metaThreadID string, nowMs int64) {
	if !isAux && metaThreadID != "" && obs.AccountID > 0 {
		if len(obs.ReasoningItems) > 0 {
			p.stateMgr.MergeReasoningItems(ctx, obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
		}
		if len(obs.RectifiedEncHashes) > 0 {
			p.stateMgr.EvictReasoningEncHashes(ctx, obs.AccountID, metaThreadID, obs.RectifiedEncHashes)
		}
	}
}
