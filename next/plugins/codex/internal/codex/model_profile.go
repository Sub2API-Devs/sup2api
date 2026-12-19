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
	ultraEffort                string
	disallowMax                bool
	supportsPersistent         bool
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
	case "gpt-6.3-astra":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
			ultraEffort:                "xhigh",
			supportsPersistent:         true,
		}
	case "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-astra":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
			ultraEffort:                "xhigh",
		}
	case "gpt-6", "gpt-6-sol":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
			ultraEffort:                "max",
		}
	case "gpt-6-luna":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "max",
		}
	case "gpt-5.6-sol", "gpt-daybreak-blue-latest":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "max",
		}
	case "gpt-5.6", "gpt-5.6-terra", "gpt-5.6-luna", "codex-auto-review":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "max",
		}
	case "gpt-daybreak-red-latest":
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "high",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "max",
		}
	case "gpt-5.5":
		return codexModelProfile{
			useResponsesLite:           false,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "xhigh",
			disallowMax:                true,
		}
	}

	switch {
	case strings.HasPrefix(m, "gpt-6.3"):
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
			ultraEffort:                "xhigh",
			supportsPersistent:         true,
		}
	case strings.HasPrefix(m, "gpt-6"):
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "low",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: true,
			ultraEffort:                "xhigh",
		}
	case strings.HasPrefix(m, "gpt-5.6"), strings.HasPrefix(m, "gpt-daybreak"):
		return codexModelProfile{
			useResponsesLite:           true,
			defaultReasoningEffort:     "medium",
			defaultVerbosity:           "low",
			nodeReplAutoReviewRequired: false,
			ultraEffort:                "max",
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
			ultraEffort:                "xhigh",
			disallowMax:                true,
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

func isNoReasoningEffort(effort string) bool {
	return strings.EqualFold(effort, "none") || strings.EqualFold(effort, "disabled")
}

// normalizeReasoningEffort aligns effort values with `codex-rs` `0.179.0`
// `protocol/src/openai_models/reasoning_effort.rs`: clamps legacy `"minimal"`
// to `"low"` on Responses Lite models, resolves `"ultra"` to the model's
// multi-agent/max level, resolves `"persistent"` / `"disabled"` to wire
// `"disabled"` on persistent-capable models (`gpt-6.3*`), clamps `"max"` to
// `"xhigh"` on models without `max` (`gpt-5.5`), and falls back to the model's
// default effort on unrecognized strings.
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
	case "none", "minimal", "low", "medium", "high", "xhigh":
		return lower
	case "max":
		if profile.disallowMax {
			return "xhigh"
		}
		return "max"
	case "ultra":
		if profile.ultraEffort != "" {
			return profile.ultraEffort
		}
		if profile.disallowMax {
			return "xhigh"
		}
		return "max"
	case "persistent", "disabled":
		if profile.supportsPersistent {
			return "disabled"
		}
		if profile.defaultReasoningEffort != "" {
			return profile.defaultReasoningEffort
		}
		return "medium"
	default:
		if profile.defaultReasoningEffort != "" {
			return profile.defaultReasoningEffort
		}
		return "medium"
	}
}

func normalizeReasoningSummaryValue(raw string) (summary string, explicitlyOmitted, valid bool) {
	switch norm := strings.ToLower(strings.TrimSpace(raw)); norm {
	case "":
		return "", false, false
	case "none":
		return "", true, true
	case "auto", "concise", "detailed":
		return norm, false, true
	default:
		return "", false, false
	}
}

func normalizeReasoningContextValue(raw string, allowAllTurns bool) string {
	switch norm := strings.ToLower(strings.TrimSpace(raw)); norm {
	case "auto", "current_turn":
		return norm
	case "all_turns":
		if allowAllTurns {
			return "all_turns"
		}
		return ""
	default:
		return ""
	}
}

// sanitizeAndApplyReasoningAndText validates and normalizes top-level
// `reasoning` (`effort`, `summary`, `context`) and `text` (`verbosity`,
// `format`), stripping unknown subkeys and populating missing model defaults
// when `populateDefaults` is true.
func sanitizeAndApplyReasoningAndText(
	d *jsonedit.Doc,
	root gjson.Result,
	profile codexModelProfile,
	populateDefaults, useRLite, inferredLite, hasCodexTurnMetadata bool,
) (effectiveEffort, effectiveSummary string) {
	r := root.Get("reasoning")
	allowAllTurns := useRLite || inferredLite

	switch {
	case !r.Exists() || r.Type == gjson.Null:
		if populateDefaults {
			var effortVal any
			if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
				if s := normalizeReasoningEffort(topRE.Str, profile); s != "" {
					effortVal = s
					effectiveEffort = s
				}
			}
			if effortVal == nil && profile.defaultReasoningEffort != "" {
				effortVal = profile.defaultReasoningEffort
				effectiveEffort = profile.defaultReasoningEffort
			}
			var summaryVal, contextVal string
			if effortVal != nil && !isNoReasoningEffort(effectiveEffort) {
				summaryVal = "auto"
			}
			if useRLite {
				contextVal = "all_turns"
			}
			if effortVal != nil || summaryVal != "" || contextVal != "" {
				d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
					Effort:  effortVal,
					Summary: summaryVal,
					Context: contextVal,
				}))
			}
			effectiveSummary = summaryVal
		}

	case !r.IsObject():
		fallbackEffort := profile.defaultReasoningEffort
		if fallbackEffort == "" {
			fallbackEffort = "medium"
		}
		if r.Type == gjson.String {
			if s := normalizeReasoningEffort(r.Str, profile); s != "" {
				fallbackEffort = s
			}
		}
		effectiveEffort = fallbackEffort
		var summaryVal, contextVal string
		if !isNoReasoningEffort(effectiveEffort) {
			summaryVal = "auto"
		}
		if useRLite {
			contextVal = "all_turns"
		}
		d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
			Effort:  fallbackEffort,
			Summary: summaryVal,
			Context: contextVal,
		}))
		effectiveSummary = summaryVal

	default:
		var effortVal any
		ef := r.Get("effort")
		switch {
		case ef.Type == gjson.String:
			if s := normalizeReasoningEffort(ef.Str, profile); s != "" {
				effortVal = s
				effectiveEffort = s
			}
		case ef.Type == gjson.Number:
			if n := ef.Int(); n > 0 && float64(n) == ef.Float() {
				effortVal = n
				effectiveEffort = strconv.FormatInt(n, 10)
			} else {
				fb := profile.defaultReasoningEffort
				if fb == "" {
					fb = "medium"
				}
				effortVal = fb
				effectiveEffort = fb
			}
		case ef.Exists() && ef.Type != gjson.Null:
			fb := profile.defaultReasoningEffort
			if fb == "" {
				fb = "medium"
			}
			effortVal = fb
			effectiveEffort = fb
		}
		if effortVal == nil && populateDefaults {
			if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
				if s := normalizeReasoningEffort(topRE.Str, profile); s != "" {
					effortVal = s
					effectiveEffort = s
				}
			}
			if effortVal == nil && profile.defaultReasoningEffort != "" {
				effortVal = profile.defaultReasoningEffort
				effectiveEffort = profile.defaultReasoningEffort
			}
		}

		var summaryVal string
		explicitSummaryOmitted := false
		sm := r.Get("summary")
		switch {
		case sm.Exists() && sm.Type != gjson.Null:
			if sm.Type == gjson.String {
				normSm, omitted, valid := normalizeReasoningSummaryValue(sm.Str)
				if omitted {
					explicitSummaryOmitted = true
				} else if valid {
					summaryVal = normSm
				} else if !isNoReasoningEffort(effectiveEffort) {
					summaryVal = "auto"
				} else {
					explicitSummaryOmitted = true
				}
			} else if !isNoReasoningEffort(effectiveEffort) {
				summaryVal = "auto"
			} else {
				explicitSummaryOmitted = true
			}
		case hasCodexTurnMetadata && !sm.Exists():
			// Real Codex CLI with hide_agent_reasoning omits reasoning.summary inside
			// an explicit reasoning object; preserve that omission verbatim.
			explicitSummaryOmitted = true
		}
		if isNoReasoningEffort(effectiveEffort) {
			summaryVal = ""
			explicitSummaryOmitted = true
		}
		if summaryVal == "" && !explicitSummaryOmitted && populateDefaults && effortVal != nil && !isNoReasoningEffort(effectiveEffort) {
			summaryVal = "auto"
		}

		var contextVal string
		if cx := r.Get("context"); cx.Type == gjson.String {
			contextVal = normalizeReasoningContextValue(cx.Str, allowAllTurns)
		}
		if contextVal == "" && useRLite {
			contextVal = "all_turns"
		}

		if effortVal != nil || summaryVal != "" || contextVal != "" {
			d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
				Effort:  effortVal,
				Summary: summaryVal,
				Context: contextVal,
			}))
		} else {
			d.Set("reasoning", []byte("null"))
		}
		effectiveSummary = summaryVal
	}

	sanitizeTextControls(d, root.Get("text"), profile, populateDefaults)
	return effectiveEffort, effectiveSummary
}

func sanitizeTextControls(d *jsonedit.Doc, txt gjson.Result, profile codexModelProfile, populateDefaults bool) {
	supportsVerbosity := profile.defaultVerbosity != ""
	if !txt.Exists() || txt.Type == gjson.Null {
		if txt.Exists() {
			d.Delete("text")
		}
		if populateDefaults && supportsVerbosity {
			d.Set("text", []byte(`{"verbosity":`+strconv.Quote(profile.defaultVerbosity)+`}`))
		}
		return
	}
	if !txt.IsObject() {
		if populateDefaults && supportsVerbosity {
			d.Set("text", []byte(`{"verbosity":`+strconv.Quote(profile.defaultVerbosity)+`}`))
		} else {
			d.Delete("text")
		}
		return
	}

	var verb string
	if supportsVerbosity {
		if v := txt.Get("verbosity"); v.Type == gjson.String {
			switch nv := strings.ToLower(strings.TrimSpace(v.Str)); nv {
			case "low", "medium", "high":
				verb = nv
			}
		}
		if verb == "" && populateDefaults {
			verb = profile.defaultVerbosity
		}
	}

	var fmtRaw []byte
	if f := txt.Get("format"); f.IsObject() {
		switch strings.TrimSpace(f.Get("type").Str) {
		case "text":
			fmtRaw = []byte(`{"type":"text"}`)
		case "json_object":
			fmtRaw = []byte(`{"type":"json_object"}`)
		case "json_schema":
			if f.Get("schema").IsObject() && strings.TrimSpace(f.Get("name").Str) != "" {
				strict := "false"
				if f.Get("strict").Type == gjson.True {
					strict = "true"
				}
				schemaRaw := compactOrRawJSON([]byte(f.Get("schema").Raw))
				nameRaw := strconv.Quote(strings.TrimSpace(f.Get("name").Str))
				if desc := strings.TrimSpace(f.Get("description").Str); desc != "" {
					fmtRaw = []byte(`{"type":"json_schema","strict":` + strict + `,"schema":` + string(schemaRaw) + `,"name":` + nameRaw + `,"description":` + strconv.Quote(desc) + `}`)
				} else {
					fmtRaw = []byte(`{"type":"json_schema","strict":` + strict + `,"schema":` + string(schemaRaw) + `,"name":` + nameRaw + `}`)
				}
			}
		}
	}

	switch {
	case verb == "" && len(fmtRaw) == 0:
		d.Delete("text")
	case verb != "" && len(fmtRaw) == 0:
		d.Replace(txt, []byte(`{"verbosity":`+strconv.Quote(verb)+`}`))
	case verb == "" && len(fmtRaw) > 0:
		d.Replace(txt, []byte(`{"format":`+string(fmtRaw)+`}`))
	default:
		d.Replace(txt, []byte(`{"verbosity":`+strconv.Quote(verb)+`,"format":`+string(fmtRaw)+`}`))
	}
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

func (o *fieldOrder) applyWithStashed(src, inputOverride []byte, stashed map[string][]byte) []byte {
	parsed := parseBytesReadOnly(src)
	if !parsed.IsObject() {
		return src
	}

	known := make([][]byte, len(o.keys))
	alreadyOrdered := len(inputOverride) == 0 && len(stashed) == 0
	prevRank := -1

	parsed.ForEach(func(k, v gjson.Result) bool {
		key := k.Str
		if rank, ok := o.rank[key]; ok {
			valSlice := sliceOfResult(src, v)
			if key == "input" && len(inputOverride) > 0 {
				valSlice = inputOverride
			} else if raw, ok := stashed[key]; ok {
				valSlice = raw
			}
			if rank < prevRank {
				alreadyOrdered = false
			}
			prevRank = rank
			known[rank] = valSlice
		} else {
			alreadyOrdered = false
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

	exactCap := 2
	nFields := 0
	for i, key := range o.keys {
		if val := known[i]; len(val) > 0 {
			exactCap += len(key) + 3 + len(val)
			nFields++
		}
	}
	if nFields > 1 {
		exactCap += nFields - 1
	}

	out := make([]byte, 0, exactCap)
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
	out = append(out, '}')
	return out
}
