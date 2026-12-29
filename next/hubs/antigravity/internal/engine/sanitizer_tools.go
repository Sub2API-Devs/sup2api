package engine

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
)

var (
	reSignatureErr400 = regexp.MustCompile(`(?i)thought_?signature|Corrupted thought|invalid.*signature`)
	reGemini3Or4      = regexp.MustCompile(`(?i)^gemini-(?:3(?:\.\d+)?|4)\b`)
)

func normalizeRequestTools(raw any) ([]any, bool) {
	list, _ := raw.([]any)
	if len(list) == 0 {
		return nil, false
	}
	var fnDecls, builtins []any
	seen := make(map[string]bool)
	for _, item := range list {
		tm, _ := item.(map[string]any)
		if tm == nil {
			continue
		}
		decls, _ := firstAny(tm, "functionDeclarations", "function_declarations").([]any)
		if len(decls) > 0 {
			fnDecls = collectCleanDecls(fnDecls, decls, seen)
			continue
		}
		if gs := firstAny(tm, "googleSearch", "google_search"); gs != nil {
			builtins = append(builtins, map[string]any{"googleSearch": gs})
		} else if ce := firstAny(tm, "codeExecution", "code_execution"); ce != nil {
			builtins = append(builtins, map[string]any{"codeExecution": ce})
		}
	}
	if len(fnDecls) > 0 {
		return []any{map[string]any{"functionDeclarations": fnDecls}}, true
	}
	return builtins, false
}

func collectCleanDecls(dst, decls []any, seen map[string]bool) []any {
	for _, d := range decls {
		dm, _ := d.(map[string]any)
		name := strings.TrimSpace(strField(dm, "name"))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		entry := map[string]any{"name": name}
		if desc := strings.TrimSpace(strField(dm, "description")); desc != "" {
			entry["description"] = CleanWAFTriggers(desc, false)
		}
		if schema, _ := firstAny(dm, "parametersJsonSchema", "parameters_json_schema", "parameters").(map[string]any); len(schema) > 0 {
			entry["parameters"] = cleanJSONSchema(schema)
		}
		dst = append(dst, entry)
	}
	return dst
}

func cleanJSONSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		if k == "$schema" || k == "additionalProperties" || k == "$defs" || k == "definitions" {
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			out[k] = cleanJSONSchema(sub)
		} else {
			out[k] = v
		}
	}
	return out
}

func normalizeToolConfig(raw any) map[string]any {
	tm, _ := raw.(map[string]any)
	fcc, _ := firstAny(tm, "functionCallingConfig", "function_calling_config").(map[string]any)
	if fcc == nil {
		return nil
	}
	out := make(map[string]any)
	if mode := strings.ToUpper(strings.TrimSpace(strField(fcc, "mode"))); mode != "" {
		out["mode"] = mode
	}
	if names, ok := firstAny(fcc, "allowedFunctionNames", "allowed_function_names").([]any); ok && len(names) > 0 {
		out["allowedFunctionNames"] = names
	}
	if len(out) == 0 {
		return nil
	}
	return map[string]any{"functionCallingConfig": out}
}

func normalizeGenerationConfig(raw any, model string) map[string]any {
	gm, _ := raw.(map[string]any)
	if gm == nil {
		return nil
	}
	out := cloneJSONMap(gm)
	if reGemini3Or4.MatchString(model) {
		if tc, ok := firstAny(out, "thinkingConfig", "thinking_config").(map[string]any); ok {
			delete(out, "thinking_config")
			lv := strings.ToUpper(strings.TrimSpace(cmp.Or(strField(tc, "thinkingLevel"), strField(tc, "thinking_level"), "HIGH")))
			if lv != "LOW" && lv != "MEDIUM" && lv != "HIGH" {
				lv = "HIGH"
			}
			out["thinkingConfig"] = map[string]any{"includeThoughts": true, "thinkingLevel": lv}
		}
	}
	return out
}

// IsSignatureError reports whether an upstream HTTP 400 was caused by a mismatched or corrupted thoughtSignature.
func IsSignatureError(status int, body []byte) bool {
	return status == 400 && reSignatureErr400.Match(body)
}

// StripForeignThoughtSignatures replaces foreign thoughtSignature fields with DummyThoughtSignature (or strips them for Claude)
// so a single automatic retry can recover cross-account conversations.
func StripForeignThoughtSignatures(req map[string]any, model string) (map[string]any, bool) {
	cloned := cloneJSONMap(req)
	contents, _ := cloned["contents"].([]any)
	if len(contents) == 0 {
		return nil, false
	}
	isClaude := strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "claude-")
	changed := false
	for _, c := range contents {
		cm, _ := c.(map[string]any)
		parts, _ := cm["parts"].([]any)
		cm["parts"] = scrubTurnSignatures(parts, isClaude, &changed)
	}
	if !changed {
		return nil, false
	}
	return cloned, true
}

func scrubTurnSignatures(parts []any, isClaude bool, changed *bool) []any {
	var kept []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		sig := strField(pm, "thoughtSignature")
		th, _ := pm["thought"].(bool)
		if isClaude && (sig != "" || th) {
			*changed = true
			delete(pm, "thoughtSignature")
			if th {
				continue
			}
		} else if !isClaude && sig != "" && sig != DummyThoughtSignature {
			pm["thoughtSignature"] = DummyThoughtSignature
			*changed = true
		}
		kept = append(kept, pm)
	}
	return kept
}

func asPartsSlice(raw any) []any {
	if s, ok := raw.([]any); ok {
		return s
	}
	if m, ok := raw.(map[string]any); ok {
		return []any{m}
	}
	return nil
}

func appendPartTexts(dst []string, parts []any) []string {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if txt := strings.TrimSpace(strField(pm, "text")); txt != "" {
			dst = append(dst, txt)
		}
	}
	return dst
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func firstAny(m map[string]any, keys ...string) any {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func cloneJSONMap(src map[string]any) map[string]any {
	raw, err := json.Marshal(src)
	if err != nil {
		return map[string]any{}
	}
	var dst map[string]any
	_ = json.Unmarshal(raw, &dst)
	if dst == nil {
		return map[string]any{}
	}
	return dst
}
