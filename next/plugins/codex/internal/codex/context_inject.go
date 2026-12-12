package codex

import (
	"strings"

	"github.com/tidwall/gjson"
)

const (
	envContextMarker        = "<environment_context>"
	timeReminderMarker      = "<time_reminder>"
	turnAbortedMarker       = "<turn_aborted>"
	systemReminderMarker    = "<system-reminder>"
	maxPromptScanItemSample = 16 * 1024
)

// isSyntheticUserContextText reports whether a `role == "user"` input message
// text is an internal context-injection block (`<environment_context>`,
// `<time_reminder>`, `<turn_aborted>`, or a standalone `<system-reminder>...</system-reminder>`
// block) rather than a genuine user prompt turn.
func isSyntheticUserContextText(raw string) bool {
	t := strings.TrimSpace(raw)
	if t == "" {
		return false
	}
	return strings.HasPrefix(t, envContextMarker) ||
		strings.HasPrefix(t, timeReminderMarker) ||
		strings.HasPrefix(t, turnAbortedMarker) ||
		(strings.HasPrefix(t, systemReminderMarker) && strings.HasSuffix(t, "</system-reminder>"))
}

// shouldCompleteConversationalDefaults reports whether a request is a normal
// conversational turn whose missing model/wire parameters (`Responses Lite` /
// `additional_tools`, `reasoning.effort` / `summary` / `context`, and
// `text.verbosity`) should be inspected and filled in. Only image generation,
// compaction triggers, empty inputs, and background memory consolidation
// requests are excluded; requests carrying `originator` or `client_metadata`
// are NOT skipped so partially-wrapped relays and older clients still receive
// missing fast-lane and reasoning summary parameters.
func shouldCompleteConversationalDefaults(root gjson.Result, inboundHeaders map[string]string, clientProtocol string) bool {
	if clientProtocol == ProtocolImages {
		return false
	}
	if isImageGenerationToolRequest(root) || !hasTurnInput(root.Get("input")) {
		return false
	}
	if isMemgenTurnRequest(root, inboundHeaders) {
		return false
	}
	return true
}

func isMemgenTurnRequest(root gjson.Result, inboundHeaders map[string]string) bool {
	if strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true") ||
		strings.EqualFold(strings.TrimSpace(root.Get("client_metadata.x-openai-memgen-request").Str), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-subagent"), "memory_consolidation") ||
		strings.EqualFold(strings.TrimSpace(root.Get("client_metadata.x-openai-subagent").Str), "memory_consolidation") {
		return true
	}
	rawTM := strings.TrimSpace(root.Get("client_metadata.x-codex-turn-metadata").Str)
	if rawTM == "" {
		rawTM = strings.TrimSpace(inboundHeader(inboundHeaders, "x-codex-turn-metadata"))
	}
	if rawTM != "" && gjson.Valid(rawTM) {
		if strings.EqualFold(strings.TrimSpace(gjson.Get(rawTM, "request_kind").Str), "memory") {
			return true
		}
	}
	return false
}

func explicitResponsesLiteDisabled(root gjson.Result, inboundHeaders map[string]string) bool {
	if strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), "false") {
		return true
	}
	for _, key := range []string{"x-openai-internal-codex-responses-lite", wsResponsesLiteKey} {
		cmLite := root.Get("client_metadata." + gjson.Escape(key))
		if cmLite.Type == gjson.False || cmLite.Type == gjson.String && strings.EqualFold(strings.TrimSpace(cmLite.Str), "false") {
			return true
		}
	}
	return false
}

func isImageGenerationToolRequest(root gjson.Result) bool {
	return root.Get("tool_choice.type").Str == "image_generation"
}

func hasTurnInput(input gjson.Result) bool {
	switch {
	case !input.Exists() || input.Type == gjson.Null:
		return false
	case input.Type == gjson.String:
		return strings.TrimSpace(input.Str) != ""
	case input.IsObject():
		return input.Get("type").Str != "compaction_trigger"
	case input.IsArray():
		present := false
		input.ForEach(func(_, item gjson.Result) bool {
			if !item.IsObject() || item.Get("type").Str != "compaction_trigger" {
				present = true
				return false
			}
			return true
		})
		return present
	default:
		return false
	}
}

func sampleMessageText(content gjson.Result) string {
	if content.Type == gjson.String {
		if len(content.Str) > maxPromptScanItemSample {
			return content.Str[:maxPromptScanItemSample]
		}
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if t := part.Get("text"); t.Type == gjson.String {
			rem := maxPromptScanItemSample - sb.Len()
			if rem <= 0 {
				return false
			}
			if len(t.Str) > rem {
				sb.WriteString(t.Str[:rem])
				return false
			}
			sb.WriteString(t.Str)
		}
		return true
	})
	return sb.String()
}
