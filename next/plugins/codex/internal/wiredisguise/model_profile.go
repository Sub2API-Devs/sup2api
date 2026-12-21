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

// isValidWebSearchFields validates all keys on a "web_search" tool object against
// codex-rs ToolSpec::WebSearch (codex-rs/tools/src/tool_spec.rs:38-52) and reports
// whether at least one Codex WebSearch config field is present.
func isValidWebSearchFields(t gjson.Result) (valid, hasConfigField bool) {
	if !t.IsObject() || strings.TrimSpace(t.Get("type").Str) != "web_search" {
		return false, false
	}
	valid = true
	t.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "type":
		case "external_web_access", "indexed_web_access":
			if v.Type != gjson.True && v.Type != gjson.False {
				valid = false
				return false
			}
			hasConfigField = true
		case "filters", "user_location":
			if !v.IsObject() {
				valid = false
				return false
			}
			hasConfigField = true
		case "search_context_size":
			if v.Type != gjson.String || strings.TrimSpace(v.Str) == "" {
				valid = false
				return false
			}
			hasConfigField = true
		case "search_content_types":
			if !v.IsArray() {
				valid = false
				return false
			}
			hasConfigField = true
		default:
			valid = false
			return false
		}
		return true
	})
	return valid, hasConfigField
}

// isCodexWebSearchTool reports whether t is a Codex-shaped ToolSpec::WebSearch
// (carrying at least one ToolSpec::WebSearch config field such as external_web_access,
// distinguishing Codex's web_search from bare OpenAI hosted {"type":"web_search"}).
func isCodexWebSearchTool(t gjson.Result) bool {
	valid, hasConfig := isValidWebSearchFields(t)
	return valid && hasConfig
}

// CanAutoEnableResponsesLiteWithChoice reports whether a request can use official
// Responses Lite (additional_tools, reasoning.context="all_turns", parallel_tool_calls=false),
// allowing function, custom, namespace, tool_search, and Codex-shaped web_search tools
// (codex-rs/tools/src/tool_spec.rs:94-139).
func CanAutoEnableResponsesLiteWithChoice(tools gjson.Result, canonicalToolChoice string, input gjson.Result, profile ModelProfile) bool {
	return canAutoEnableRLitePreScanned(tools, canonicalToolChoice, inputHasInputFile(input), profile)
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
		switch t.Get("type").Str {
		case "function":
			name := strings.TrimSpace(t.Get("name").Str)
			if name == "" && t.Get("function").IsObject() {
				name = strings.TrimSpace(t.Get("function.name").Str)
			}
			if name == "" {
				compatible = false
				return false
			}
		case "custom":
			if strings.TrimSpace(t.Get("name").Str) == "" {
				compatible = false
				return false
			}
		case "namespace":
			if strings.TrimSpace(t.Get("name").Str) == "" || !t.Get("tools").IsArray() {
				compatible = false
				return false
			}
		case "tool_search":
			if !isValidToolSearchSpec(t) {
				compatible = false
				return false
			}
		case "web_search":
			if !isCodexWebSearchTool(t) {
				compatible = false
				return false
			}
		default:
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
				return []byte(`{"type":"function","name":` + strconv.Quote(name) + `}`), ""
			}
			return []byte(`"auto"`), "auto"
		case lower == "function":
			name := strings.TrimSpace(tc.Get("name").Str)
			if name == "" && tc.Get("function").IsObject() {
				name = strings.TrimSpace(tc.Get("function.name").Str)
			}
			if name != "" {
				return []byte(`{"type":"function","name":` + strconv.Quote(name) + `}`), ""
			}
			return []byte(`"auto"`), "auto"
		case lower == "web_search_preview" || strings.HasPrefix(lower, "web_search_preview_"):
			return []byte(`{"type":"web_search"}`), ""
		default:
			return nil, ""
		}
	}
	return []byte(`"auto"`), "auto"
}

// NormalizeReasoningEffort aligns effort values with codex-rs 0.179.0
// protocol/src/openai_models/reasoning_effort.rs (mapping "persistent" -> "disabled"
// on models with SupportsPersistent).
func NormalizeReasoningEffort(effort string, profile ModelProfile) string {
	trimmed := strings.TrimSpace(effort)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if profile.UseResponsesLite && lower == "minimal" {
		return "low"
	}
	switch lower {
	case "none", "minimal", "low", "medium", "high", "xhigh":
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
