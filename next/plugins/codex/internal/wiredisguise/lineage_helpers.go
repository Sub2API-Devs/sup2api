package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

func resolveEntityOrEmpty(salt string, apiKeyID int64, raw string, nowMs int64, forceSalted bool) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return ResolveEntityUUIDv7(salt, apiKeyID, raw, 0, nowMs, forceSalted)
}

func resolveSessionOrPrefixedID(salt string, apiKeyID int64, raw string, explicitTsMs, nowMs int64, forceSalted bool) string {
	if pfx, bare := codexprim.SplitPrefixedSessionKey(raw); pfx != "" {
		return pfx + ":" + ResolveEntityUUIDv7(salt, apiKeyID, bare, explicitTsMs, nowMs, forceSalted)
	}
	return ResolveEntityUUIDv7(salt, apiKeyID, raw, explicitTsMs, nowMs, forceSalted)
}

func statelessTurnTimestamps(turnStartedMs, nowMs int64) (thrTs, ctxTs, turnTs int64) {
	refStartMs := nowMs
	if turnStartedMs >= minPlausibleUUIDv7Ms {
		refStartMs = turnStartedMs
		if nowMs >= minPlausibleUUIDv7Ms && refStartMs > nowMs {
			refStartMs = nowMs
		}
	}
	if refStartMs < minPlausibleUUIDv7Ms {
		return 0, 0, 0
	}
	return refStartMs - 9, refStartMs - 4, refStartMs - 1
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
		return ResolveEntityUUIDv7(salt, apiKeyID, env.ClientTurn, 0, nowMs, forceSalted)
	case restored != nil && strings.TrimSpace(restored.TurnID) != "":
		return strings.TrimSpace(restored.TurnID)
	case env.ActiveTurnSeed != "":
		turnExplicitTs := statelessTurnTs
		if env.TurnStartedMs < minPlausibleUUIDv7Ms {
			if thrTs, ok := codexprim.ExtractUUIDv7UnixMs(threadID); ok && thrTs >= minPlausibleUUIDv7Ms {
				turnExplicitTs = thrTs + int64(winNum)*1000 + 100 + int64(env.ActiveTurnIdx)*1000
			}
		}
		return SaltedEntityUUIDv7(salt, apiKeyID, "turn:"+threadID+":"+env.ActiveTurnSeed, turnExplicitTs, nowMs)
	default:
		return SaltedEntityUUIDv7(salt, apiKeyID, "turn:"+turnSeed, statelessTurnTs, nowMs)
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
	case env.ExternalSessKey != "":
		convFallback, convExplicitTs = env.ExternalSessKey, 0
	case env.AnchorSeed != "":
		convFallback, convExplicitTs = env.AnchorSeed, 0
	}

	var resolvedSessID string
	if env.ClientSess != "" && !sessIsPrefixed {
		resolvedSessID = ResolveEntityUUIDv7(salt, apiKeyID, env.ClientSess, 0, nowMs, forceSalted)
	}
	sessMatchesParent := saltedParentThread != "" && resolvedSessID != "" && strings.EqualFold(resolvedSessID, saltedParentThread)

	switch {
	case env.ClientThr != "":
		threadID = ResolveEntityUUIDv7(salt, apiKeyID, env.ClientThr, 0, nowMs, forceSalted)
	case resolvedSessID != "" && !sessMatchesParent:
		threadID = resolvedSessID
	case restored != nil && strings.TrimSpace(restored.ThreadID) != "" &&
		(saltedParentThread == "" || !strings.EqualFold(strings.TrimSpace(restored.ThreadID), saltedParentThread)):
		threadID = strings.TrimSpace(restored.ThreadID)
	case pckIsV7:
		cand := ResolveEntityUUIDv7(salt, apiKeyID, pckUUID, 0, nowMs, forceSalted)
		if saltedParentThread != "" && strings.EqualFold(cand, saltedParentThread) {
			threadID = SaltedEntityUUIDv7(salt, apiKeyID, "sub_thr:"+saltedParentThread+":"+convFallback, convExplicitTs, nowMs)
		} else {
			threadID = cand
		}
	default:
		seed := convFallback
		if saltedParentThread != "" {
			seed = "sub_thr:" + saltedParentThread + ":" + convFallback
		}
		threadID = SaltedEntityUUIDv7(salt, apiKeyID, seed, convExplicitTs, nowMs)
	}

	switch {
	case env.ClientSess != "" && sessIsPrefixed:
		sessionID = ResolveEntityUUIDv7(salt, apiKeyID, sessRHS, 0, nowMs, forceSalted)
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
		return winNum, winID, ResolveEntityUUIDv7(salt, apiKeyID, env.ClientCtxWin, 0, nowMs, forceSalted)
	}

	threadTsMs, _ := codexprim.ExtractUUIDv7UnixMs(threadID)
	var ctxExplicitTs int64
	if env.ClientThr == "" && env.ClientSess == "" && env.ClientPCK == "" && env.ExternalSessKey == "" && env.AnchorSeed == "" {
		ctxExplicitTs = statelessCtxTs
	}
	if threadTsMs >= minPlausibleUUIDv7Ms && ctxExplicitTs < threadTsMs {
		ctxExplicitTs = threadTsMs + int64(winNum)*1000
		if turnTsMs > threadTsMs && ctxExplicitTs >= turnTsMs {
			ctxExplicitTs = threadTsMs
		}
	}
	return winNum, winID, SaltedEntityUUIDv7(salt, apiKeyID, "ctxwin:"+winID, ctxExplicitTs, nowMs)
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
		promptCacheKey = resolveSessionOrPrefixedID(salt, apiKeyID, env.ClientPCK, 0, nowMs, forceSalted)
		if env.Subagent == "" && !sessIsPrefixed {
			headerSessionID = promptCacheKey
		}
		return effSessionPrefix, promptCacheKey, headerSessionID
	}
	if !forceSalted {
		if pckUUID, ok := CanonicalUUIDv7At(env.ClientPCK, nowMs); ok {
			return effSessionPrefix, pckUUID, headerSessionID
		}
	}
	if env.ClientSess != "" && env.ClientPCK != env.ClientSess {
		promptCacheKey = resolveSessionOrPrefixedID(salt, apiKeyID, env.ClientPCK, 0, nowMs, forceSalted)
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
		ctxTs = thrTs + int64(ids.WindowNumber)*1000
		if ids.TurnTimestampMs > thrTs && ctxTs >= ids.TurnTimestampMs {
			ctxTs = thrTs
		}
	}
	return SaltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "ctxwin:"+winID, ctxTs, ids.NowMs)
}
