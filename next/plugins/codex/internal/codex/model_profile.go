package codex

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// codexModelProfile captures per-model wire defaults from official
// `codex-rs/models-manager/models.json`.
type codexModelProfile struct {
	useResponsesLite           bool
	defaultReasoningEffort     string
	defaultVerbosity           string
	nodeReplAutoReviewRequired bool
}

func canonicalModelSlug(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(m, '/'); slash >= 0 {
		m = strings.TrimSpace(m[slash+1:])
	}
	return m
}

func modelProfileFor(model string) codexModelProfile {
	m := canonicalModelSlug(model)
	switch m {
	case "":
		return codexModelProfile{}
	case "gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-astra":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
		}
	case "gpt-6", "gpt-6-sol":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
		}
	case "gpt-6-luna":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	case "gpt-5.6-sol", "gpt-daybreak-blue-latest":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	case "gpt-5.6", "gpt-5.6-terra", "gpt-5.6-luna", "codex-auto-review":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	case "gpt-daybreak-red-latest":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "high",
			nodeReplAutoReviewRequired: false,
		}
	case "gpt-5.5":
		return codexModelProfile{
			useResponsesLite:           false,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	}

	switch {
	case strings.HasPrefix(m, "gpt-6"):
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
		}
	case strings.HasPrefix(m, "gpt-5.6"), strings.HasPrefix(m, "gpt-daybreak"):
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	case strings.HasPrefix(m, "gpt-5"),
		strings.Contains(m, "codex"),
		strings.HasPrefix(m, "o1"),
		strings.HasPrefix(m, "o3"),
		strings.HasPrefix(m, "o4"):
		return codexModelProfile{
			useResponsesLite:           false,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
		}
	default:
		return codexModelProfile{}
	}
}

// canAutoEnableResponsesLite reports whether a non-Codex client request can
// safely use official Responses Lite (`x-openai-internal-codex-responses-lite: true`,
// `reasoning.context: "all_turns"`, `parallel_tool_calls: false`, and `tools`
// packed into `input[0]` `additional_tools`). Requests that force a specific
// `tool_choice` (`"required"`, `"none"`, or named tool object) or declare hosted
// server-side tools (`web_search`, `image_generation`, `mcp`, etc.) stay on the
// standard Responses path so forced tool semantics are preserved.
func canAutoEnableResponsesLite(root gjson.Result, profile codexModelProfile) bool {
	if !profile.useResponsesLite {
		return false
	}
	if tc := root.Get("tool_choice"); tc.Exists() && tc.Type != gjson.Null {
		if tc.Type != gjson.String || !strings.EqualFold(strings.TrimSpace(tc.Str), "auto") {
			return false
		}
	}
	tools := root.Get("tools")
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
		case "function", "custom":
			if strings.TrimSpace(t.Get("name").Str) == "" {
				compatible = false
				return false
			}
		case "namespace":
			if strings.TrimSpace(t.Get("name").Str) == "" || !t.Get("tools").IsArray() {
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

type rliteFunctionTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Strict       bool            `json:"strict"`
	DeferLoading *bool           `json:"defer_loading,omitempty"`
	Parameters   json.RawMessage `json:"parameters"`
}

type rliteCustomTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	DeferLoading *bool           `json:"defer_loading,omitempty"`
	Format       json.RawMessage `json:"format"`
}

type rliteNamespace struct {
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Tools       []json.RawMessage `json:"tools"`
}

type rliteAdditionalToolsItem struct {
	ID    string          `json:"id"`
	Type  string          `json:"type"`
	Role  string          `json:"role"`
	Tools json.RawMessage `json:"tools"`
}

var (
	emptyObjectParams = json.RawMessage(`{"type":"object","properties":{}}`)
	defaultTextFormat = json.RawMessage(`{"type":"text","syntax":"","definition":""}`)
)

func normalizeRLiteMemberTool(t gjson.Result) (json.RawMessage, bool) {
	var deferLoading *bool
	if dl := t.Get("defer_loading"); dl.Type == gjson.True || dl.Type == gjson.False {
		b := dl.Bool()
		deferLoading = &b
	}
	switch t.Get("type").Str {
	case "function":
		name := strings.TrimSpace(t.Get("name").Str)
		if name == "" {
			return nil, false
		}
		params := emptyObjectParams
		if p := t.Get("parameters"); p.IsObject() {
			params = compactOrRawJSON([]byte(p.Raw))
		}
		return marshalJSONNoEscape(rliteFunctionTool{
			Type:         "function",
			Name:         name,
			Description:  t.Get("description").Str,
			Strict:       t.Get("strict").Bool(),
			DeferLoading: deferLoading,
			Parameters:   params,
		}), true
	case "custom":
		name := strings.TrimSpace(t.Get("name").Str)
		if name == "" {
			return nil, false
		}
		format := defaultTextFormat
		if f := t.Get("format"); f.IsObject() {
			format = compactOrRawJSON([]byte(f.Raw))
		}
		return marshalJSONNoEscape(rliteCustomTool{
			Type:         "custom",
			Name:         name,
			Description:  t.Get("description").Str,
			DeferLoading: deferLoading,
			Format:       format,
		}), true
	default:
		return nil, false
	}
}

// buildRLiteAdditionalTools packs top-level `tools` into an official
// `ResponseItem::AdditionalTools` developer item matching
// `create_tools_json_for_responses_lite` (`codex-rs/tools/src/tool_spec.rs:127-169`).
func buildRLiteAdditionalTools(tools gjson.Result, threadID string) ([]byte, bool) {
	if !tools.IsArray() {
		return nil, true
	}
	var members []json.RawMessage
	var fnDescription string
	fnInsertIdx := -1
	var outSpecs []json.RawMessage

	ok := true
	tools.ForEach(func(_, t gjson.Result) bool {
		switch t.Get("type").Str {
		case "function", "custom":
			norm, valid := normalizeRLiteMemberTool(t)
			if !valid {
				ok = false
				return false
			}
			if fnInsertIdx < 0 {
				fnInsertIdx = len(outSpecs)
			}
			members = append(members, norm)
		case "namespace":
			nsName := strings.TrimSpace(t.Get("name").Str)
			if nsName == "functions" {
				if desc := strings.TrimSpace(t.Get("description").Str); desc != "" {
					fnDescription = desc
				}
				if fnInsertIdx < 0 {
					fnInsertIdx = len(outSpecs)
				}
				t.Get("tools").ForEach(func(_, sub gjson.Result) bool {
					norm, valid := normalizeRLiteMemberTool(sub)
					if !valid {
						ok = false
						return false
					}
					members = append(members, norm)
					return true
				})
				if !ok {
					return false
				}
			} else {
				outSpecs = append(outSpecs, compactOrRawJSON([]byte(t.Raw)))
			}
		default:
			ok = false
			return false
		}
		return true
	})
	if !ok {
		return nil, false
	}
	if fnInsertIdx >= 0 && len(members) > 0 {
		nsBytes := marshalJSONNoEscape(rliteNamespace{
			Type:        "namespace",
			Name:        "functions",
			Description: fnDescription,
			Tools:       members,
		})
		outSpecs = append(outSpecs, nil)
		copy(outSpecs[fnInsertIdx+1:], outSpecs[fnInsertIdx:])
		outSpecs[fnInsertIdx] = nsBytes
	}
	if len(outSpecs) == 0 {
		return nil, true
	}
	toolsJSON := marshalJSONNoEscape(outSpecs)
	atID := "at_" + threadContentUUIDv5(threadID, toolsJSON)
	return marshalJSONNoEscape(rliteAdditionalToolsItem{
		ID:    atID,
		Type:  "additional_tools",
		Role:  "developer",
		Tools: toolsJSON,
	}), true
}

type reasoningWire struct {
	Effort  any    `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	Context string `json:"context,omitempty"`
}

// normalizeReasoningEffort clamps legacy GPT-5 `"minimal"` effort to `"low"`
// on GPT-6 / GPT-5.6 / Daybreak models (`useResponsesLite == true`), whose
// upstream supported set starts at `"low"` (`low`, `medium`, `high`, `xhigh`, `max`).
func normalizeReasoningEffort(effort string, profile codexModelProfile) string {
	trimmed := strings.TrimSpace(effort)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if profile.useResponsesLite && lower == "minimal" {
		return "low"
	}
	switch lower {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return lower
	default:
		return trimmed
	}
}

// applyModelDefaults inspects `reasoning` (`effort`, `summary`, `context`) and
// `text.verbosity` field by field and populates only the missing defaults from
// official `models.json` while preserving any explicit client values.
func applyModelDefaults(
	d *jsonedit.Doc,
	root gjson.Result,
	profile codexModelProfile,
	useRLite bool,
) (effectiveEffort string, hasReasoningSummary bool) {
	r := root.Get("reasoning")
	var effortVal any
	if r.IsObject() {
		ef := r.Get("effort")
		switch ef.Type {
		case gjson.String:
			if s := normalizeReasoningEffort(ef.Str, profile); s != "" {
				effortVal = s
				effectiveEffort = s
			}
		case gjson.Number:
			if n := ef.Int(); n > 0 {
				effortVal = n
				effectiveEffort = strconv.FormatInt(n, 10)
			}
		}
	}
	if effortVal == nil {
		if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
			if s := normalizeReasoningEffort(topRE.Str, profile); s != "" {
				effortVal = s
				effectiveEffort = s
			}
		}
	}
	if effortVal == nil && profile.defaultReasoningEffort != "" {
		effortVal = profile.defaultReasoningEffort
		effectiveEffort = profile.defaultReasoningEffort
	}

	var summaryVal string
	explicitSummaryNone := false
	if r.IsObject() {
		if sm := r.Get("summary"); sm.Type == gjson.String {
			trimmed := strings.TrimSpace(sm.Str)
			if strings.EqualFold(trimmed, "none") {
				explicitSummaryNone = true
			} else if trimmed != "" {
				summaryVal = trimmed
			}
		}
	}
	if summaryVal == "" && !explicitSummaryNone && effortVal != nil && !strings.EqualFold(effectiveEffort, "none") {
		summaryVal = "auto"
	}

	var contextVal string
	if useRLite {
		if r.IsObject() {
			if cx := r.Get("context"); cx.Type == gjson.String {
				contextVal = strings.TrimSpace(cx.Str)
			}
		}
		if contextVal == "" {
			contextVal = "all_turns"
		}
	} else if r.IsObject() {
		if cx := r.Get("context"); cx.Type == gjson.String {
			trimmed := strings.TrimSpace(cx.Str)
			if !strings.EqualFold(trimmed, "all_turns") {
				contextVal = trimmed
			}
		}
	}

	if effortVal != nil || summaryVal != "" || contextVal != "" {
		d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
			Effort:  effortVal,
			Summary: summaryVal,
			Context: contextVal,
		}))
	}

	if profile.defaultVerbosity != "" {
		txt := root.Get("text")
		switch {
		case !txt.Exists() || txt.Type == gjson.Null:
			d.Set("text", []byte(`{"verbosity":`+strconv.Quote(profile.defaultVerbosity)+`}`))
		case txt.IsObject() && !txt.Get("verbosity").Exists():
			rawTxt := []byte(txt.Raw)
			editedTxt, err := jsonedit.Edit(rawTxt, func(sub *jsonedit.Doc) {
				sub.Set("verbosity", []byte(strconv.Quote(profile.defaultVerbosity)))
			})
			if err == nil {
				d.Replace(txt, editedTxt)
			}
		}
	}

	return effectiveEffort, summaryVal != ""
}

// fieldOrder is the declaration order of an official request struct, which
// serde serializes in order; routing fields (`model`, `stream`,
// `service_tier`) stay ahead of a potentially multi-megabyte `input`.
type fieldOrder struct {
	keys []string
	rank map[string]int
}

func newFieldOrder(keys ...string) fieldOrder {
	m := make(map[string]int, len(keys))
	for i, k := range keys {
		m[k] = i
	}
	return fieldOrder{keys: keys, rank: m}
}

// httpFieldOrder is `ResponsesApiRequest` (`codex-rs/codex-api/src/common.rs`).
var httpFieldOrder = newFieldOrder(
	"model",
	"stream",
	"service_tier",
	"input",
	"tools",
	"tool_choice",
	"parallel_tool_calls",
	"reasoning",
	"store",
	"stream_options",
	"include",
	"prompt_cache_key",
	"prompt_cache_options",
	"text",
	"client_metadata",
	"access_programs",
	"request_country",
)

// wsFieldOrder is `ResponsesWsRequest::ResponseCreate` (`#[serde(tag =
// "type")]`, so `type` comes first) around `ResponseCreateWsRequest`
// (`codex-rs/codex-api/src/common.rs`): no `instructions`, plus
// `previous_response_id` and `generate`.
var wsFieldOrder = newFieldOrder(
	"type",
	"model",
	"stream",
	"service_tier",
	"previous_response_id",
	"input",
	"tools",
	"tool_choice",
	"parallel_tool_calls",
	"reasoning",
	"store",
	"stream_options",
	"include",
	"prompt_cache_key",
	"prompt_cache_options",
	"text",
	"generate",
	"client_metadata",
	"access_programs",
	"request_country",
)

type rawJSONField struct {
	key string
	val []byte
}

// orderResponsesTopLevelFields orders a payload as `ResponsesApiRequest`.
func orderResponsesTopLevelFields(src, inputOverride []byte) []byte {
	return httpFieldOrder.apply(src, inputOverride)
}

// apply reorders top-level JSON object members to match the struct without
// re-parsing or re-allocating nested `input` items. When `inputOverride` is
// non-nil, it is spliced in as the `"input"` value directly so callers do not
// have to copy a multi-megabyte `input` twice through `jsonedit.Doc`. Like
// serde (`reasoning: Option<Reasoning>` without skip_serializing_if), a
// missing `reasoning` is written as `null`.
func (o *fieldOrder) apply(src, inputOverride []byte) []byte {
	parsed := parseBytesReadOnly(src)
	if !parsed.IsObject() {
		return src
	}

	known := make([][]byte, len(o.keys))
	var extra []rawJSONField
	alreadyOrdered := len(inputOverride) == 0
	prevRank := -1

	parsed.ForEach(func(k, v gjson.Result) bool {
		key := k.Str
		valSlice := sliceOfResult(src, v)
		if key == "input" && len(inputOverride) > 0 {
			valSlice = inputOverride
		}
		if rank, ok := o.rank[key]; ok {
			if len(extra) > 0 || rank < prevRank {
				alreadyOrdered = false
			}
			prevRank = rank
			known[rank] = valSlice
		} else {
			extra = append(extra, rawJSONField{key: key, val: valSlice})
		}
		return true
	})
	if len(inputOverride) > 0 {
		known[o.rank["input"]] = inputOverride
	}
	if r := o.rank["reasoning"]; len(known[r]) == 0 {
		known[r] = []byte("null")
		alreadyOrdered = false
	}

	if alreadyOrdered {
		return src
	}

	out := make([]byte, 0, len(src)+len(inputOverride)+8)
	out = append(out, '{')
	first := true
	appendField := func(key string, val []byte) {
		if !first {
			out = append(out, ',')
		}
		first = false
		out = strconv.AppendQuote(out, key)
		out = append(out, ':')
		out = append(out, val...)
	}

	for i, key := range o.keys {
		if val := known[i]; len(val) > 0 {
			appendField(key, val)
		}
	}
	for _, f := range extra {
		appendField(f.key, f.val)
	}
	out = append(out, '}')
	return out
}
