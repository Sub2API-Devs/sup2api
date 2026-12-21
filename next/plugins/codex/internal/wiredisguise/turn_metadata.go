package wiredisguise

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
)

func applyTurnMetadataLineageAndTiming(
	m map[string]any,
	ids TurnIdentity,
	saltedParentThread, saltedParentTurn, saltedRootTurn string,
	nowMs int64,
	prewarm bool,
) {
	if saltedParentThread != "" {
		m["parent_thread_id"] = saltedParentThread
		delete(m, "forked_from_thread_id")
		delete(m, "forked_from_ordinal_exclusive")
	} else if f, ok := m["forked_from_thread_id"].(string); ok && strings.TrimSpace(f) != "" {
		m["forked_from_thread_id"] = ResolveEntityUUIDv7(ids.Salt, ids.ApiKeyID, f, 0, nowMs, ids.ForceSalted)
	} else {
		delete(m, "forked_from_thread_id")
		delete(m, "forked_from_ordinal_exclusive")
	}
	if _, hasFork := m["forked_from_thread_id"]; !hasFork {
		delete(m, "forked_from_ordinal_exclusive")
	} else if ordVal, exists := m["forked_from_ordinal_exclusive"]; exists {
		if ord, ok := parseNonNegativeInt64(ordVal); ok {
			m["forked_from_ordinal_exclusive"] = ord
		} else {
			delete(m, "forked_from_ordinal_exclusive")
		}
	}
	if saltedParentTurn != "" {
		m["parent_turn_id"] = saltedParentTurn
	} else {
		delete(m, "parent_turn_id")
	}
	if saltedRootTurn != "" {
		m["root_turn_id"] = saltedRootTurn
	} else {
		delete(m, "root_turn_id")
	}

	if prewarm {
		return
	}
	_, hadTurnStart := m["turn_started_at_unix_ms"]
	turnIDTs := uuidV7TimestampMs(ids.TurnID)
	effTurnFloor := turnIDTs
	if nowMs >= minPlausibleUUIDv7Ms && effTurnFloor > nowMs {
		effTurnFloor = nowMs
	}
	if ts, ok := parseValidTurnStartMs(m["turn_started_at_unix_ms"], nowMs); ok {
		if nowMs >= minPlausibleUUIDv7Ms && ts > nowMs {
			ts = nowMs
		}
		m["turn_started_at_unix_ms"] = max(ts, effTurnFloor)
		return
	}
	delete(m, "turn_started_at_unix_ms")
	if nowMs > 0 {
		m["turn_started_at_unix_ms"] = max(nowMs, effTurnFloor)
	} else if hadTurnStart && max(ids.TurnTimestampMs, turnIDTs) >= minPlausibleUUIDv7Ms {
		m["turn_started_at_unix_ms"] = max(ids.TurnTimestampMs, turnIDTs)
	}
}

func applyTurnMetadataSubagentKind(m map[string]any, subagent, saltedParentThread string, isGuardian, isSubagentTurn bool) {
	if isGuardian || !isSubagentTurn {
		delete(m, "subagent_kind")
		return
	}
	rawSK, ok := m["subagent_kind"].(string)
	normSK := strings.ToLower(strings.TrimSpace(rawSK))
	switch {
	case ok && isValidSubagentKind(normSK):
		m["subagent_kind"] = normSK
	case subagentKindForHeader(subagent) != "":
		m["subagent_kind"] = subagentKindForHeader(subagent)
	case saltedParentThread != "":
		m["subagent_kind"] = "thread_spawn"
	default:
		delete(m, "subagent_kind")
	}
}

func applyTurnMetadataExecutionFields(
	m map[string]any,
	ids TurnIdentity,
	reqKind, subagent, finalSandbox string,
	prewarm, isGuardian, isSubagentTurn bool,
) {
	orig := ids.effectiveOriginator()
	lockedHI, hasLockedHI := NormalizeHistoryInitialization(ids.LockedHistoryInit)
	if reqKind != "turn" && !prewarm {
		applyNonTurnExecutionFields(m, reqKind, finalSandbox, lockedHI, hasLockedHI, isGuardian, isSubagentTurn)
		return
	}

	rawSM, hasSM := m["sandbox_mode"]
	m["sandbox_mode"] = resolveTurnSandboxMode(rawSM, hasSM, finalSandbox)
	if hasLockedHI {
		m["history_initialization"] = lockedHI
	} else if hi, ok := NormalizeHistoryInitialization(m["history_initialization"]); ok {
		m["history_initialization"] = hi
	} else {
		m["history_initialization"] = "new"
	}
	if isGuardian {
		m["thread_source"] = "guardian_review"
		if prewarm {
			delete(m, "turn_trigger")
		} else {
			m["turn_trigger"] = "guardian_review"
		}
		delete(m, "workspace_kind")
		return
	}
	existingTS := normalizeThreadSource(m["thread_source"])
	switch {
	case isSubagentTurn && (existingTS == "" || existingTS == "user"):
		m["thread_source"] = "subagent"
	case existingTS == "":
		m["thread_source"] = "user"
	default:
		m["thread_source"] = existingTS
	}
	ts, _ := m["thread_source"].(string)
	if prewarm {
		delete(m, "turn_trigger")
		delete(m, "workspace_kind")
		return
	}
	if tt, ok := normalizeTurnTrigger(m["turn_trigger"]); ok {
		m["turn_trigger"] = tt
	} else {
		switch {
		case strings.EqualFold(subagent, "memory_consolidation"):
			m["turn_trigger"] = "memory_consolidation"
		case isSubagentTurn || ts != "user":
			delete(m, "turn_trigger")
		case orig == persona.DefaultOriginator:
			m["turn_trigger"] = "user"
		case orig == persona.LegacyOriginator || orig == "codex_exec":
			m["turn_trigger"] = "exec"
		default:
			delete(m, "turn_trigger")
		}
	}
	if isSubagentTurn || ts != "user" {
		delete(m, "workspace_kind")
		return
	}
	if rawWK, exists := m["workspace_kind"]; exists {
		if wk, ok := normalizeWorkspaceKind(rawWK); ok {
			m["workspace_kind"] = wk
		} else if orig == persona.DefaultOriginator {
			m["workspace_kind"] = "projectless"
		} else {
			delete(m, "workspace_kind")
		}
	} else if orig == persona.DefaultOriginator {
		m["workspace_kind"] = "projectless"
	}
}

func applyTurnMetadataAgentAndFlags(
	m map[string]any,
	ids TurnIdentity,
	subagent, saltedParentThread, model, reasoningEffort, reqKind string,
	responsesLite, prewarm, isGuardian bool,
) {
	if _, exists := m["analytics_enabled"]; reqKind == "turn" || prewarm || exists {
		m["analytics_enabled"] = !ids.TelemetryDisabled
	}

	skStr, _ := m["subagent_kind"].(string)
	needsChild := !isGuardian && (skStr == "thread_spawn" || subagent == "collab_spawn" ||
		(saltedParentThread != "" && subagent != "review" && subagent != "compact" && subagent != "memory_consolidation"))
	rawAgentName, _ := m["agent_name"].(string)
	trimmedName := strings.TrimSpace(rawAgentName)
	switch {
	case needsChild && isValidChildAgentPath(trimmedName):
		m["agent_name"] = trimmedName
	case needsChild:
		m["agent_name"] = "/root/agent_" + shortAlnumLower(ids.ThreadID)
	case isValidRootAgentPath(trimmedName):
		m["agent_name"] = trimmedName
	default:
		m["agent_name"] = "/root"
	}

	defaultReplReview := ModelProfileFor(model).NodeReplAutoReviewRequired
	for _, entry := range []struct {
		key string
		def bool
	}{
		{"auto_review_enabled", false},
		{"node_repl_auto_review_required", defaultReplReview},
		{"node_repl_disabled", false},
	} {
		if v, exists := m[entry.key]; exists {
			if _, ok := v.(bool); !ok {
				m[entry.key] = entry.def
			}
		} else {
			m[entry.key] = entry.def
		}
	}
	for _, key := range []string{"guardian_recorded_items", "history_ingest_requested"} {
		if b, ok := m[key].(bool); ok && b {
			m[key] = true
		} else {
			delete(m, key)
		}
	}
	sanitizeToolNamespacesInfo(m, responsesLite)
	if cmpVal, exists := m["compaction"]; exists {
		if cmpMap, ok := cmpVal.(map[string]any); !ok || cmpMap == nil {
			delete(m, "compaction")
		}
	}
	if reqKind != "compaction" {
		if model != "" {
			m["model"] = model
		}
		if reasoningEffort != "" {
			m["reasoning_effort"] = reasoningEffort
		}
	}
}

func mergeTurnMetadataMap(
	m map[string]any,
	ids TurnIdentity,
	saltedParentThread, saltedParentTurn, saltedRootTurn string,
	subagent, model, reasoningEffort string,
	responsesLite bool,
	nowMs int64,
	prewarm, isGuardian bool,
) (headerJSON, bodyJSON, effReqKind string) {
	if m == nil {
		m = make(map[string]any, 16)
	} else {
		for k := range m {
			if !knownTurnMetadataKeys[k] {
				delete(m, k)
			}
		}
	}
	rawReqKind, _ := m["request_kind"].(string)
	wasThreadTitle := strings.EqualFold(strings.TrimSpace(rawReqKind), "thread_title")
	reqKind := NormalizeTurnRequestKind(rawReqKind)
	if wasThreadTitle && normalizeThreadSource(m["thread_source"]) == "" {
		m["thread_source"] = "thread_title"
	}
	if prewarm {
		reqKind = "prewarm"
		for _, k := range []string{"root_turn_id", "turn_trigger", "turn_started_at_unix_ms", "workspace_kind"} {
			delete(m, k)
		}
	}
	if reqKind == "memory" {
		return buildStage1MemoryTurnMetadata(m, ids, saltedRootTurn)
	}

	m["request_kind"] = reqKind
	m["installation_id"] = ids.InstallationID
	m["session_id"] = ids.SessionID
	m["thread_id"] = ids.ThreadID
	m["window_id"] = ids.WindowID
	m["window_number"] = ids.WindowNumber
	m["context_window_id"] = ids.ContextWindowID
	m["turn_id"] = ids.TurnID
	if prewarm {
		m["turn_id"] = ""
	}
	applyTurnMetadataLineageAndTiming(m, ids, saltedParentThread, saltedParentTurn, saltedRootTurn, nowMs, prewarm)

	effSandbox := ids.effectiveSandbox()
	existingSB, _ := m["sandbox"].(string)
	finalSandbox := alignTurnSandbox(existingSB, ids)
	m["sandbox"] = finalSandbox

	isSubagentTurn := (!isGuardian && subagent != "") || saltedParentThread != ""
	applyTurnMetadataSubagentKind(m, subagent, saltedParentThread, isGuardian, isSubagentTurn)
	applyTurnMetadataExecutionFields(m, ids, reqKind, subagent, finalSandbox, prewarm, isGuardian, isSubagentTurn)
	applyTurnMetadataAgentAndFlags(m, ids, subagent, saltedParentThread, model, reasoningEffort, reqKind, responsesLite, prewarm, isGuardian)

	bodyJSON = fitTurnMetadataASCII(m, true, effSandbox)
	headerJSON = fitTurnMetadataASCII(m, false, effSandbox)
	return headerJSON, bodyJSON, reqKind
}
