package wiredisguise

import (
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

func isHostedWebSearchToolType(lowerTyp string) bool {
	return lowerTyp == "web_search" || lowerTyp == "web_search_preview" || strings.HasPrefix(lowerTyp, "web_search_preview_") ||
		isDatedWebSearchToolType(lowerTyp)
}

// isDatedWebSearchToolType matches a dated version such as web_search_2025_08_26.
func isDatedWebSearchToolType(lowerTyp string) bool {
	date, ok := strings.CutPrefix(lowerTyp, "web_search_")
	if !ok {
		return false
	}
	_, err := time.Parse("2006_01_02", date)
	return err == nil
}

func isHostedBuiltInToolType(lowerTyp string) bool {
	return isHostedWebSearchToolType(lowerTyp) ||
		lowerTyp == "tool_search" ||
		lowerTyp == "image_generation" ||
		lowerTyp == "code_interpreter" ||
		lowerTyp == "file_search"
}

func extractToolSpecName(t gjson.Result) string {
	name := strings.TrimSpace(t.Get("name").Str)
	if name == "" && t.Get("function").IsObject() {
		name = strings.TrimSpace(t.Get("function.name").Str)
	}
	return name
}

func isRLiteMemberToolDeferred(t gjson.Result) bool {
	dl := t.Get("defer_loading")
	if !dl.Exists() && t.Get("function").IsObject() {
		dl = t.Get("function.defer_loading")
	}
	return dl.Bool()
}

// countOutboundToolExposures counts registered outbound tools across the 6 official
// codex-rs 0.180.0 codex.tools.registered exposure buckets (core/src/tools/router.rs:48-53, 543-559).
// Hosted built-in tools (web_search*, tool_search, image_generation, code_interpreter, file_search) are excluded.
func countOutboundToolExposures(
	finalInput gjson.Result,
	normTopTools []byte,
	rawTopTools gjson.Result,
	keptTopTools bool,
) map[string]int {
	exposures := map[string]int{
		"direct":              0,
		"direct_model_only":   0,
		"deferred":            0,
		"deferred_model_only": 0,
		"code_mode_only":      0,
		"hidden":              0,
	}
	switch {
	case finalInput.IsObject():
		if isAdditionalToolsItem(finalInput) {
			addToolsArrayExposures(exposures, finalInput.Get("tools"))
		}
	case finalInput.IsArray():
		finalInput.ForEach(func(_, item gjson.Result) bool {
			if isAdditionalToolsItem(item) {
				addToolsArrayExposures(exposures, item.Get("tools"))
			}
			return true
		})
	}
	if keptTopTools {
		if len(normTopTools) > 0 {
			addToolsArrayExposures(exposures, parseBytesReadOnly(normTopTools))
		} else if rawTopTools.IsArray() {
			addToolsArrayExposures(exposures, rawTopTools)
		}
	}
	return exposures
}

func addToolsArrayExposures(exposures map[string]int, tools gjson.Result) {
	if !tools.IsArray() {
		return
	}
	tools.ForEach(func(_, t gjson.Result) bool {
		if !t.IsObject() {
			return true
		}
		typ := strings.TrimSpace(t.Get("type").Str)
		if isHostedBuiltInToolType(strings.ToLower(typ)) {
			return true
		}
		if typ == "namespace" {
			addNamespaceSubToolExposures(exposures, t.Get("tools"))
			return true
		}
		recordOneToolExposure(exposures, isRLiteMemberToolDeferred(t))
		return true
	})
}

func addNamespaceSubToolExposures(exposures map[string]int, tools gjson.Result) {
	if !tools.IsArray() {
		return
	}
	tools.ForEach(func(_, sub gjson.Result) bool {
		if sub.IsObject() && !isHostedBuiltInToolType(strings.ToLower(strings.TrimSpace(sub.Get("type").Str))) {
			recordOneToolExposure(exposures, isRLiteMemberToolDeferred(sub))
		}
		return true
	})
}

func recordOneToolExposure(exposures map[string]int, deferred bool) {
	if deferred {
		exposures["deferred"]++
	} else {
		exposures["direct"]++
	}
}
