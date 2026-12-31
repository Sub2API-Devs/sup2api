package wiredisguise

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

var (
	provenanceUserJSON      = json.RawMessage(`{"provenance":{"type":"user"}}`)
	provenanceHarnessJSON   = json.RawMessage(`{"provenance":{"type":"harness","hook":false}}`)
	provenanceAgentsMDJSON  = json.RawMessage(`{"provenance":{"type":"agents_md"}}`)
	provenanceSkillsJSON    = json.RawMessage(`{"provenance":{"type":"skills"}}`)
	provenanceDevJSON       = json.RawMessage(`{"provenance":{"type":"developer_instructions","from_additional_requirements":false}}`)
	provenanceClockToolJSON = json.RawMessage(`{"provenance":{"type":"tool","namespace":"clock"}}`)
)

func classifyKnownContextFragment(trimmed string) (kind string, meta json.RawMessage, ok bool) {
	switch {
	case strings.HasPrefix(trimmed, currentTimeReminderMarker), strings.HasPrefix(trimmed, timeReminderMarker):
		return "current_time.reminder", provenanceClockToolJSON, true
	case strings.HasPrefix(trimmed, currentTimeUnavailableMarker):
		return "current_time.unavailable", provenanceClockToolJSON, true
	case strings.HasPrefix(trimmed, permissionsInstructionsMarker):
		return "permissions.instructions", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, collaborationModeMarker):
		return "collaboration_mode.instructions", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, envContextMarker):
		return "environments.environment_context", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, turnAbortedMarker):
		return "generic.turn_aborted", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, skillMarker):
		return "skills.selected_skill_instructions", provenanceSkillsJSON, true
	case strings.HasPrefix(trimmed, skillsInstructionsMarker):
		return "skills.catalog", provenanceSkillsJSON, true
	case strings.HasPrefix(trimmed, subagentNotificationMarker):
		return "multi_agent.subagent_notification", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, userShellCommandMarker):
		return "shell.user_command", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, budgetReminderMarker):
		return "rollout_budget.reminder", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, rolloutBudgetMarker):
		return "rollout_budget.remaining_tokens", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, contextWindowReminderMarker):
		return "token_budget.reminder", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, contextWindowMarker):
		return "token_budget.context_window", provenanceHarnessJSON, true
	case strings.HasPrefix(trimmed, agentsMDHeaderMarker), strings.HasPrefix(trimmed, instructionsOpenMarker):
		return "agents_md.instructions", provenanceAgentsMDJSON, true
	default:
		return "", nil, false
	}
}

func classifyDeveloperTextKindAndMeta(text string) (string, json.RawMessage) {
	trimmed := trimLeadingASCIIWhitespace(text)
	if k, m, ok := classifyKnownContextFragment(trimmed); ok {
		return k, m
	}
	return "generic.developer_instructions", provenanceDevJSON
}

func classifyUserTextKindAndMeta(text string) (string, json.RawMessage) {
	trimmed := trimLeadingASCIIWhitespace(text)
	if k, m, ok := classifyKnownContextFragment(trimmed); ok {
		return k, m
	}
	if trimmed == "[image unavailable]" {
		return "images.unavailable", provenanceHarnessJSON
	}
	if trimmed == "<image>" || trimmed == "</image>" ||
		(strings.HasPrefix(trimmed, "<image name=") && strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n")) {
		return "images.wrapper", provenanceHarnessJSON
	}
	if trimmed == "<audio>" || trimmed == "</audio>" ||
		(strings.HasPrefix(trimmed, "<audio name=") && strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n")) {
		return "audio.wrapper", provenanceHarnessJSON
	}
	return "user.text", provenanceUserJSON
}

func classifyForceSaltedMessageParts(item gjson.Result, includeMeta, allowCustomBase bool) ([]string, []json.RawMessage, bool) {
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ != "" && typ != "message" {
		return nil, nil, false
	}
	switch item.Get("role").Str {
	case "user":
		k, m := classifyUserContentParts(item.Get("content"), includeMeta)
		return k, m, true
	case "developer", "system":
		claimsBase := item.Get("role").Str == "developer" &&
			item.Get("internal_chat_message_metadata_passthrough.content_item_kinds.0").Str == "model.base_instructions" &&
			item.Get("internal_chat_message_metadata_passthrough.content_item_kinds.#").Int() == 1
		k, m := classifyDeveloperContentPartsWithBase(item.Get("content"), includeMeta, claimsBase, allowCustomBase)
		return k, m, true
	default:
		return nil, nil, false
	}
}

func classifyDeveloperContentParts(content gjson.Result, includeMeta bool) ([]string, []json.RawMessage) {
	return classifyDeveloperContentPartsWithBase(content, includeMeta, false, false)
}

func classifyDeveloperContentPartsWithBase(content gjson.Result, includeMeta, claimsBase, allowCustomBase bool) ([]string, []json.RawMessage) {
	isSinglePart := content.Type == gjson.String || (content.IsArray() && len(content.Array()) == 1)
	classifyOne := func(raw string) (string, json.RawMessage) {
		if claimsBase && isSinglePart && (allowCustomBase || isOfficialCodexBaseInstructions(trimLeadingASCIIWhitespace(raw))) {
			return "model.base_instructions", provenanceHarnessJSON
		}
		return classifyDeveloperTextKindAndMeta(raw)
	}
	if content.Type == gjson.String {
		k, m := classifyOne(content.Str)
		if includeMeta {
			return []string{k}, []json.RawMessage{m}
		}
		return []string{k}, nil
	}
	if !content.IsArray() {
		return []string{}, nil
	}
	kinds := make([]string, 0, 1)
	var metas []json.RawMessage
	if includeMeta {
		metas = make([]json.RawMessage, 0, 1)
	}
	content.ForEach(func(_, part gjson.Result) bool {
		k, m := classifyOne(part.Get("text").Str)
		kinds = append(kinds, k)
		if includeMeta {
			metas = append(metas, m)
		}
		return true
	})
	return kinds, metas
}

func classifyUserContentParts(content gjson.Result, includeMeta bool) ([]string, []json.RawMessage) {
	if content.Type == gjson.String {
		k, m := classifyUserTextKindAndMeta(content.Str)
		if includeMeta {
			return []string{k}, []json.RawMessage{m}
		}
		return []string{k}, nil
	}
	if !content.IsArray() {
		return []string{}, nil
	}
	kinds := make([]string, 0, 1)
	var metas []json.RawMessage
	if includeMeta {
		metas = make([]json.RawMessage, 0, 1)
	}
	content.ForEach(func(_, part gjson.Result) bool {
		var k string
		var m json.RawMessage
		switch part.Get("type").Str {
		case "input_image":
			k, m = "user.image", provenanceUserJSON
		case "input_audio":
			k, m = "user.audio", provenanceUserJSON
		default:
			k, m = classifyUserTextKindAndMeta(part.Get("text").Str)
		}
		kinds = append(kinds, k)
		if includeMeta {
			metas = append(metas, m)
		}
		return true
	})
	return kinds, metas
}

func trimLeadingASCIIWhitespace(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
		default:
			return s[i:]
		}
	}
	return ""
}
