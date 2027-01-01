package wiredisguise

import (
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
	var texts []string
	for _, part := range content.Array() {
		if t := part.Get("text"); t.Type == gjson.String && t.Str != "" {
			texts = append(texts, t.Str)
		}
	}
	return strings.Join(texts, "\n") // a single text is not copied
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

// hasOfficialCodexInputMarkers reports whether the prompt starts the way official codex-rs writes it. Input items that
// skip accepts are looked past.
func hasOfficialCodexInputMarkers(root, inField gjson.Result, skip func(gjson.Result) bool) bool {
	if isOfficialCodexBaseInstructions(root.Get("instructions").Str) {
		return true
	}
	if inField.Type == gjson.String {
		return startsWithOfficialPrefixBlock(inField.Str)
	}
	first, official := true, false
	inspect := func(_, item gjson.Result) (more bool) {
		if skip(item) {
			return true
		}
		official, more = inspectLeadingItem(item, first)
		first = false
		return more
	}
	if inField.IsArray() {
		inField.ForEach(inspect)
	} else {
		inspect(gjson.Result{}, inField)
	}
	return official
}

// inspectLeadingItem judges one item at the head of input; more means that the next item may still tell.
func inspectLeadingItem(item gjson.Result, first bool) (official, more bool) {
	if !item.IsObject() {
		return false, false
	}
	if first && isNativeCodexLeadingItem(item) {
		return true, false
	}
	if typ := strings.TrimSpace(item.Get("type").Str); typ != "" && typ != "message" {
		return false, false
	}
	if item.Get("internal_chat_message_metadata_passthrough").IsObject() || item.Get("encrypted_content").Exists() ||
		startsWithOfficialPrefixBlock(joinMessageContentText(item.Get("content"))) {
		return true, false
	}
	role := item.Get("role").Str
	return false, role == "developer" || role == "system"
}

// isOfficialCodexSender reports whether an official client wrote the request; only then may the prompt text be scrubbed.
// It ignores what any client may hand back from an earlier answer: previous_response_id, the turn state and output items
// at the head of a trimmed history. isOfficialCodexTrack1 counts those too, but only picks the layout of the request.
func isOfficialCodexSender(root, cm, inField gjson.Result, inboundHeaders map[string]string, hasCodexTurnMeta, supportsEffortUpdates bool) bool {
	return hasCodexTurnMeta || hasOfficialCodexHeaderMarkers(cm, inboundHeaders) ||
		hasOfficialCodexInputMarkers(root, inField, func(item gjson.Result) bool {
			return isReturnedOutputItem(item) || isDroppedConfigUpdate(item, supportsEffortUpdates)
		})
}

func isReturnedOutputItem(item gjson.Result) bool {
	return item.Get("role").Str == "assistant" || item.Get("encrypted_content").Exists() ||
		isCompactionReplayItemType(strings.TrimSpace(item.Get("type").Str))
}

// isDroppedConfigUpdate matches the leading items filterConfigurationUpdates drops for models without effort updates.
// With them the last one of a run is kept and ends the scan as any other non-message item does.
func isDroppedConfigUpdate(item gjson.Result, supportsEffortUpdates bool) bool {
	return !supportsEffortUpdates && isConfigUpdateItem(item)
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
	return hasOfficialCodexHeaderMarkers(cm, inboundHeaders) || hasCodexMarker(cm, inboundHeaders, turnStateMarker) ||
		hasOfficialCodexInputMarkers(root, inField, func(item gjson.Result) bool {
			return isDroppedConfigUpdate(item, supportsEffortUpdates)
		})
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
