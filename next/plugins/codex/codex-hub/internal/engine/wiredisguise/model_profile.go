package wiredisguise

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

func partArrayHasInputFile(arr gjson.Result) bool {
	if !arr.IsArray() {
		return false
	}
	found := false
	arr.ForEach(func(_, part gjson.Result) bool {
		if part.IsObject() && strings.TrimSpace(part.Get("type").Str) == "input_file" {
			found = true
			return false
		}
		return true
	})
	return found
}

func itemHasInputFile(item gjson.Result, typ string) bool {
	if typ == "input_file" {
		return true
	}
	return partArrayHasInputFile(item.Get("content")) ||
		partArrayHasInputFile(item.Get("output")) ||
		partArrayHasInputFile(item.Get("content_items"))
}

func inputHasInputFile(input gjson.Result) bool {
	if !input.Exists() || !strings.Contains(input.Raw, "input_file") {
		return false
	}
	if input.IsObject() {
		return itemHasInputFile(input, strings.TrimSpace(input.Get("type").Str))
	}
	if !input.IsArray() {
		return false
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		if item.IsObject() && itemHasInputFile(item, strings.TrimSpace(item.Get("type").Str)) {
			found = true
			return false
		}
		return true
	})
	return found
}

func inputHasAdditionalTools(input gjson.Result) bool {
	if !input.IsArray() {
		return input.IsObject() && input.Get("type").Str == "additional_tools"
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		if item.IsObject() && item.Get("type").Str == "additional_tools" {
			found = true
			return false
		}
		return true
	})
	return found
}

// isValidToolSearchSpec checks whether t matches codex-rs ToolSpec::ToolSearch
// ({ "type": "tool_search", "execution": "...", "description": "...", "parameters": {...} }).
func isValidToolSearchSpec(t gjson.Result) bool {
	execField := t.Get("execution")
	if execField.Type != gjson.String || strings.TrimSpace(execField.Str) == "" {
		return false
	}
	if p := t.Get("parameters"); p.Exists() && p.Type != gjson.Null && !p.IsObject() {
		return false
	}
	return true
}

func toolsHasHostedWebSearch(tools gjson.Result) bool {
	if !tools.IsArray() {
		return false
	}
	found := false
	tools.ForEach(func(_, t gjson.Result) bool {
		if t.IsObject() && isHostedWebSearchToolType(strings.ToLower(strings.TrimSpace(t.Get("type").Str))) {
			found = true
			return false
		}
		return true
	})
	return found
}

func canAutoEnableRLitePreScanned(tools gjson.Result, canonicalToolChoice string, hasInputFile bool, profile ModelProfile) bool {
	if !profile.UseResponsesLite {
		return false
	}
	if canonicalToolChoice != "" && canonicalToolChoice != "auto" {
		return false
	}
	if hasInputFile {
		return false
	}
	if !tools.Exists() || tools.Type == gjson.Null {
		return true
	}
	if !tools.IsArray() {
		return false
	}
	compatible := true
	tools.ForEach(func(_, t gjson.Result) bool {
		if !t.IsObject() {
			compatible = false
			return false
		}
		typ := strings.TrimSpace(t.Get("type").Str)
		switch {
		case typ == "function":
			if extractToolSpecName(t) == "" {
				compatible = false
				return false
			}
		case typ == "custom":
			if strings.TrimSpace(t.Get("name").Str) == "" {
				compatible = false
				return false
			}
		case typ == "namespace":
			if strings.TrimSpace(t.Get("name").Str) == "" || !t.Get("tools").IsArray() {
				compatible = false
				return false
			}
		case typ == "tool_search":
			if !isValidToolSearchSpec(t) {
				compatible = false
				return false
			}
		default:
			// Explicit hosted tools (such as web_search / web_search_preview) must keep
			// top-level tools intact rather than auto-enabling RLite and dropping them.
			compatible = false
			return false
		}
		return true
	})
	return compatible
}

// NormalizeToolChoiceSpec normalizes standard and cross-protocol tool_choice values.
func NormalizeToolChoiceSpec(tc gjson.Result) (replacement []byte, canonicalStr string) {
	if !tc.Exists() || tc.Type == gjson.Null {
		return []byte(`"auto"`), "auto"
	}
	if tc.Type == gjson.String {
		switch norm := strings.ToLower(strings.TrimSpace(tc.Str)); norm {
		case "auto", "none", "required":
			return []byte(strconv.Quote(norm)), norm
		case "any":
			return []byte(`"required"`), "required"
		default:
			return []byte(`"auto"`), "auto"
		}
	}
	if tc.IsObject() {
		rawType := strings.TrimSpace(tc.Get("type").Str)
		if rawType == "" {
			return []byte(`"auto"`), "auto"
		}
		switch lower := strings.ToLower(rawType); {
		case lower == "auto":
			return []byte(`"auto"`), "auto"
		case lower == "any" || lower == "required":
			return []byte(`"required"`), "required"
		case lower == "none":
			return []byte(`"none"`), "none"
		case lower == "tool":
			if name := strings.TrimSpace(tc.Get("name").Str); name != "" {
				return []byte(`{"type":"function","name":` + strconv.Quote(name) + `}`), "object"
			}
			return []byte(`"auto"`), "auto"
		case lower == "function":
			if name := extractToolSpecName(tc); name != "" {
				return []byte(`{"type":"function","name":` + strconv.Quote(name) + `}`), "object"
			}
			return []byte(`"auto"`), "auto"
		case isHostedWebSearchToolType(lower):
			return []byte(`{"type":"web_search"}`), "object"
		default:
			return []byte(`"auto"`), "auto"
		}
	}
	return []byte(`"auto"`), "auto"
}

// NormalizeReasoningEffort aligns effort values with codex-rs 0.180.0
// protocol/src/openai_models/reasoning_effort.rs (mapping "persistent" -> "disabled"
// on models with SupportsPersistent, and clamping unsupported "none"/"minimal" to "low").
func NormalizeReasoningEffort(effort string, profile ModelProfile) string {
	trimmed := strings.TrimSpace(effort)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "minimal":
		return "low"
	case "none":
		if profile.SupportsEffortNone {
			return "none"
		}
		return "low"
	case "low", "medium", "high", "xhigh":
		return lower
	case "max":
		if profile.DisallowMax {
			return "xhigh"
		}
		return "max"
	case "ultra":
		if profile.UltraEffort != "" {
			return profile.UltraEffort
		}
		if profile.DisallowMax {
			return "xhigh"
		}
		return "max"
	case "persistent", "disabled":
		if profile.SupportsPersistent {
			return "disabled"
		}
		if profile.DefaultReasoningEffort != "" {
			return profile.DefaultReasoningEffort
		}
		return "medium"
	default:
		if profile.DefaultReasoningEffort != "" {
			return profile.DefaultReasoningEffort
		}
		return "medium"
	}
}

// NormalizeServiceTierValue maps "fast"/"priority" to "priority" when supported
// by profile, preserves "flex", and strips "default"/"auto"/unknown tiers.
func NormalizeServiceTierValue(raw string, profile ModelProfile) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fast", "priority":
		if profile.SupportsPriorityTier {
			return "priority"
		}
		return ""
	case "flex":
		return "flex"
	default:
		return ""
	}
}
