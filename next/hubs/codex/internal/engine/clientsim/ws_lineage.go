package clientsim

import (
	"cmp"
	"context"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
)

// WSHandshakeLineage records the wire lineage committed on an outbound HTTP 101
// Responses WebSocket handshake so Frame #1 reuses the exact thread, session,
// window, and turn identifiers without double-leasing WS connection budgets.
type WSHandshakeLineage struct {
	ClientCacheKey  string // prompt_cache_key as the client sent it
	LogicalThreadID string
	ThreadID        string
	SessionID       string
	HeaderSessionID string
	PromptCacheKey  string
	WindowNumber    int
	WindowID        string
	ContextWindowID string
	TurnID          string
	RootTurnID      string
	ParentThreadID  string
	ParentTurnID    string
	Subagent        string
	IsPrewarm       bool
}

// ToLineageOverride converts WSHandshakeLineage into a wiredisguise.LineageOverride.
// When includeTurn is false (Frame #2+ or prewarm handshake), only thread/session
// affinity is preserved so subsequent turns derive fresh turn_id values.
func (l *WSHandshakeLineage) ToLineageOverride(includeTurn bool) *wiredisguise.LineageOverride {
	if l == nil || strings.TrimSpace(l.ThreadID) == "" {
		return nil
	}
	ov := &wiredisguise.LineageOverride{
		ClientCacheKey:  l.ClientCacheKey,
		LogicalThreadID: cmp.Or(strings.TrimSpace(l.LogicalThreadID), strings.TrimSpace(l.ThreadID)),
		ThreadID:        strings.TrimSpace(l.ThreadID),
		SessionID:       strings.TrimSpace(l.SessionID),
		HeaderSessionID: strings.TrimSpace(l.HeaderSessionID),
	}
	if includeTurn {
		ov.PromptCacheKey = strings.TrimSpace(l.PromptCacheKey)
		ov.WindowNumber = l.WindowNumber
		ov.WindowID = strings.TrimSpace(l.WindowID)
		ov.ContextWindowID = strings.TrimSpace(l.ContextWindowID)
		ov.ParentThreadID = strings.TrimSpace(l.ParentThreadID)
		ov.Subagent = strings.TrimSpace(l.Subagent)
		if !l.IsPrewarm {
			ov.TurnID = strings.TrimSpace(l.TurnID)
			ov.RootTurnID = strings.TrimSpace(l.RootTurnID)
			ov.ParentTurnID = strings.TrimSpace(l.ParentTurnID)
		}
	}
	return ov
}

func applyPinnedHandshakeLineage(ids wiredisguise.TurnIdentity, ov wiredisguise.LineageOverride, isPrewarm bool) wiredisguise.TurnIdentity {
	if s := strings.TrimSpace(ov.LogicalThreadID); s != "" {
		ids.LogicalThreadID = s
	}
	if s := strings.TrimSpace(ov.ThreadID); s != "" {
		ids.ThreadID = s
	}
	if s := strings.TrimSpace(ov.SessionID); s != "" {
		ids.SessionID = s
	}
	if s := strings.TrimSpace(ov.HeaderSessionID); s != "" {
		ids.HeaderSessionID = s
	}
	if s := strings.TrimSpace(ov.PromptCacheKey); s != "" && ids.PromptCacheKey == "" {
		ids.PromptCacheKey = s
	}
	if ov.WindowID != "" {
		ids.WindowNumber = ov.WindowNumber
		ids.WindowID = ov.WindowID
	}
	if ov.ContextWindowID != "" {
		ids.ContextWindowID = ov.ContextWindowID
	}
	if !isPrewarm && strings.TrimSpace(ov.TurnID) != "" {
		ids.TurnID = strings.TrimSpace(ov.TurnID)
		if ov.RootTurnID != "" {
			ids.SaltedRootTurn = strings.TrimSpace(ov.RootTurnID)
		}
		ids.SaltedParentTurn = strings.TrimSpace(ov.ParentTurnID)
	}
	parentThr := strings.TrimSpace(ov.ParentThreadID)
	sub := strings.TrimSpace(ov.Subagent)
	if parentThr == "" && sub == "" {
		ids.SaltedParentThread = ""
		ids.SaltedParentTurn = ""
		ids.Subagent = ""
		if !isPrewarm && strings.TrimSpace(ov.RootTurnID) == "" && ids.TurnID != "" {
			ids.SaltedRootTurn = ids.TurnID
		}
		return ids
	}
	if parentThr != "" {
		if strings.EqualFold(parentThr, ids.ThreadID) {
			ids.SaltedParentThread = ""
		} else {
			ids.SaltedParentThread = parentThr
		}
	}
	if sub != "" {
		ids.Subagent = wiredisguise.NormalizeSubagentHeader(sub)
	}
	return ids
}

func captureWSHandshakeLineage(ids wiredisguise.TurnIdentity, env wiredisguise.InboundEnvelope) WSHandshakeLineage {
	turnID, rootTurn, parentTurn := ids.TurnID, ids.SaltedRootTurn, ids.SaltedParentTurn
	if env.IsPrewarm {
		turnID, rootTurn, parentTurn = "", "", ""
	}
	return WSHandshakeLineage{
		ClientCacheKey:  env.ClientPCK,
		LogicalThreadID: cmp.Or(ids.LogicalThreadID, ids.ThreadID),
		ThreadID:        ids.ThreadID,
		SessionID:       ids.SessionID,
		HeaderSessionID: ids.HeaderSessionID,
		PromptCacheKey:  ids.PromptCacheKey,
		WindowNumber:    ids.WindowNumber,
		WindowID:        ids.WindowID,
		ContextWindowID: ids.ContextWindowID,
		TurnID:          turnID,
		RootTurnID:      rootTurn,
		ParentThreadID:  ids.SaltedParentThread,
		ParentTurnID:    parentTurn,
		Subagent:        ids.Subagent,
		IsPrewarm:       env.IsPrewarm,
	}
}

// leavesHandshakeConversation reports whether a later frame names another conversation than its handshake did.
func leavesHandshakeConversation(req UpstreamInput, clientCacheKey string) bool {
	return !req.ReplaceActiveTurn && req.RestoredLineage != nil && req.RestoredLineage.ClientCacheKey != "" &&
		clientCacheKey != "" && clientCacheKey != req.RestoredLineage.ClientCacheKey
}

func buildRestoredLineage(prevLin *simstate.ResponseLineage, env wiredisguise.InboundEnvelope) *wiredisguise.LineageOverride {
	bareSess, hdrSess := splitPooledSessionID(cmp.Or(prevLin.SessionID, prevLin.ThreadID))
	restored := &wiredisguise.LineageOverride{
		LogicalThreadID: prevLin.LogicalThreadID,
		ThreadID:        prevLin.ThreadID,
		SessionID:       bareSess,
		HeaderSessionID: hdrSess,
	}
	if !env.HasActiveUserTurn && !prevLin.IsPrewarm && prevLin.TurnID != "" && env.ClientTurn == "" {
		restored.TurnID = prevLin.TurnID
		restored.RootTurnID = prevLin.RootTurnID
		restored.ParentTurnID = prevLin.ParentTurnID
	}
	return restored
}

func reserveWSBudget(ctx context.Context, svc *bgtelemetry.Service, accountID int64, logicalThr string, cfgMax int, onLocalWS bool) (override, pendingKey string) {
	var rem int
	if onLocalWS {
		rem = svc.RemainingWSConnections(ctx, accountID, cfgMax)
	} else {
		rem, pendingKey = svc.ReserveWSConnectionBudgetForThread(ctx, accountID, logicalThr, cfgMax)
	}
	if rem <= 0 {
		return "-1", pendingKey
	}
	if rem < cfgMax {
		return strconv.Itoa(rem), pendingKey
	}
	return "", pendingKey
}

func wsOnlyString(ws bool, v string) string {
	if !ws {
		return ""
	}
	return strings.TrimSpace(v)
}

func splitPooledSessionID(raw string) (bareUUID, headerVal string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if pfx, bare := codexprim.SplitPrefixedSessionKey(trimmed); pfx != "" {
		return bare, pfx + ":" + bare
	}
	return trimmed, trimmed
}
