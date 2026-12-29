package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	reGemini3Or4 = regexp.MustCompile(`(?i)^gemini-(?:3(?:\.\d+)?|4(?:\.\d+)?)\b`)
	reLevelName  = regexp.MustCompile(`(?i)-(low|medium|x?high)$`)
)

func normalizeGenerationConfig(raw any, model string) map[string]any {
	gm, _ := raw.(map[string]any)
	if gm == nil {
		return nil
	}
	out := cloneJSONMap(gm)
	for _, key := range []string{"responseSchema", "response_schema", "responseJsonSchema", "response_json_schema"} {
		if schema, ok := out[key].(map[string]any); ok {
			out[key] = cleanJSONSchema(schema)
		}
	}
	thinking, _ := firstAny(out, "thinkingConfig", "thinking_config").(map[string]any)
	budget, hasBudget := numField(thinking, "thinkingBudget", "thinking_budget")
	if thinking != nil && reGemini3Or4.MatchString(model) {
		delete(out, "thinking_config")
		out["thinkingConfig"] = levelThinkingConfig(thinking, model, budget, hasBudget)
	}
	ensureOutputRoom(out, model, budget, hasBudget)
	return out
}

// levelThinkingConfig turns any thinkingConfig into the form Gemini 3 and 4 take: a level instead of a budget.
func levelThinkingConfig(tc map[string]any, model string, budget int, hasBudget bool) map[string]any {
	if hasBudget && budget == 0 {
		return map[string]any{"includeThoughts": false}
	}
	include := true
	if v, ok := firstAny(tc, "includeThoughts", "include_thoughts").(bool); ok {
		include = v
	}
	level := strings.ToUpper(strings.TrimSpace(firstString(tc, "thinkingLevel", "thinking_level")))
	if level == "" && !include && !hasBudget {
		return map[string]any{"includeThoughts": false}
	}
	if !slices.Contains([]string{"LOW", "MEDIUM", "HIGH"}, level) {
		level = inferThinkingLevel(model, budget, hasBudget)
	}
	return map[string]any{"includeThoughts": include, "thinkingLevel": level}
}

func inferThinkingLevel(model string, budget int, hasBudget bool) string {
	if m := reLevelName.FindStringSubmatch(strings.TrimSpace(model)); m != nil {
		level := strings.ToUpper(m[1])
		if level == "XHIGH" {
			level = "HIGH"
		}
		return level
	}
	switch {
	case !hasBudget || budget < 0 || budget > 8192:
		return "HIGH"
	case budget <= 2048:
		return "LOW"
	}
	return "MEDIUM"
}

// ensureOutputRoom raises a maxOutputTokens that thinking alone would use up, which ends in an empty answer.
func ensureOutputRoom(cfg map[string]any, model string, budget int, hasBudget bool) {
	limit, hasLimit := numField(cfg, "maxOutputTokens", "max_output_tokens")
	if !hasLimit || limit <= 0 || (hasBudget && budget == 0) {
		return
	}
	next := limit
	name := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(name, "claude-"):
		if hasBudget && budget > 0 && limit <= budget {
			next = max(budget+1024, 16384)
		}
	case thinksByDefault(name):
		if room := thinkingRoom(name); limit < room {
			next = limit + room
		}
	}
	if next != limit {
		delete(cfg, "max_output_tokens")
		cfg["maxOutputTokens"] = next
	}
}

func thinksByDefault(model string) bool {
	if strings.Contains(model, "image") {
		return false
	}
	return reGemini3Or4.MatchString(model) || strings.HasPrefix(model, "gemini-2.5-pro") || strings.Contains(model, "thinking")
}

func thinkingRoom(model string) int {
	switch {
	case strings.HasSuffix(model, "-low"):
		return 4096
	case strings.HasSuffix(model, "-medium"):
		return 8192
	}
	return 16384
}

func numField(m map[string]any, keys ...string) (int, bool) {
	switch n := firstAny(m, keys...).(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

// Keywords Cloud Code does not know. A property may well have such a name, so they only count at the schema level.
var droppedSchemaKeywords = []string{"$schema", "$id", "$ref", "$defs", "definitions", "additionalProperties", "examples", "default"}

func cleanJSONSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		if v == nil || slices.Contains(droppedSchemaKeywords, k) {
			continue
		}
		switch k {
		case "properties", "patternProperties":
			v = cleanSchemaProperties(v)
		case "enum":
			values, nullable := cleanEnum(v)
			if nullable {
				out["nullable"] = true
			}
			v = values
		default:
			v = cleanSubschema(v)
		}
		if !isEmptyValue(v) {
			out[k] = v
		}
	}
	return out
}

func cleanSubschema(v any) any {
	switch sub := v.(type) {
	case map[string]any:
		return cleanJSONSchema(sub)
	case []any:
		list := make([]any, 0, len(sub))
		for _, item := range sub {
			if item != nil {
				list = append(list, cleanSubschema(item))
			}
		}
		return list
	}
	return v
}

func cleanSchemaProperties(v any) any {
	props, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(props))
	for name, sub := range props {
		if sub != nil {
			out[name] = cleanSubschema(sub)
		}
	}
	return out
}

// cleanEnum returns the values as distinct, non-empty strings, and whether null was among them.
func cleanEnum(v any) (values []any, nullable bool) {
	list, _ := v.([]any)
	for _, item := range list {
		if item == nil {
			nullable = true
			continue
		}
		text, isText := item.(string)
		if !isText {
			raw, err := json.Marshal(item)
			text = cmp.Or(string(raw), fmt.Sprint(err))
		}
		if text != "" && !slices.Contains(values, any(text)) {
			values = append(values, text)
		}
	}
	return values, nullable
}

func isEmptyValue(v any) bool {
	switch sub := v.(type) {
	case map[string]any:
		return len(sub) == 0
	case []any:
		return len(sub) == 0
	}
	return false
}
