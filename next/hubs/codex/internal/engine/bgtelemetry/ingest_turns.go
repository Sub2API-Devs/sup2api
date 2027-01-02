package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func (p *IngestPool) processObservation(ctx context.Context, obs BridgeWireObservation) {
	if ctx.Err() != nil || obs.AccountID <= 0 {
		return
	}
	switch obs.Kind {
	case ObsKindWSClosed:
		p.stateMgr.RemoveWSLease(ctx, obs.AccountID, obs.WSConnID, p.store.NowMs())
	case ObsKindEncItems:
		if !isTestRequestKind(obs.RequestKind) && len(obs.EncItems) > 0 {
			p.stateMgr.RecordAccountEncBindings(ctx, obs.AccountID, obs.EncItems, p.store.NowMs())
		}
	case ObsKindHeaders:
		p.ingestHeaders(ctx, obs)
	case ObsKindTurnStarted:
		p.ingestTurnStarted(ctx, obs)
	case ObsKindTurnDone:
		p.ingestTurnDone(ctx, obs)
	}
}

func (p *IngestPool) applyObsModelsETag(ctx context.Context, obs BridgeWireObservation, isChatGPT bool, now time.Time) {
	etag := strings.TrimSpace(obs.ModelsETag)
	if etag == "" || !isChatGPT || !p.sender.IsTelemetryEnabled() {
		return
	}
	if strings.EqualFold(obs.RequestKind, "models") {
		p.owners.RecordModelsEndpointETag(ctx, obs.AccountID, etag)
	} else {
		p.owners.HandleModelsETagHint(ctx, obs.AccountID, etag, now)
	}
}

func (p *IngestPool) syncThreadMetaObsCAS(ctx context.Context, accountID int64, metaThreadID string, obs BridgeWireObservation, failed, rollbackFirst bool, nowMs int64) simstate.ThreadMeta {
	return p.syncThreadMetaObsCASWithInitial(ctx, accountID, metaThreadID, obs, failed, rollbackFirst, false, nil, nowMs)
}

func (p *IngestPool) syncThreadMetaObsCASWithInitial(
	ctx context.Context, accountID int64, metaThreadID string, obs BridgeWireObservation,
	failed, rollbackFirst, initialKnown bool, initialRaw []byte, nowMs int64,
) simstate.ThreadMeta {
	meta, _, _ := p.stateMgr.UpdateThreadMetaCASWithInitial(ctx, accountID, metaThreadID, nowMs, initialKnown, initialRaw, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
		return !cur.IgnoresObservationsOf(obs.TurnID) &&
			simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
	})
	return meta
}

func (p *IngestPool) maybeTriggerThreadInitFromObs(ctx context.Context, accountID int64, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta, isAux bool, now time.Time) {
	if isAux || isNonTurnObsRequestKind(obs.RequestKind) {
		return
	}
	auth, per, lifecycleOn := p.resolveTurnLifecycleAuth(accountID, rec)
	if !lifecycleOn {
		auth.zero()
		return
	}
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
	threadSrc := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource)
	reqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	if isPrewarm || simstate.IsAuxHelper(reqKind, threadSrc, false, false) {
		auth.zero()
		return
	}
	finalThreadID := cmp.Or(strings.TrimSpace(obs.ThreadID), recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))
	if finalThreadID == "" {
		auth.zero()
		return
	}
	sessionID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, finalThreadID)
	model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
	parentThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	subagent := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	isSubagent := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || subagent != ""
	subDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		subDepth = rec.SubagentDepth
	}
	auth.Persona = per
	effTurnID := cmp.Or(strings.TrimSpace(obs.TurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	wireSt := p.turns.ResolveWireState(accountID, effTurnID, rec, false)
	initMode := cmp.Or(wireSt.HistoryInit, meta.HistoryInit)
	p.owners.EnsureThreadInitializedOnUpstreamStartWithMode(ctx, accountID, finalThreadID, sessionID, model, threadSrc, parentThreadID, subagent, initMode, wireSt.ForkedFromThreadID, isSubagent, max(subDepth, 1), auth, now)
}

func (p *IngestPool) ingestTurnStarted(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
	}
	if isTestRequestKind(obs.RequestKind) {
		return
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)

	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, false, false)
	isAux := p.isAuxObservation(obs, rec, "")
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	if strings.EqualFold(obs.Transport, "ws") {
		p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		if obs.WSConnID != "" && obs.ResponseID != "" {
			p.stateMgr.RecordWSResponseConn(obs.AccountID, obs.ResponseID, obs.WSConnID)
		}
	}
	if isAux {
		return
	}
	var meta simstate.ThreadMeta
	if metaThreadID != "" {
		meta = p.syncThreadMetaObsCAS(ctx, obs.AccountID, metaThreadID, obs, false, false, nowMs)
	}
	p.stateMgr.PersistResponseLineage(ctx, obs.AccountID, obs.ResponseID, p.buildResponseLineage(obs, rec, meta, metaThreadID, effThreadID, turnID))
	p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, false, now)
}

func (p *IngestPool) ingestHeaders(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()

	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	var rec *activeTurnRecord
	if !isTestRequestKind(obs.RequestKind) {
		rec = p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, false, failed)
	}
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	if strings.EqualFold(obs.Transport, "ws") {
		if obs.Status == http.StatusSwitchingProtocols && strings.TrimSpace(obs.WSConnID) != "" {
			p.stateMgr.RegisterWSLease(ctx, obs.AccountID, obs.WSConnID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		} else if obs.Status != http.StatusSwitchingProtocols {
			p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		}
	}
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
	}
	if isTestRequestKind(obs.RequestKind) {
		return
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)
	p.maybeRecordWSFallbackToHTTP(obs, rec, metaThreadID, now)
	if obs.IsWSUpgradeRequired() {
		return
	}
	if isChatGPT && !isNonTurnObsRequestKind(obs.RequestKind) && (rec != nil || threadID != "") && is401 {
		p.auth.CheckTokenRejected(ctx, obs.AccountID, recString(rec, func(r *activeTurnRecord) string { return r.WireAccessToken }))
		return
	}
	isAux := p.isAuxObservation(obs, rec, "")
	if isAux {
		return
	}
	if obs.RateLimits != nil {
		p.turns.StashRateLimits(obs.AccountID, turnID, rec, obs.RateLimits, nowMs)
	}
	var meta simstate.ThreadMeta
	if metaThreadID != "" {
		if !failed && strings.TrimSpace(obs.TurnState) == "" && strings.TrimSpace(obs.ResponseID) == "" {
			kMeta := simstate.KeyThreadMeta(obs.AccountID, metaThreadID)
			rawMeta, okMeta := p.store.PeekL1(kMeta)
			if !okMeta && rec == nil {
				rawMeta, okMeta = p.store.ReadBackendOnly(ctx, kMeta)
			}
			if okMeta && len(rawMeta) > 0 {
				_ = json.Unmarshal(rawMeta, &meta)
			}
		} else {
			meta = p.syncThreadMetaObsCAS(ctx, obs.AccountID, metaThreadID, obs, failed, false, nowMs)
		}
	}
	if !failed && (obs.Status == http.StatusSwitchingProtocols || (obs.Status >= 200 && obs.Status < 300)) {
		p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, false, now)
	}
}

func (p *IngestPool) ingestTurnDone(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()

	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	var rec *activeTurnRecord
	if !isTestRequestKind(obs.RequestKind) {
		rec = p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, true, failed)
		if rec != nil {
			defer rec.zeroAll()
		}
	}
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effectiveThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	p.applyTurnTransportState(ctx, obs, isChatGPT, failed, metaThreadID, effectiveThreadID, now)
	if isTestRequestKind(obs.RequestKind) {
		return
	}
	p.maybeRecordWSFallbackToHTTP(obs, rec, metaThreadID, now)
	if obs.IsWSUpgradeRequired() {
		return
	}
	isTurn401 := is401 && !isNonTurnObsRequestKind(obs.RequestKind)
	if !isTurn401 && obs.AccountID > 0 {
		if len(obs.ReasoningItems) > 0 {
			p.stateMgr.RecordAccountEncHashes(ctx, obs.AccountID, obs.ReasoningItems, nowMs)
		}
		if len(obs.RectifiedEncHashes) > 0 {
			p.stateMgr.EvictAccountEncHashes(ctx, obs.AccountID, obs.RectifiedEncHashes)
		}
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)
	if isChatGPT && (rec != nil || threadID != "") && isTurn401 {
		p.auth.CheckTokenRejected(ctx, obs.AccountID, recString(rec, func(r *activeTurnRecord) string { return r.WireAccessToken }))
	}

	isAux := p.isAuxObservation(obs, rec, "")
	rollbackFirst := !isAux && obs.Status == 0 && rec != nil && rec.IsFirstTurn
	p.settlePoolSlot(ctx, obs, isAux, failed, rollbackFirst, effectiveThreadID, turnID)
	if is401 && !isNonTurnObsRequestKind(obs.RequestKind) {
		return
	}

	var meta simstate.ThreadMeta
	var rawMeta []byte
	var metaKnown bool
	hasMeta := !isAux && metaThreadID != ""
	if hasMeta {
		meta, rawMeta, metaKnown = p.loadTurnThreadMeta(ctx, obs.AccountID, metaThreadID)
	}
	isAux = p.isAuxObservation(obs, rec, meta.LastThreadSource)
	if isAux {
		hasMeta = false
	}

	if !isAux && !failed && (obs.Status == http.StatusSwitchingProtocols || (obs.Status >= 200 && obs.Status < 300)) {
		p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, false, now)
	}
	if !isAux && !failed {
		p.stateMgr.PersistResponseLineage(ctx, obs.AccountID, obs.ResponseID, p.buildResponseLineage(obs, rec, meta, metaThreadID, effectiveThreadID, turnID))
	}
	p.recordTurnReasoning(ctx, obs, isAux, metaThreadID, nowMs)
	if obs.Status == 0 && strings.TrimSpace(obs.ResponseID) == "" && obs.Usage == nil {
		if hasMeta {
			_ = p.syncThreadMetaObsCASWithInitial(ctx, obs.AccountID, metaThreadID, obs, true, rollbackFirst, metaKnown, rawMeta, nowMs)
		}
		return
	}
	p.completeTurnTelemetry(ctx, obs, rec, meta, hasMeta, metaKnown, rawMeta, isAux, metaThreadID, effectiveThreadID, turnID, failed, rollbackFirst, now, nowMs)
}
