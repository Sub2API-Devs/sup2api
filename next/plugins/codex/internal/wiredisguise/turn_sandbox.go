package wiredisguise

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
)

const maxTurnTriggerBytes = 128

var officialSandboxTags = map[string]bool{
	"none":             true,
	"external":         true,
	"seatbelt":         true,
	"seccomp":          true,
	"windows_sandbox":  true,
	"windows_elevated": true,
	"windows_mxc":      true,
}

// SandboxForUserAgent derives the effective and explicit sandbox tags for ua.
func SandboxForUserAgent(ua string) (sandbox, explicit string) {
	if strings.Contains(ua, "(") {
		if exp := codexprim.DefaultSandboxForOSFamily(codexprim.ClassifyOSFamily(ua)); exp != "" {
			return exp, exp
		}
	}
	return persona.HostSandbox(), ""
}

func sandboxOSFamily(s string) string {
	switch s {
	case "seatbelt":
		return "macos"
	case "windows_sandbox", "windows_elevated", "windows_mxc":
		return "windows"
	case "seccomp":
		return "linux"
	default:
		return ""
	}
}

func alignTurnSandbox(rawClientSandbox string, ids TurnIdentity) string {
	eff := ids.effectiveSandbox()
	target := cmp.Or(ids.ExplicitSandbox, eff)
	trimmed := strings.TrimSpace(rawClientSandbox)
	if trimmed == "" {
		return target
	}
	switch trimmed {
	case "landlock", "bwrap", "linux_bubblewrap", "linux":
		trimmed = "seccomp"
	case "windows", "windows_restricted_token":
		trimmed = "windows_sandbox"
	}
	if !officialSandboxTags[trimmed] {
		return target
	}
	if target != "" && target != "none" && (trimmed == "none" || trimmed == "external") {
		return target
	}
	inFam := sandboxOSFamily(trimmed)
	targetFam := sandboxOSFamily(target)
	if inFam != "" && targetFam != "" && inFam != targetFam {
		return target
	}
	return trimmed
}

// NormalizeSubagentHeader normalizes inbound x-openai-subagent values.
func NormalizeSubagentHeader(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "collab", "thread_spawn":
		return "collab_spawn"
	case "collab_spawn", "review", "compact", "memory_consolidation", "guardian":
		return s
	default:
		return ""
	}
}

func subagentKindForHeader(subagent string) string {
	switch subagent {
	case "collab_spawn":
		return "thread_spawn"
	case "review", "compact", "memory_consolidation":
		return subagent
	default:
		return ""
	}
}

func isValidSubagentKind(s string) bool {
	switch s {
	case "thread_spawn", "review", "compact", "memory_consolidation", "other":
		return true
	default:
		return false
	}
}

// NormalizeTurnRequestKind normalizes request_kind to one of the 4 official CodexResponsesRequestKind variants.
func NormalizeTurnRequestKind(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "turn", "prewarm", "compaction", "memory":
		return s
	default:
		return "turn"
	}
}

func resolveTurnSandboxMode(raw any, exists bool, finalSandbox string) string {
	defaultMode := "workspace-write"
	if finalSandbox == "none" {
		defaultMode = "danger-full-access"
	}
	if !exists || raw == "" {
		return defaultMode
	}
	sm, ok := normalizeTurnSandboxMode(raw)
	if !ok {
		return "workspace-write"
	}
	if finalSandbox != "none" && finalSandbox != "external" && (sm == "danger-full-access" || sm == "external-sandbox") {
		return "workspace-write"
	}
	return sm
}

func normalizeTurnSandboxMode(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	switch norm := strings.ToLower(strings.TrimSpace(s)); norm {
	case "read-only", "workspace-write", "danger-full-access", "external-sandbox":
		return norm, true
	default:
		return "", false
	}
}

// NormalizeHistoryInitialization normalizes history_initialization to one of the 6 official variants.
func NormalizeHistoryInitialization(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	switch norm := strings.ToLower(strings.TrimSpace(s)); norm {
	case "new", "cleared", "cold_resume", "warm_fork", "cold_fork", "supplied_history":
		return norm, true
	case "resumed":
		return "cold_resume", true
	case "forked":
		return "warm_fork", true
	default:
		return "", false
	}
}

func normalizeWorkspaceKind(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	switch norm := strings.ToLower(strings.TrimSpace(s)); norm {
	case "projectless", "project":
		return norm, true
	default:
		return "", false
	}
}

func normalizeThreadSource(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || len(trimmed) > 64 {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return ""
		}
	}
	return trimmed
}

func normalizeTurnTrigger(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || len(trimmed) > maxTurnTriggerBytes {
		return "", false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < ' ' || trimmed[i] == 0x7f {
			return "", false
		}
	}
	return trimmed, true
}

func isValidRootAgentPath(s string) bool {
	if s == "/root" || s == "/morpheus" {
		return true
	}
	rest, ok := strings.CutPrefix(s, "/root/")
	if !ok || rest == "" || strings.HasSuffix(rest, "/") {
		return false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == "root" {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

func isValidChildAgentPath(s string) bool {
	return strings.HasPrefix(s, "/root/") && isValidRootAgentPath(s)
}

func shortAlnumLower(seed string) string {
	return codexprim.ShortSHA256Hex("sub2api-agent-seg:"+strings.ToLower(strings.TrimSpace(seed)), 4)
}

func applyNonTurnExecutionFields(m map[string]any, reqKind, finalSandbox, lockedHI string, hasLockedHI, isGuardian, isSubagentTurn bool) {
	if rawSM, exists := m["sandbox_mode"]; exists {
		if rawSM == "" {
			m["sandbox_mode"] = "workspace-write"
		} else {
			m["sandbox_mode"] = resolveTurnSandboxMode(rawSM, true, finalSandbox)
		}
	}
	if _, exists := m["history_initialization"]; exists {
		if hasLockedHI {
			m["history_initialization"] = lockedHI
		} else if hi, ok := NormalizeHistoryInitialization(m["history_initialization"]); ok {
			m["history_initialization"] = hi
		} else {
			m["history_initialization"] = "new"
		}
	}
	if isGuardian {
		m["thread_source"] = "guardian_review"
		m["turn_trigger"] = "guardian_review"
		delete(m, "workspace_kind")
		return
	}
	if _, exists := m["thread_source"]; exists {
		if ts := normalizeThreadSource(m["thread_source"]); ts != "" {
			m["thread_source"] = ts
		} else {
			delete(m, "thread_source")
		}
	}
	if rawTT, exists := m["turn_trigger"]; exists {
		if tt, ok := normalizeTurnTrigger(rawTT); ok {
			m["turn_trigger"] = tt
		} else {
			delete(m, "turn_trigger")
		}
	}
	if isSubagentTurn || reqKind == "compaction" {
		if wk, ok := normalizeWorkspaceKind(m["workspace_kind"]); ok && !isSubagentTurn {
			m["workspace_kind"] = wk
		} else {
			delete(m, "workspace_kind")
		}
	} else if rawWK, exists := m["workspace_kind"]; exists {
		if wk, ok := normalizeWorkspaceKind(rawWK); ok {
			m["workspace_kind"] = wk
		} else {
			delete(m, "workspace_kind")
		}
	}
}
