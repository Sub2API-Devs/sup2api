package wiredisguise

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

func resolveEntityOrEmpty(salt string, userID, apiKeyID int64, raw string, nowMs int64, forceSalted bool) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return ResolveEntityUUIDv7ForCaller(salt, userID, apiKeyID, raw, 0, nowMs, forceSalted)
}

func resolveSessionOrPrefixedID(salt string, userID, apiKeyID int64, raw string, explicitTsMs, nowMs int64, forceSalted bool) string {
	if pfx, bare := codexprim.SplitPrefixedSessionKey(raw); pfx != "" {
		return pfx + ":" + ResolveEntityUUIDv7ForCaller(salt, userID, apiKeyID, bare, explicitTsMs, nowMs, forceSalted)
	}
	return ResolveEntityUUIDv7ForCaller(salt, userID, apiKeyID, raw, explicitTsMs, nowMs, forceSalted)
}

func statelessTurnTimestamps(salt, seed string, turnStartedMs, nowMs int64) (thrTs, ctxTs, turnTs int64) {
	return DeterministicTurnTimestamps(salt, seed, turnStartedMs, nowMs)
}

func extractInitialWindowNumber(env InboundEnvelope) int {
	if _, n, ok := ParseClientWindowID(env.ClientWin); ok {
		return n
	}
	if env.HasTMWindowNum {
		return env.TMWindowNum
	}
	return 0
}

func deriveTurnUUIDv7(
	salt string,
	apiKeyID int64,
	env InboundEnvelope,
	turnSeed, threadID string,
	winNum int,
	statelessTurnTs, nowMs int64,
	forceSalted bool,
	restored *LineageOverride,
) string {
	switch {
	case env.ClientTurn != "":
		thrTs, _ := codexprim.ExtractUUIDv7UnixMs(threadID)
		return ResolveTurnUUIDv7ForCaller(salt, env.UserID, apiKeyID, env.ClientTurn, statelessTurnTs, thrTs, nowMs, forceSalted)
	case restored != nil && strings.TrimSpace(restored.TurnID) != "":
		return strings.TrimSpace(restored.TurnID)
	case env.ActiveTurnSeed != "":
		turnExplicitTs := statelessTurnTs
		if env.TurnStartedMs < minPlausibleUUIDv7Ms {
			if thrTs, ok := codexprim.ExtractUUIDv7UnixMs(threadID); ok && thrTs >= minPlausibleUUIDv7Ms {
				turnExplicitTs = historicalTurnTimestampMs(salt, threadID, thrTs, winNum, env.ActiveTurnIdx, nowMs)
			}
		}
		return SaltedEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, "turn:"+threadID+":"+env.ActiveTurnSeed, turnExplicitTs, nowMs)
	default:
		return SaltedEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, "turn:"+turnSeed, statelessTurnTs, nowMs)
	}
}

func deriveThreadAndSessionIDs(
	salt string,
	apiKeyID int64,
	env InboundEnvelope,
	turnSeed, saltedParentThread string,
	statelessThrTs, nowMs int64,
	forceSalted bool,
	restored *LineageOverride,
) (threadID, sessionID, sessPrefix, rawClientThr string, sessIsPrefixed bool) {
	sessPrefix, sessRHS := codexprim.SplitPrefixedSessionKey(env.ClientSess)
	sessIsPrefixed = sessPrefix != ""
	isClaudeExplicit := isClaudeExplicitExternalKey(env.ExternalSessKey)
	pckUUID, pckIsV7 := CanonicalUUIDv7At(env.ClientPCK, nowMs)
	if isClaudeExplicit {
		pckIsV7 = false
	}

	convFallback := "body:" + turnSeed
	convExplicitTs := statelessThrTs
	switch {
	case isClaudeExplicit:
		convFallback, convExplicitTs = env.ExternalSessKey, 0
	case env.ClientPCK != "":
		convFallback, convExplicitTs = "pck:"+env.ClientPCK, 0
		if pfx, _ := codexprim.SplitPrefixedSessionKey(env.ClientPCK); pfx == "" && env.AnchorSeed != "" {
			convFallback = "pck:" + env.ClientPCK + ":" + env.AnchorSeed
		}
	case env.ExternalSessKey != "":
		convFallback, convExplicitTs = env.ExternalSessKey, 0
	case env.AnchorSeed != "":
		convFallback, convExplicitTs = env.AnchorSeed, 0
	}

	var resolvedSessID string
	if env.ClientSess != "" && !sessIsPrefixed {
		resolvedSessID = ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, env.ClientSess, 0, nowMs, forceSalted)
	}
	sessMatchesParent := saltedParentThread != "" && resolvedSessID != "" && strings.EqualFold(resolvedSessID, saltedParentThread)

	switch {
	case env.ClientThr != "":
		threadID = ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, env.ClientThr, 0, nowMs, forceSalted)
	case resolvedSessID != "" && !sessMatchesParent:
		threadID = resolvedSessID
	case restored != nil && strings.TrimSpace(restored.ThreadID) != "" &&
		(saltedParentThread == "" || !strings.EqualFold(strings.TrimSpace(restored.ThreadID), saltedParentThread)):
		threadID = strings.TrimSpace(restored.ThreadID)
	case pckIsV7:
		cand := ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, pckUUID, 0, nowMs, forceSalted)
		if saltedParentThread != "" && strings.EqualFold(cand, saltedParentThread) {
			threadID = SaltedEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, "sub_thr:"+saltedParentThread+":"+convFallback, convExplicitTs, nowMs)
		} else {
			threadID = cand
		}
	default:
		seed := convFallback
		if saltedParentThread != "" {
			seed = "sub_thr:" + saltedParentThread + ":" + convFallback
		}
		threadID = SaltedEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, seed, convExplicitTs, nowMs)
	}

	switch {
	case env.ClientSess != "" && sessIsPrefixed:
		sessionID = ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, sessRHS, 0, nowMs, forceSalted)
	case resolvedSessID != "":
		sessionID = resolvedSessID
	case restored != nil && strings.TrimSpace(restored.SessionID) != "":
		sessionID = strings.TrimSpace(restored.SessionID)
	case saltedParentThread != "":
		sessionID = saltedParentThread
	default:
		sessionID = threadID
	}

	rawClientThr = env.ClientThr
	if rawClientThr == "" && !sessIsPrefixed && !sessMatchesParent {
		rawClientThr = env.ClientSess
	}
	if rawClientThr == "" && pckIsV7 && (saltedParentThread == "" || !strings.EqualFold(pckUUID, saltedParentThread)) {
		rawClientThr = pckUUID
	}
	if _, ok := CanonicalUUIDv7At(rawClientThr, nowMs); ok {
		rawClientThr = ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, rawClientThr, 0, nowMs, forceSalted)
	}
	return threadID, sessionID, sessPrefix, rawClientThr, sessIsPrefixed
}

func deriveWindowAndContextIDs(
	salt string,
	apiKeyID int64,
	env InboundEnvelope,
	threadID string,
	statelessCtxTs, turnTsMs, nowMs int64,
	forceSalted bool,
) (winNum int, winID, ctxWinID string) {
	winNum = extractInitialWindowNumber(env)
	winID = threadID + ":" + strconv.Itoa(winNum)
	if env.ClientCtxWin != "" {
		return winNum, winID, ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, env.ClientCtxWin, 0, nowMs, forceSalted)
	}

	threadTsMs, _ := codexprim.ExtractUUIDv7UnixMs(threadID)
	var ctxExplicitTs int64
	if env.ClientThr == "" && env.ClientSess == "" && env.ClientPCK == "" && env.ExternalSessKey == "" && env.AnchorSeed == "" {
		ctxExplicitTs = statelessCtxTs
	}
	if threadTsMs >= minPlausibleUUIDv7Ms && ctxExplicitTs < threadTsMs {
		ctxExplicitTs = historicalWindowTimestampMs(salt, threadID, threadTsMs, winNum, turnTsMs, nowMs)
	}
	return winNum, winID, SaltedEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, "ctxwin:"+winID, ctxExplicitTs, nowMs)
}

func derivePromptCacheAndHeaderSession(
	salt string,
	apiKeyID int64,
	env InboundEnvelope,
	sessionID, saltedParentThread, sessPrefix string,
	sessIsPrefixed bool,
	nowMs int64,
	forceSalted bool,
) (effSessionPrefix, promptCacheKey, headerSessionID string) {
	effSessionPrefix = sessPrefix
	promptCacheKey = sessionID
	headerSessionID = sessionID
	if sessIsPrefixed {
		headerSessionID = sessPrefix + ":" + sessionID
		if env.ClientPCK == "" {
			promptCacheKey = headerSessionID
		}
	}
	if env.ClientPCK == "" {
		if !sessIsPrefixed && (env.IsMemoryKind || strings.EqualFold(env.Subagent, "memory_consolidation")) && saltedParentThread != "" {
			effSessionPrefix = "memory_consolidation"
			promptCacheKey = "memory_consolidation:" + saltedParentThread
		}
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if isClaudeExplicitExternalKey(env.ExternalSessKey) {
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if pfx, _ := codexprim.SplitPrefixedSessionKey(env.ClientPCK); pfx != "" {
		effSessionPrefix = pfx
		promptCacheKey = resolveSessionOrPrefixedID(salt, env.UserID, apiKeyID, env.ClientPCK, 0, nowMs, forceSalted)
		if env.Subagent == "" && !sessIsPrefixed {
			headerSessionID = promptCacheKey
		}
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if !forceSalted {
		if _, ok := CanonicalUUIDv7At(env.ClientPCK, nowMs); ok {
			promptCacheKey = ResolveEntityUUIDv7ForCaller(salt, env.UserID, apiKeyID, env.ClientPCK, 0, nowMs, false)
			return effSessionPrefix, promptCacheKey, headerSessionID
		}
	}
	if env.ClientSess != "" && env.ClientPCK != env.ClientSess {
		promptCacheKey = resolveSessionOrPrefixedID(salt, env.UserID, apiKeyID, env.ClientPCK, 0, nowMs, forceSalted)
	}
	return effSessionPrefix, promptCacheKey, headerSessionID
}

func isClaudeExplicitExternalKey(key string) bool {
	return strings.HasPrefix(key, "cc_sess:") || strings.HasPrefix(key, "cc_sub:")
}

func isUUIDv7AtLeastThread(candidate, threadID string) bool {
	thrTs, okThr := codexprim.ExtractUUIDv7UnixMs(threadID)
	if !okThr {
		return true
	}
	candTs, okCand := codexprim.ExtractUUIDv7UnixMs(candidate)
	return okCand && candTs >= thrTs
}

func recomputeContextWindowID(ids TurnIdentity) string {
	winID := cmp.Or(ids.WindowID, ids.ThreadID+":"+strconv.Itoa(ids.WindowNumber))
	var ctxTs int64
	if thrTs, ok := codexprim.ExtractUUIDv7UnixMs(ids.ThreadID); ok && thrTs >= minPlausibleUUIDv7Ms {
		ctxTs = historicalWindowTimestampMs(ids.Salt, ids.ThreadID, thrTs, ids.WindowNumber, ids.TurnTimestampMs, ids.NowMs)
	}
	return SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "ctxwin:"+winID, ctxTs, ids.NowMs)
}

func deriveInitialSamplingLineage(
	salt, threadID, turnID string,
	env InboundEnvelope,
	forceSalted bool,
	restored *LineageOverride,
) (string, []string, bool, bool) {
	fallbackID := deriveSamplingRequestID(salt, env.ClientSamplingRequestID, threadID, turnID, env.InputItemCount, env.InputTailDigest)
	if restored != nil {
		var preds []string
		if restored.HasPredecessorResponseIDs {
			preds = slices.Clone(restored.PredecessorResponseIDs)
			if preds == nil {
				preds = []string{}
			}
		}
		return cmp.Or(strings.TrimSpace(restored.SamplingRequestID), fallbackID), preds, restored.HasPredecessorResponseIDs, restored.GuardianParentResponseOK
	}
	if !forceSalted && !env.IsToolContinuation && !env.HasClientPredecessorRespIDs {
		return fallbackID, []string{}, true, false
	}
	return fallbackID, nil, false, false
}

func resolveOverrideHeaderSession(ids TurnIdentity, ovHdrSess, ovSess string) string {
	if ovHdrSess != "" {
		if ids.Subagent != "" && !ids.ExplicitPrefixedSession {
			_, bare := codexprim.SplitPrefixedSessionKey(ovHdrSess)
			return bare
		}
		return ovHdrSess
	}
	if ovSess == "" {
		return ids.HeaderSessionID
	}
	if ids.SessionPrefix != "" && (ids.Subagent == "" || ids.ExplicitPrefixedSession) {
		return ids.SessionPrefix + ":" + ovSess
	}
	return ovSess
}

func resolveOverridePromptCacheKey(ids TurnIdentity) string {
	if pfx, _ := codexprim.SplitPrefixedSessionKey(ids.PromptCacheKey); pfx != "" {
		if pfx == "memory_consolidation" && ids.SaltedParentThread != "" {
			return "memory_consolidation:" + ids.SaltedParentThread
		}
		return pfx + ":" + ids.SessionID
	}
	if ids.SessionPrefix == "memory_consolidation" && ids.SaltedParentThread != "" {
		return "memory_consolidation:" + ids.SaltedParentThread
	}
	if ids.SessionPrefix != "" && (ids.Subagent == "" || ids.ExplicitPrefixedSession) {
		return ids.SessionPrefix + ":" + ids.SessionID
	}
	return ids.SessionID
}

func applyOverrideWindowNumbers(ids *TurnIdentity, winNum, minWinNum int, resetZero bool) bool {
	if resetZero {
		changed := ids.WindowNumber != 0
		ids.WindowNumber, ids.MinWindowNumber = 0, 0
		return changed
	}
	changed := false
	if winNum > ids.WindowNumber {
		ids.WindowNumber = winNum
		changed = true
	}
	if minWinNum > ids.WindowNumber {
		ids.MinWindowNumber = minWinNum
		ids.WindowNumber = minWinNum
		changed = true
	} else if minWinNum > ids.MinWindowNumber {
		ids.MinWindowNumber = minWinNum
	}
	return changed
}

func resolveOverrideWindowID(ids TurnIdentity, ovWinID string, threadChanged, winChanged bool) string {
	if ovWinID != "" {
		if _, n, ok := ParseClientWindowID(ovWinID); ok && n < ids.WindowNumber {
			return ids.ThreadID + ":" + strconv.Itoa(ids.WindowNumber)
		}
		return ovWinID
	}
	if threadChanged || winChanged || ids.WindowID == "" {
		return ids.ThreadID + ":" + strconv.Itoa(ids.WindowNumber)
	}
	return ids.WindowID
}
