package wiredisguise

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

var unsupportedFields = []string{
	"max_output_tokens",
	"max_completion_tokens",
	"temperature",
	"top_p",
	"frequency_penalty",
	"presence_penalty",
	"user",
	"metadata",
	"safety_identifier",
	"truncation",
	"prompt_cache_retention",
	"stop_sequences",
	"chat_template_kwargs",
	"max_tool_calls",
	"background",
	"modalities",
	"audio",
	"prediction",
	"logprobs",
	"top_logprobs",
	"n",
	"response_format",
	"seed",
	"web_search_options",
	"conversation",
	"conversation_id",
	"moderation",
	"context_management",
	"previous_response_id",
	"generate",
	"reasoning_effort",
	"type",
	"request_country",
	"access_programs",
}

var wsKeptFields = map[string]bool{
	"previous_response_id": true,
	"generate":             true,
	"type":                 true,
}

var touchedTopLevelKeys = func() map[string]bool {
	m := make(map[string]bool, len(unsupportedFields)+22)
	for _, k := range unsupportedFields {
		m[k] = true
	}
	for _, k := range []string{
		"model", "service_tier", "tools", "parallel_tool_calls",
		"reasoning", "text", "stream_options", "instructions",
		"input", "store", "stream", "tool_choice", "include",
		"prompt_cache_key", "prompt_cache_options", "client_metadata",
	} {
		m[k] = true
	}
	return m
}()

func normalizeToolChoice(d *jsonedit.Doc, tc gjson.Result) string {
	replacement, canonical := NormalizeToolChoiceSpec(tc)
	if len(replacement) > 0 {
		if tc.Exists() {
			d.Replace(tc, replacement)
		} else {
			d.Set("tool_choice", replacement)
		}
	}
	return canonical
}

// rewriteInclude restricts include[] to official codex-rs 0.180.0 client.rs:1478-1481
// (["reasoning.encrypted_content"], plus "output.encrypted_content" only if requested).
func rewriteInclude(d *jsonedit.Doc, inc gjson.Result) {
	kept := []string{"reasoning.encrypted_content"}
	if inc.IsArray() {
		inc.ForEach(func(_, elem gjson.Result) bool {
			if elem.Type == gjson.String && strings.TrimSpace(elem.Str) == "output.encrypted_content" && !slices.Contains(kept, "output.encrypted_content") {
				kept = append(kept, "output.encrypted_content")
			}
			return true
		})
	}
	encoded, _ := json.Marshal(kept)
	if inc.Exists() {
		d.Replace(inc, encoded)
	} else {
		d.Set("include", encoded)
	}
}

func normalizeParallelToolCalls(d *jsonedit.Doc, ptc gjson.Result, isRLite bool) {
	if isRLite {
		d.Set("parallel_tool_calls", []byte("false"))
		return
	}
	if !ptc.Exists() || ptc.Type == gjson.Null {
		d.Set("parallel_tool_calls", []byte("true"))
		return
	}
	if ptc.Type != gjson.True && ptc.Type != gjson.False {
		d.Set("parallel_tool_calls", []byte("false"))
	}
}

func normalizeServiceTier(d *jsonedit.Doc, st gjson.Result, profile ModelProfile) string {
	if !st.Exists() {
		return ""
	}
	if st.Type != gjson.String {
		d.Delete("service_tier")
		return ""
	}
	norm := NormalizeServiceTierValue(st.Str, profile)
	if norm == "" {
		d.Delete("service_tier")
		return ""
	}
	if st.Str != norm {
		d.Set("service_tier", []byte(strconv.Quote(norm)))
	}
	return norm
}

func sanitizePromptCacheOptions(d *jsonedit.Doc, pco gjson.Result) {
	if !pco.Exists() {
		return
	}
	if pco.IsObject() {
		switch ttl := strings.TrimSpace(pco.Get("ttl").Str); ttl {
		case "30m", "12h":
			d.Replace(pco, []byte(`{"ttl":`+strconv.Quote(ttl)+`}`))
			return
		}
	}
	d.Delete("prompt_cache_options")
}

func stashLargeUntouchedFields(d *jsonedit.Doc, body []byte, root gjson.Result, order *fieldOrder) map[string][]byte {
	if len(body) <= 65536 {
		return nil
	}
	var keyCounts map[string]int
	root.ForEach(func(k, v gjson.Result) bool {
		if _, allowed := order.rank[k.Str]; allowed && len(v.Raw) > 4096 && !touchedTopLevelKeys[k.Str] {
			if keyCounts == nil {
				keyCounts = make(map[string]int, 4)
			}
			keyCounts[k.Str]++
		}
		return true
	})
	if len(keyCounts) == 0 {
		return nil
	}
	stashed := make(map[string][]byte, len(keyCounts))
	root.ForEach(func(k, v gjson.Result) bool {
		if keyCounts[k.Str] == 1 && len(v.Raw) > 4096 && !touchedTopLevelKeys[k.Str] {
			stashed[k.Str] = sliceOfResult(body, v)
			d.Replace(v, []byte("null"))
		}
		return true
	})
	return stashed
}
