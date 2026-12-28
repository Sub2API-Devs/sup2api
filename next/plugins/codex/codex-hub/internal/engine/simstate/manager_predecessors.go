package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

const maxClientPredecessorRespIDs = 1024

func (m *Manager) prepareProbeFastPath(ctx context.Context, in PrepareInput, proxyFP, targetURL string, now time.Time, nowMs int64) PrepareOutput {
	pCfg := NormalizePoolConfig(in.SessionPoolSize, in.SessionTTLMinutes, in.TurnPoolSize, in.TurnTTLMinutes)
	dec := m.resolveReadOnlyProbeLineage(ctx, in.AccountID, nowMs, pCfg)
	probeThr, probeTurn := dec.ThreadID, dec.TurnID
	out := PrepareOutput{
		PoolDecision:          dec,
		ReasoningCacheChecked: true,
		ReasoningIDsByEncHash: map[string]string{},
		Meta: PreparedMeta{
			FinalThreadID: probeThr, FinalSessionID: probeThr, FinalTurnID: probeTurn,
			LogicalThreadID: probeThr, EffectiveRequestKind: "probe", AuxHelper: true,
		},
	}
	if in.AccountID > 0 && IsChatGPTCookieTarget(targetURL, m.chatgptHost) {
		out.CookieHeader = m.LoadCookieJar(ctx, in.AccountID, proxyFP).MergedHeaderValueForURL(targetURL, in.ExistingCookie, now)
	}
	base := ObsContext{AccountID: in.AccountID, ProxyFP: proxyFP, ThreadID: probeThr, LogicalThreadID: probeThr, TurnID: probeTurn, RequestKind: "probe", AuxHelper: true}
	out.WSObsMetaValue = base.Encode()
	base.WSPendingKey = strings.TrimSpace(in.WSPendingKey)
	out.ObsHeaderValue = base.Encode()
	return out
}

func (m *Manager) prepareTestPassthrough(ctx context.Context, in PrepareInput, proxyFP, targetURL string, now time.Time) PrepareOutput {
	thr := cmp.Or(strings.TrimSpace(in.LogicalThreadID), strings.TrimSpace(in.RawClientThreadUUID))
	sess := cmp.Or(strings.TrimSpace(in.LogicalSessionID), thr)
	turn := strings.TrimSpace(in.TurnID)
	out := PrepareOutput{
		ReasoningCacheChecked: true,
		ReasoningIDsByEncHash: map[string]string{},
		PoolDecision: PoolDecision{
			ThreadID: thr, SessionID: sess, ParentThreadID: strings.TrimSpace(in.ParentThreadID),
			TurnID: turn, RootTurnID: strings.TrimSpace(in.RootTurnID), ParentTurnID: strings.TrimSpace(in.ParentTurnID),
		},
		Meta: PreparedMeta{
			FinalThreadID: thr, FinalSessionID: sess, FinalTurnID: turn,
			LogicalThreadID: thr, EffectiveRequestKind: "test",
		},
	}
	if in.AccountID > 0 && IsChatGPTCookieTarget(targetURL, m.chatgptHost) {
		out.CookieHeader = m.LoadCookieJar(ctx, in.AccountID, proxyFP).MergedHeaderValueForURL(targetURL, in.ExistingCookie, now)
	}
	base := ObsContext{AccountID: in.AccountID, ProxyFP: proxyFP, ThreadID: thr, LogicalThreadID: thr, TurnID: turn, RequestKind: "test"}
	out.WSObsMetaValue = base.Encode()
	base.WSPendingKey = strings.TrimSpace(in.WSPendingKey)
	out.ObsHeaderValue = base.Encode()
	return out
}

func collectExtraResponseLineageKeys(in PrepareInput, kPrevResp string) []string {
	if in.AccountID <= 0 || in.ForceSalted {
		return nil
	}
	var keys []string
	seen := make(map[string]bool)
	if kPrevResp != "" {
		seen[kPrevResp] = true
	}
	addID := func(id string) {
		k := KeyResponseLineage(in.AccountID, id)
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if gID := strings.TrimSpace(in.RawGuardianParentRespID); gID != "" && codexprim.IsSupportedResponseID(gID) {
		addID(gID)
	}
	if in.HasClientPredecessorRespIDs && len(in.ClientPredecessorRespIDs) > 0 && len(in.ClientPredecessorRespIDs) <= maxClientPredecessorRespIDs {
		allSupported := true
		for _, rawID := range in.ClientPredecessorRespIDs {
			if !codexprim.IsSupportedResponseID(strings.TrimSpace(rawID)) {
				allSupported = false
				break
			}
		}
		if allSupported {
			for _, rawID := range in.ClientPredecessorRespIDs {
				addID(strings.TrimSpace(rawID))
			}
		}
	}
	return keys
}

func (m *Manager) lookupResponseLineage(ctx context.Context, accountID int64, callerScope, respID string, prefetched map[string][]byte) (ResponseLineage, bool) {
	k := KeyResponseLineage(accountID, respID)
	raw := prefetched[k]
	if len(raw) == 0 {
		if l1, ok := m.store.PeekL1(k); ok && len(l1) > 0 {
			raw = l1
		} else if fresh, ok := m.store.GetFresh(ctx, k, TTLResponseLineage); ok && len(fresh) > 0 {
			raw = fresh
		}
	}
	if len(raw) == 0 {
		return ResponseLineage{}, false
	}
	var lin ResponseLineage
	if json.Unmarshal(raw, &lin) != nil || strings.TrimSpace(lin.ThreadID) == "" || !callerScopeAllows(lin.CallerScope, callerScope) {
		return ResponseLineage{}, false
	}
	return lin, true
}

func (m *Manager) resolveTurnPredecessorsAndGuardian(
	ctx context.Context,
	in PrepareInput,
	out *PrepareOutput,
	preMeta ThreadMeta,
	logicalInput, reqKind string,
	isAux bool,
	prefetched map[string][]byte,
) {
	out.PredecessorResponseIDs = nil
	out.HasPredecessorResponseIDs = false
	out.GuardianParentResponseOK = false

	isTurnReq := !in.IsPrewarm && !isAux && (reqKind == "" || strings.EqualFold(reqKind, "turn"))
	if !isTurnReq || out.CrossAccountFailover {
		return
	}

	if gID := strings.TrimSpace(in.RawGuardianParentRespID); gID != "" && in.AccountID > 0 && codexprim.IsSupportedResponseID(gID) {
		if _, ok := m.lookupResponseLineage(ctx, in.AccountID, in.CallerScope, gID, prefetched); ok {
			out.GuardianParentResponseOK = true
		}
	}

	if in.HasClientPredecessorRespIDs {
		if len(in.ClientPredecessorRespIDs) == 0 {
			out.PredecessorResponseIDs = []string{}
			out.HasPredecessorResponseIDs = true
			return
		}
		if in.AccountID <= 0 || len(in.ClientPredecessorRespIDs) > maxClientPredecessorRespIDs {
			return
		}
		verified := make([]string, 0, len(in.ClientPredecessorRespIDs))
		for _, rawID := range in.ClientPredecessorRespIDs {
			id := strings.TrimSpace(rawID)
			if !codexprim.IsSupportedResponseID(id) {
				return
			}
			lin, ok := m.lookupResponseLineage(ctx, in.AccountID, in.CallerScope, id, prefetched)
			if !ok {
				return
			}
			matchesThread := (out.Meta.FinalThreadID != "" && strings.EqualFold(lin.ThreadID, out.Meta.FinalThreadID)) ||
				(logicalInput != "" && strings.EqualFold(lin.LogicalThreadID, logicalInput)) ||
				(out.Meta.LogicalThreadID != "" && strings.EqualFold(lin.LogicalThreadID, out.Meta.LogicalThreadID))
			if !matchesThread {
				return
			}
			verified = append(verified, id)
		}
		out.PredecessorResponseIDs = verified
		out.HasPredecessorResponseIDs = true
		return
	}

	sameTurn := (out.PoolDecision.TurnID != "" && strings.EqualFold(out.PoolDecision.TurnID, preMeta.LastTurnID)) ||
		(out.Meta.FinalTurnID != "" && strings.EqualFold(out.Meta.FinalTurnID, preMeta.LastTurnID))
	isCont := in.IsToolContinuation || (out.LookupPrevTurn != nil && !out.LookupPrevTurn.IsPrewarm &&
		out.LookupPrevTurn.TurnID != "" && !in.ThreadOnlyPrev && strings.EqualFold(out.Meta.FinalTurnID, out.LookupPrevTurn.TurnID))
	isStep2Plus := sameTurn && (isCont || preMeta.LastStepFailed || preMeta.LastResponseID != "")
	if !isStep2Plus {
		out.PredecessorResponseIDs = []string{}
		out.HasPredecessorResponseIDs = true
		return
	}
	if !preMeta.LastStepFailed && codexprim.IsSupportedResponseID(preMeta.LastResponseID) {
		out.PredecessorResponseIDs = []string{preMeta.LastResponseID}
		out.HasPredecessorResponseIDs = true
	}
}
