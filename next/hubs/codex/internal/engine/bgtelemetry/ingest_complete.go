package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

type resolvedObsSessionMeta struct {
	model     string
	threadSrc string
	subagent  string
	parentThr string
	isSub     bool
	subDepth  int
	sessSrc   string
}

func resolveObsSessionSource(per persona.Persona, rec *activeTurnRecord, meta simstate.ThreadMeta) resolvedObsSessionMeta {
	tSrc := normalizeAnalyticsThreadSource(cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource))
	sub := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	pThr := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	isSub := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || sub != ""
	subDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		subDepth = rec.SubagentDepth
	}
	return resolvedObsSessionMeta{
		model:     cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5"),
		threadSrc: tSrc,
		subagent:  sub,
		parentThr: pThr,
		isSub:     isSub,
		subDepth:  subDepth,
		sessSrc:   persona.ResolveOTLPSessionSourceWithDepth(per, tSrc, sub, pThr, isSub, max(subDepth, 1)),
	}
}

func (p *IngestPool) maybeRecordWSFallbackToHTTP(obs BridgeWireObservation, rec *activeTurnRecord, metaThreadID string, now time.Time) {
	reason, httpStatus, ok := wsFallbackMetricTags(obs)
	if !ok {
		return
	}
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	defer auth.zero()
	if !telemetryOn || !p.shouldRecordHTTPFallback(obs.AccountID, now.UnixMilli()) {
		return
	}
	var meta simstate.ThreadMeta
	if metaThreadID != "" {
		if rawL1, okL1 := p.store.PeekL1(simstate.KeyThreadMeta(obs.AccountID, metaThreadID)); okL1 && len(rawL1) > 0 {
			_ = json.Unmarshal(rawL1, &meta)
		}
	}
	sm := resolveObsSessionSource(per, rec, meta)
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTransportFallbackToHTTP(per, sm.model, sm.sessSrc, reason, httpStatus, nowNano)
	})
}

func (p *IngestPool) completeTurnTelemetry(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	hasMeta, metaKnown bool, rawMeta []byte, isAux bool, metaThreadID, effectiveThreadID, turnID string,
	failed, rollbackFirst bool, now time.Time, nowMs int64,
) {
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	sm := resolveObsSessionSource(per, rec, meta)
	multiAgentVer := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.MultiAgentVersion }), meta.MultiAgentVersion, simstate.MultiAgentVersionForModel(sm.model))
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")

	effTurnID := cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	effReqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	isMemAux := isMemoryConsolidationTurn(effReqKind, sm.threadSrc, sm.subagent)

	if p.sender.IsTelemetryEnabled() && !isPrewarm && !isMemAux && !failed {
		p.auth.TouchClientLastActive(ctx, obs.AccountID, nowMs)
	}
	if isPrewarm || effTurnID == "" || isMemAux || strings.EqualFold(effReqKind, "probe") || (isAux && failed) {
		if telemetryOn {
			p.recordUntrackedTurn(obs, per, sm, isPrewarm, now)
		}
		if hasMeta {
			_ = p.syncThreadMetaObsCASWithInitial(ctx, obs.AccountID, metaThreadID, obs, failed, rollbackFirst, metaKnown, rawMeta, nowMs)
		}
		auth.zero()
		return
	}

	holdPending := telemetryOn && !isAux && !failed && strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "completed") && obs.HasPendingToolCalls
	wireSt := p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, false)
	if obs.RateLimits == nil && wireSt.LastRateLimits != nil {
		obs.RateLimits = wireSt.LastRateLimits
	}
	finalAgg, isFirstStep, emitTTFT, emitTTFM := p.commitTurnAggregateCAS(ctx, obs, turnAggregateCommitInput{
		rec:               rec,
		meta:              meta,
		wireSt:            wireSt,
		hasMeta:           hasMeta,
		metaKnown:         metaKnown,
		rawMeta:           rawMeta,
		metaThreadID:      metaThreadID,
		effectiveThreadID: effectiveThreadID,
		effTurnID:         effTurnID,
		model:             sm.model,
		multiAgentVer:     multiAgentVer,
		effThreadSrc:      sm.threadSrc,
		effReqKind:        effReqKind,
		effSub:            sm.subagent,
		effParentThr:      sm.parentThr,
		effIsSub:          sm.isSub,
		effSubDepth:       sm.subDepth,
		failed:            failed,
		rollbackFirst:     rollbackFirst,
		holdPending:       holdPending,
		nowMs:             nowMs,
	})
	if !holdPending {
		wireSt = p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, true)
	} else {
		wireSt = p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, false)
	}

	completedMs := max(nowMs, finalAgg.StartedAtMs)
	if telemetryOn {
		p.recordCompletedTurnOTLPMetrics(obs, rec, per, &finalAgg, isPrewarm, isFirstStep, emitTTFT, emitTTFM, !holdPending, failed, completedMs, now)
	}
	if holdPending || !telemetryOn || auth.AccessToken == "" {
		auth.zero()
		return
	}

	payload, err := buildCompletedTurnPayload(obs, per, &finalAgg, wireSt, meta, effectiveThreadID, completedMs)
	if err != nil {
		auth.zero()
		return
	}
	acctID := obs.AccountID
	p.sender.EnqueueAnalyticsHTTP(acctID, func() { auth.zero() }, func(sctx context.Context) {
		defer auth.zero()
		_, _ = p.auth.PostAnalyticsEvents(sctx, acctID, auth, payload)
	})
}

// recordUntrackedTurn counts a turn that belongs to no thread the client would report: prewarms, probes, memory work.
func (p *IngestPool) recordUntrackedTurn(obs BridgeWireObservation, per persona.Persona, sm resolvedObsSessionMeta, isPrewarm bool, now time.Time) {
	totTools := reportableObsToolTotal(obs)
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnMetricsForSession(per, sm.model, sm.sessSrc, isPrewarm, obs, nil, totTools, now.UnixNano())
	})
}

// buildCompletedTurnPayload is the analytics payload of a finished turn.
func buildCompletedTurnPayload(
	obs BridgeWireObservation, per persona.Persona, finalAgg *simstate.PendingTurnAggregate, wireSt activeTurnWireState,
	meta simstate.ThreadMeta, effectiveThreadID string, completedMs int64,
) ([]byte, error) {
	autoRev := finalAgg.WireConfig.AutoReviewEnabled
	if autoRev == nil {
		autoRev = wireSt.AutoReviewEnabled
	}
	return BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: per, ThreadID: cmp.Or(effectiveThreadID, finalAgg.ThreadID),
		SessionID: finalAgg.SessionID, TurnID: finalAgg.TurnID, RootTurnID: finalAgg.RootTurnID,
		ParentThreadID: finalAgg.ParentThreadID, Model: finalAgg.Model,
		MultiAgentVersion: finalAgg.MultiAgentVersion, ServiceTier: finalAgg.ServiceTier,
		Effort: finalAgg.Effort, Summary: finalAgg.Summary, ThreadSource: finalAgg.ThreadSource,
		RequestKind: finalAgg.RequestKind, Subagent: finalAgg.Subagent, IsSubagent: finalAgg.IsSubagent,
		IsFirstTurn: finalAgg.IsFirstTurn, StartedAtMs: finalAgg.StartedAtMs, CompletedAtMs: completedMs,
		SamplingRequestCount: finalAgg.SamplingRequestCount, SamplingMs: finalAgg.SamplingMs,
		CompactionMs: finalAgg.CompactionMs, OverheadMs: finalAgg.OverheadMs, ToolBlockingMs: finalAgg.ToolBlockingMs,
		ToolRecords: finalAgg.PendingTools, WebSearchCalls: finalAgg.WebSearchCalls, ImageGenCalls: finalAgg.ImageGenCalls,
		TurnWireConfig: TurnWireConfig{
			InitializationMode:    cmp.Or(finalAgg.WireConfig.HistoryInit, wireSt.HistoryInit, meta.HistoryInit),
			ForkedFromThreadID:    cmp.Or(finalAgg.WireConfig.ForkedFromThreadID, wireSt.ForkedFromThreadID),
			ApprovalPolicy:        cmp.Or(finalAgg.WireConfig.ApprovalPolicy, wireSt.ApprovalPolicy),
			SandboxMode:           cmp.Or(finalAgg.WireConfig.SandboxMode, wireSt.SandboxMode),
			SandboxNetworkAccess:  finalAgg.WireConfig.SandboxNetworkAccess || wireSt.SandboxNetworkAccess,
			AutoReviewEnabled:     autoRev,
			FeatureFlags:          wireSt.FeatureFlags,
			NumInputImages:        max(wireSt.NumInputImages, finalAgg.NumInputImages),
			BeforeFirstSamplingMs: cmp.Or(finalAgg.WireConfig.BeforeFirstSamplingMs, wireSt.BeforeFirstSamplingMs),
			LastStepCompletedMs:   finalAgg.LastStepCompletedMs,
			SamplingRetryCount:    finalAgg.SamplingRetryCount,
		},
	}, applyAggregateToObs(obs, finalAgg, completedMs))
}

func (p *IngestPool) recordCompletedTurnOTLPMetrics(
	obs BridgeWireObservation,
	rec *activeTurnRecord,
	per persona.Persona,
	finalAgg *simstate.PendingTurnAggregate,
	isPrewarm, isFirstStep, emitTTFT, emitTTFM, isFinal, failed bool,
	completedMs int64,
	now time.Time,
) {
	var e2eOverride *int64
	if isFinal && finalAgg.StartedAtMs > 0 && (finalAgg.SamplingRequestCount > 1 || obs.DurationMs == nil) {
		d := max(completedMs-finalAgg.StartedAtMs, 0)
		e2eOverride = &d
	}
	aggSrc := persona.ResolveOTLPSessionSourceWithDepth(per, finalAgg.ThreadSource, finalAgg.Subagent, finalAgg.ParentThreadID, finalAgg.IsSubagent, max(finalAgg.SubagentDepth, 1))
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnStepMetrics(per, finalAgg.Model, aggSrc, isPrewarm, obs, isFirstStep, emitTTFT, emitTTFM, isFinal, e2eOverride, finalAgg.Tools.Total, nowNano)
		if isFinal {
			sh.RecordCollabToolMetrics(per, finalAgg.Model, aggSrc, finalAgg.MultiAgentVersion, finalAgg.IsSubagent, finalAgg.PendingTools, now.UnixNano())
		}
		if isFinal && simstate.IsMultiAgentSpawnSource(finalAgg.Subagent, finalAgg.ThreadSource, finalAgg.IsSubagent) {
			tKind := "follow_up"
			if rec != nil && rec.MultiAgentTurnKind != "" {
				tKind = rec.MultiAgentTurnKind
			} else if finalAgg.IsFirstTurn {
				tKind = "initial"
			}
			stTag, errKind, abortReason := resolveMultiAgentTerminalTags(obs, failed)
			sh.RecordMultiAgentTurnLifecycle(per, tKind, stTag, errKind, abortReason, now.UnixNano())
		}
	})
}

func (p *IngestPool) stageDrainedObservationOnShutdown(ctx context.Context, obs BridgeWireObservation) {
	if obs.AccountID <= 0 || obs.Kind == ObsKindWSClosed || isTestRequestKind(obs.RequestKind) || obs.IsWSUpgradeRequired() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := p.store.Now()
	nowMs := now.UnixMilli()
	if obs.Kind == ObsKindEncItems {
		if len(obs.EncItems) > 0 {
			casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			if casCtx.Err() == nil {
				p.stateMgr.RecordAccountEncBindings(casCtx, obs.AccountID, obs.EncItems, nowMs)
			}
		}
		return
	}
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()
	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)

	consumeRec := obs.Kind == ObsKindTurnDone
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, consumeRec, failed)
	_, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	if consumeRec && rec != nil {
		defer rec.zeroAll()
	}
	isAux := p.isAuxObservation(obs, rec, "")
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	var meta simstate.ThreadMeta
	if !isAux && metaThreadID != "" {
		if rawL1, okL1 := p.store.PeekL1(simstate.KeyThreadMeta(obs.AccountID, metaThreadID)); okL1 && len(rawL1) > 0 {
			_ = json.Unmarshal(rawL1, &meta)
		}
	}
	if !isAux && (obs.Kind == ObsKindTurnStarted || obs.Kind == ObsKindTurnDone) && !failed && effThreadID != "" && strings.TrimSpace(obs.ResponseID) != "" {
		lin := p.buildResponseLineage(obs, rec, meta, metaThreadID, effThreadID, turnID)
		if b, err := json.Marshal(lin); err == nil {
			p.store.StageDirty(simstate.KeyResponseLineage(obs.AccountID, strings.TrimSpace(obs.ResponseID)), b, simstate.TTLResponseLineage)
		}
	}

	casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if obs.Kind == ObsKindTurnDone && obs.Status != 0 {
		if obs.AccountID > 0 && len(obs.ReasoningItems) > 0 && casCtx.Err() == nil {
			p.stateMgr.RecordAccountEncHashes(casCtx, obs.AccountID, obs.ReasoningItems, nowMs)
			if !isAux && metaThreadID != "" {
				p.stateMgr.MergeReasoningItems(casCtx, obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
			}
		}
		if obs.AccountID > 0 && len(obs.RectifiedEncHashes) > 0 && casCtx.Err() == nil {
			p.stateMgr.EvictAccountEncHashes(casCtx, obs.AccountID, obs.RectifiedEncHashes)
			if !isAux && metaThreadID != "" {
				p.stateMgr.EvictReasoningEncHashes(casCtx, obs.AccountID, metaThreadID, obs.RectifiedEncHashes)
			}
		}
		if telemetryOn && !is401 {
			sm := resolveObsSessionSource(per, rec, meta)
			isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
			totTools := reportableObsToolTotal(obs)
			p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
				sh.RecordTurnMetricsForSession(per, sm.model, sm.sessSrc, isPrewarm, obs, nil, totTools, now.UnixNano())
			})
		}
	}
	if !isAux && metaThreadID != "" && !is401 && casCtx.Err() == nil {
		rollbackFirst := obs.Status == 0 && rec != nil && rec.IsFirstTurn
		clearPending := obs.Kind == ObsKindTurnDone && obs.Status != 0 && !(telemetryOn && !failed && strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "completed") && obs.HasPendingToolCalls)
		_, _, _ = p.stateMgr.UpdateThreadMetaCAS(casCtx, obs.AccountID, metaThreadID, nowMs, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
			changed := simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
			if clearPending && cur.PendingTurn != nil {
				cur.PendingTurn, cur.LastTurnFirstClaimed, changed = nil, false, true
			}
			return changed
		})
	}
}
