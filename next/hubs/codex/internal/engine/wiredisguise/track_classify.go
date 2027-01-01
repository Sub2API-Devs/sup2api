package wiredisguise

import (
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func isOfficialCodexOriginator(orig string) bool {
	lower := strings.ToLower(strings.TrimSpace(orig))
	if lower == "" {
		return false
	}
	return strings.HasPrefix(lower, "codex_") ||
		strings.HasPrefix(lower, "codex-") ||
		strings.HasPrefix(lower, "codex ")
}

const turnStateMarker = "x-codex-turn-state"

func hasCodexMarker(cm gjson.Result, inboundHeaders map[string]string, key string) bool {
	return strings.TrimSpace(cm.Get(key).Str) != "" || codexprim.LookupHeaderCI(inboundHeaders, key) != ""
}

// hasOfficialCodexHeaderMarkers looks at the headers and the client_metadata keys only an official client sets.
// turnStateMarker is not one of them: the Hub returns it to every caller and puts the handshake's value into turns.
func hasOfficialCodexHeaderMarkers(cm gjson.Result, inboundHeaders map[string]string) bool {
	if isOfficialCodexOriginator(firstNonEmpty(cm.Get("originator").Str, codexprim.LookupHeaderCI(inboundHeaders, "originator"))) {
		return true
	}
	for _, key := range []string{
		"x-codex-window-id",
		"x-codex-installation-id",
		"x-codex-guardian",
		"x-openai-subagent",
		"x-openai-memgen-request",
	} {
		if hasCodexMarker(cm, inboundHeaders, key) {
			return true
		}
	}
	return false
}

func isNativeCodexLeadingItem(elem gjson.Result) bool {
	if !elem.IsObject() {
		return false
	}
	switch strings.TrimSpace(elem.Get("type").Str) {
	case "additional_tools", "context_compaction", "compaction", "compaction_summary", "agent_message":
		return true
	default:
		return false
	}
}

func joinMessageContentText(content gjson.Result) string {
	if content.Type == gjson.String {
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		t := part.Get("text")
		if t.Type != gjson.String || t.Str == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(t.Str)
	}
	return sb.String()
}

func startsWithOfficialPrefixBlock(text string) bool {
	trimmed := trimLeadingASCIIWhitespace(text)
	if isOfficialCodexBaseInstructions(trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, permissionsInstructionsMarker) && strings.Contains(trimmed, permsBlockClose) {
		return true
	}
	return strings.HasPrefix(trimmed, envContextMarker) && strings.Contains(trimmed, envContextClose)
}

func hasOfficialCodexInputMarkers(root, inField gjson.Result, supportsEffortUpdates bool) bool {
	if instr := root.Get("instructions"); instr.Type == gjson.String && isOfficialCodexBaseInstructions(instr.Str) {
		return true
	}
	if inField.Type == gjson.String {
		return startsWithOfficialPrefixBlock(inField.Str)
	}
	var items []gjson.Result
	if inField.IsObject() {
		items = []gjson.Result{inField}
	} else if inField.IsArray() {
		items, _ = filterConfigurationUpdates(inField.Array(), supportsEffortUpdates)
	}
	return leadingItemsHaveOfficialMarkers(items)
}

func leadingItemsHaveOfficialMarkers(items []gjson.Result) bool {
	for idx, item := range items {
		if !item.IsObject() {
			return false
		}
		if idx == 0 && isNativeCodexLeadingItem(item) {
			return true
		}
		typ := strings.TrimSpace(item.Get("type").Str)
		if typ != "" && typ != "message" {
			return false
		}
		if item.Get("internal_chat_message_metadata_passthrough").IsObject() || item.Get("encrypted_content").Exists() {
			return true
		}
		txt := joinMessageContentText(item.Get("content"))
		if startsWithOfficialPrefixBlock(txt) {
			return true
		}
		role := item.Get("role").Str
		if role != "developer" && role != "system" {
			return false
		}
	}
	return false
}

// isOfficialCodexSender reports whether an official client sent the request; only its <environment_context> is normalized.
// It goes by the headers and client_metadata. Top-level base instructions are the one exception in the body: older
// clients identify themselves only by the originator header, which the core does not forward. Input never counts, as
// anyone may quote an official prompt there; isOfficialCodexTrack1 looks at it, but only picks the layout.
func isOfficialCodexSender(root, cm gjson.Result, inboundHeaders map[string]string, hasCodexTurnMeta bool) bool {
	return hasCodexTurnMeta || hasOfficialCodexHeaderMarkers(cm, inboundHeaders) ||
		isOfficialCodexTopInstructions(root.Get("instructions").Str)
}

// otherOfficialInstructionOpenings are the remaining openings of the base instructions in the openai/codex history, as
// written there. isOfficialCodexBaseInstructions leaves them out because it also picks the layout, which stays as it is.
var otherOfficialInstructionOpenings = [...]string{
	"You are GPT-5.1 running in the Codex CLI, a terminal-based coding assistant.",                                            // since 0.58.0
	"You are GPT-5.2 running in the Codex CLI, a terminal-based coding assistant.",                                            // since 0.70.0
	"You are Swiftfox. You are running as a coding agent in the Codex CLI on a user's computer.",                              // 0.35.0 alphas
	"You are operating as and within the Codex CLI, an open-source, terminal-based agentic coding assistant built by OpenAI.", // 0.13.0 to 0.14.0
	"Please resolve the user's task by editing and testing the code files in your current code execution session.",            // up to 0.12.0
	"You are operating as and within the Codex CLI, a terminal-based agentic coding assistant built by OpenAI.",               // TypeScript CLI
}

// isOfficialCodexTopInstructions reports whether top-level instructions begin like those of any official client version.
func isOfficialCodexTopInstructions(text string) bool {
	if isOfficialCodexBaseInstructions(text) {
		return true
	}
	trimmed := trimLeadingASCIIWhitespace(text)
	return slices.ContainsFunc(otherOfficialInstructionOpenings[:], func(opening string) bool {
		return strings.HasPrefix(trimmed, opening)
	})
}

// isOfficialCodexTrack1 picks the layout: message structure and tools stay as sent (Track 1) instead of being wrapped as
// isolated_dynamic_tools (Track 2). It does not tell who wrote the text, see isOfficialCodexSender.
func isOfficialCodexTrack1(
	root, cm, inField gjson.Result,
	inboundHeaders map[string]string,
	env InboundEnvelope,
	prewarm, isGuardian, memgen, hasCodexTurnMeta, supportsEffortUpdates bool,
	reqKind string,
) bool {
	if !env.PopulateDefaults || !env.EmulateClient || prewarm || env.IsProbe || isGuardian || memgen || hasCodexTurnMeta {
		return true
	}
	if (reqKind != "" && reqKind != "turn") || (env.WebSocket && strings.TrimSpace(env.PreviousResponseID) != "") {
		return true
	}
	if hasOfficialCodexHeaderMarkers(cm, inboundHeaders) || hasCodexMarker(cm, inboundHeaders, turnStateMarker) {
		return true
	}
	return hasOfficialCodexInputMarkers(root, inField, supportsEffortUpdates)
}

func findLeadingInputOfficialBase(inField gjson.Result, supportsEffortUpdates bool) int {
	if inField.IsArray() {
		kept, _ := filterConfigurationUpdates(inField.Array(), supportsEffortUpdates)
		for i := 0; i < len(kept) && i <= 1; i++ {
			if i == 0 && isAdditionalToolsItem(kept[0]) {
				continue
			}
			if _, ok := extractSingleOfficialBaseText(kept[i]); ok {
				return i
			}
			break
		}
		return -1
	}
	if inField.IsObject() {
		if _, ok := extractSingleOfficialBaseText(inField); ok {
			return 0
		}
	}
	return -1
}

func extractSingleOfficialBaseText(elem gjson.Result) (string, bool) {
	if !elem.IsObject() {
		return "", false
	}
	role := elem.Get("role").Str
	if role != "developer" && role != "system" {
		return "", false
	}
	typ := strings.TrimSpace(elem.Get("type").Str)
	if typ != "" && typ != "message" {
		return "", false
	}
	content := elem.Get("content")
	if content.Type == gjson.String {
		return content.Str, isOfficialCodexBaseInstructions(content.Str)
	}
	if !content.IsArray() {
		return "", false
	}
	parts := content.Array()
	if len(parts) != 1 || parts[0].Get("text").Type != gjson.String {
		return "", false
	}
	txt := parts[0].Get("text").Str
	return txt, isOfficialCodexBaseInstructions(txt)
}
