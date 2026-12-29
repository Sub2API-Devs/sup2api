package engine

import (
	"slices"
	"strings"
)

// filteredFinishReasons end an answer that the content filter took back.
var filteredFinishReasons = []string{"SAFETY", "PROHIBITED_CONTENT", "RECITATION", "BLOCKLIST", "SPII", "IMAGE_SAFETY"}

// answerVerdict collects from the parts of a 200 answer whether it is one. The ACP channel judges by the same rule.
type answerVerdict struct {
	answered  bool // text, a tool call or other content besides thoughts
	thought   bool
	blocked   bool // by the content filter, which concerns the request and not the account
	maxTokens bool // finishReason MAX_TOKENS
}

func (v *answerVerdict) add(resp map[string]any) {
	feedback, _ := firstAny(resp, "promptFeedback", "prompt_feedback").(map[string]any)
	v.blocked = v.blocked || firstString(feedback, "blockReason", "block_reason") != ""
	usage, _ := resp["usageMetadata"].(map[string]any)
	v.thought = v.thought || intField(usage, "thoughtsTokenCount") > 0
	cands, _ := resp["candidates"].([]any)
	for _, c := range cands {
		cm, _ := c.(map[string]any)
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		reason := strings.ToUpper(strField(cm, "finishReason"))
		v.answered = v.answered || hasContent(parts)
		v.thought = v.thought || slices.ContainsFunc(parts, isThoughtText)
		v.blocked = v.blocked || slices.Contains(filteredFinishReasons, reason)
		v.maxTokens = v.maxTokens || reason == "MAX_TOKENS"
	}
}

// complete reports whether the client got what it asked for. An output limit that went into thoughts alone is the
// request's doing: another account would answer the same.
func (v *answerVerdict) complete() bool {
	return v.answered || v.blocked || (v.maxTokens && v.thought)
}

// hasContent reports whether parts hold anything besides thoughts.
func hasContent(parts []any) bool {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		thought, _ := pm["thought"].(bool)
		for key, value := range pm {
			meta := key == "thought" || key == "thoughtSignature" || (key == "text" && thought)
			if !meta && value != nil && value != "" {
				return true
			}
		}
	}
	return false
}

func isThoughtText(part any) bool {
	pm, _ := part.(map[string]any)
	thought, _ := pm["thought"].(bool)
	return thought && strField(pm, "text") != ""
}
