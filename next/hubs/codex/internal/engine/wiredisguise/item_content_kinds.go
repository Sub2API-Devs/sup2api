package wiredisguise

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// allowedContentItemKinds enumerates official codex-rs 0.180.0 ContentItemKind strings.
var allowedContentItemKinds = map[string]bool{
	"unknown":                                         true,
	"user.text":                                       true,
	"user.image":                                      true,
	"user.audio":                                      true,
	"user.goal":                                       true,
	"user.goal.omitted":                               true,
	"user.heartbeat":                                  true,
	"user.answered_question":                          true,
	"user.audio_preparation_error":                    true,
	"user_verification.notice":                        true,
	"images.wrapper":                                  true,
	"images.unavailable":                              true,
	"images.unsupported":                              true,
	"images.resize_notice":                            true,
	"images.preparation_error":                        true,
	"audio.wrapper":                                   true,
	"audio.unsupported":                               true,
	"model.base_instructions":                         true,
	"model.instructions":                              true,
	"model_switch.instructions":                       true,
	"generic.developer_instructions":                  true,
	"generic.developer_policy":                        true,
	"generic.turn_aborted":                            true,
	"generic.content_filter_guidance":                 true,
	"managed_config.developer_instructions":           true,
	"persistent_mode.instructions":                    true,
	"persistent_mode.turn_budget":                     true,
	"permissions.instructions":                        true,
	"permissions.approved_command_prefix_saved":       true,
	"collaboration_mode.instructions":                 true,
	"environments.environment_context":                true,
	"environments.instructions":                       true,
	"additional_content.environment":                  true,
	"skills.catalog":                                  true,
	"skills.selected_skill_instructions":              true,
	"agents_md.instructions":                          true,
	"current_time.reminder":                           true,
	"current_time.unavailable":                        true,
	"shell.user_command":                              true,
	"exec.command_sessions":                           true,
	"multi_agent.subagent_notification":               true,
	"multi_agent.mode_instructions":                   true,
	"multi_agent.role_instructions":                   true,
	"multi_agent.usage_hint":                          true,
	"multi_agent.inter_agent_message":                 true,
	"multi_agent.inter_agent_completion_message":      true,
	"multi_agent.model_catalog":                       true,
	"multi_agent.model_catalog_change":                true,
	"agent_message_board.notification":                true,
	"apps.instructions":                               true,
	"plugins.instructions":                            true,
	"plugins.usage_instructions":                      true,
	"plugins.recommendations":                         true,
	"hooks.additional_context":                        true,
	"network_proxy.rule_saved":                        true,
	"rollout_budget.reminder":                         true,
	"rollout_budget.remaining_tokens":                 true,
	"token_budget.context_window":                     true,
	"token_budget.context_window_guidance":            true,
	"token_budget.remaining_tokens":                   true,
	"token_budget.reminder":                           true,
	"tools.incremental_update":                        true,
	"tools.removed_definition":                        true,
	"tools.deferred_namespaces":                       true,
	"compaction.prompt":                               true,
	"compaction.summary":                              true,
	"compaction.auto_fallback_prompt":                 true,
	"memories.instructions":                           true,
	"notes.thread_hint":                               true,
	"recap.prompt":                                    true,
	"side_conversation.policy":                        true,
	"realtime_conversation.delegation":                true,
	"realtime_conversation.start_instructions":        true,
	"realtime_conversation.custom_start_instructions": true,
	"realtime_conversation.end_instructions":          true,
	"guardian.policy":                                 true,
	"guardian.policy_instructions":                    true,
	"guardian.classifier_instructions":                true,
	"guardian.node_repl_policy":                       true,
	"guardian.retained_instructions":                  true,
	"guardian.review_evidence":                        true,
	"guardian.sender_messages":                        true,
	"guardian.assistant_context":                      true,
	"guardian.context_omission":                       true,
	"guardian.conversation_history":                   true,
	"guardian.followup_review_reminder":               true,
	"guardian.approved_action":                        true,
	"guardian.trusted_skills":                         true,
	"guardian.trusted_tool":                           true,
	"extension.internal_context":                      true,
}

func contentPartTextAfterRectify(content gjson.Result, removedIdxs []int, targetIdx int) string {
	if content.Type == gjson.String {
		if targetIdx == 0 {
			return content.Str
		}
		return ""
	}
	if !content.IsArray() {
		return ""
	}
	kept := filterSliceByRemovedIndices(content.Array(), removedIdxs)
	if targetIdx < 0 || targetIdx >= len(kept) {
		return ""
	}
	return kept[targetIdx].Get("text").Str
}

func isAllowedBaseInstructionsKind(item gjson.Result, rect contentRectifyResult, outIdx, totalElems int, allowCustomBase bool) bool {
	if item.Get("role").Str != "developer" || outIdx != 0 || totalElems != 1 {
		return false
	}
	if allowCustomBase {
		return true
	}
	txt := contentPartTextAfterRectify(item.Get("content"), rect.removedContentIdxs, outIdx)
	return isOfficialCodexBaseInstructions(txt)
}

func rectifyPassthroughKinds(item, v gjson.Result, rect contentRectifyResult, allowCustomBase bool) (bool, []byte) {
	if !v.IsArray() {
		return false, nil
	}
	elems := v.Array()
	sliced := false
	if rect.hasContentParts && len(rect.removedContentIdxs) > 0 && len(elems) == rect.preContentLen {
		elems = filterSliceByRemovedIndices(elems, rect.removedContentIdxs)
		sliced = true
	}
	if rect.hasContentParts && len(elems) != rect.finalContentLen {
		return false, nil
	}
	var kinds []string
	if sliced {
		kinds = make([]string, 0, len(elems))
	}
	for idx, elem := range elems {
		k := strings.TrimSpace(elem.Str)
		if elem.Type != gjson.String || !allowedContentItemKinds[k] {
			return false, nil
		}
		if k == "model.base_instructions" && !isAllowedBaseInstructionsKind(item, rect, idx, len(elems), allowCustomBase) {
			return false, nil
		}
		if sliced {
			kinds = append(kinds, elem.Str)
		}
	}
	if sliced {
		return true, marshalJSONNoEscape(kinds)
	}
	return true, nil
}

func rectifyPassthroughMetadata(v gjson.Result, rect contentRectifyResult, responsesLite, emptyMsgContent bool) (bool, []byte) {
	if !responsesLite || emptyMsgContent || !v.IsArray() {
		return false, nil
	}
	elems := v.Array()
	sliced := false
	if rect.hasContentParts && len(rect.removedContentIdxs) > 0 && len(elems) == rect.preContentLen {
		elems = filterSliceByRemovedIndices(elems, rect.removedContentIdxs)
		sliced = true
	}
	if len(elems) == 0 || (rect.hasContentParts && len(elems) != rect.finalContentLen) {
		return false, nil
	}
	if !sliced {
		return true, nil
	}
	metas := make([]json.RawMessage, 0, len(elems))
	for _, elem := range elems {
		metas = append(metas, json.RawMessage(elem.Raw))
	}
	return true, marshalJSONNoEscape(metas)
}

func classifyRectifiedForceSaltedParts(item gjson.Result, removedIdxs []int, includeMeta, allowCustomBase bool) ([]string, []json.RawMessage, bool) {
	kinds, metas, ok := classifyForceSaltedMessageParts(item, includeMeta, allowCustomBase)
	if !ok || len(removedIdxs) == 0 {
		return kinds, metas, ok
	}
	return filterSliceByRemovedIndices(kinds, removedIdxs), filterSliceByRemovedIndices(metas, removedIdxs), true
}

func applyPassthroughRectifiedSlices(ptObj jsonedit.Object, kinds, metas []byte) {
	if len(kinds) > 0 {
		ptObj.Set("content_item_kinds", kinds)
	}
	if len(metas) > 0 {
		ptObj.Set("content_item_metadata", metas)
	}
}

// itemSupportsReplayTurnPassthrough matches codex-rs/protocol/src/models.rs:1700-1758
// ResponseItem variants carrying internal_chat_message_metadata_passthrough on replay.
func itemSupportsReplayTurnPassthrough(item gjson.Result) bool {
	switch strings.TrimSpace(item.Get("type").Str) {
	case "", "message":
		return strings.EqualFold(strings.TrimSpace(item.Get("role").Str), "assistant")
	case "agent_message", "reasoning", "function_call", "custom_tool_call",
		"local_shell_call", "tool_search_call", "web_search_call",
		"image_generation_call", "compaction", "compaction_summary", "context_compaction":
		return true
	default:
		return false
	}
}

func buildToolOutputPassthroughJSON(effTurnID string, itemTsMs int64) []byte {
	var buf bytes.Buffer
	buf.Grow(96)
	buf.WriteByte('{')
	if effTurnID != "" {
		buf.WriteString(`"turn_id":`)
		buf.WriteString(strconv.Quote(effTurnID))
		buf.WriteByte(',')
	}
	buf.WriteString(`"create_time":`)
	buf.WriteString(formatUnixMillisAsFloatSec(itemTsMs))
	buf.WriteByte('}')
	return buf.Bytes()
}

func buildUserMessagePassthroughJSON(content gjson.Result, removedIdxs []int, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	kinds, metas := classifyUserContentParts(content, responsesLite)
	kinds = filterSliceByRemovedIndices(kinds, removedIdxs)
	metas = filterSliceByRemovedIndices(metas, removedIdxs)
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildDeveloperMessagePassthroughJSON(content gjson.Result, removedIdxs []int, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	kinds, metas := classifyDeveloperContentParts(content, responsesLite)
	kinds = filterSliceByRemovedIndices(kinds, removedIdxs)
	metas = filterSliceByRemovedIndices(metas, removedIdxs)
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildDeveloperTextPassthroughJSON(text, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	k, m := classifyDeveloperTextKindAndMeta(text)
	var metas []json.RawMessage
	if responsesLite {
		metas = []json.RawMessage{m}
	}
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, []string{k}, metas, responsesLite)
}
