package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type reasoningWire struct {
	Effort  any    `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	Context string `json:"context,omitempty"`
}

// isEffortNone reports whether effort is literally "none".
// Note ([P1] F-1): "disabled" is gpt-6.3*'s Persistent mode (ReasoningEffort::Persistent -> "disabled"),
// which in official codex-rs DOES populate reasoning.summary = "auto" and
// stream_options = {"reasoning_summary_delivery": "sequential_cutoff"}.
func isEffortNone(effort string) bool {
	return strings.EqualFold(strings.TrimSpace(effort), "none")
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

// sanitizeAndApplyReasoningAndText validates and normalizes top-level reasoning
// (effort, summary, context) and text (verbosity, format), matching
// codex-rs/core/src/client.rs:1307-1326, 1453-1458:
//   - NEVER wipes an explicitly supplied valid reasoning.summary ("auto", "concise", "detailed"),
//     even when effectiveEffort is "disabled" or "none".
//   - When populateDefaults fills a missing summary, "disabled" (Persistent mode)
//     receives "summary": "auto", omitting default summary ONLY when effectiveEffort == "none".
func sanitizeAndApplyReasoningAndText(
	d *jsonedit.Doc,
	root gjson.Result,
	profile ModelProfile,
	populateDefaults, useRLite, inferredLite, hasCodexTurnMetadata bool,
) (effectiveEffort, effectiveSummary string) {
	r := root.Get("reasoning")
	allowAllTurns := useRLite || inferredLite

	switch {
	case !r.Exists() || r.Type == gjson.Null:
		if populateDefaults {
			var effortVal any
			if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
				if s := NormalizeReasoningEffort(topRE.Str, profile); s != "" {
					effortVal, effectiveEffort = s, s
				}
			}
			if effortVal == nil && profile.DefaultReasoningEffort != "" {
				effortVal, effectiveEffort = profile.DefaultReasoningEffort, profile.DefaultReasoningEffort
			}
			var summaryVal, contextVal string
			if effortVal != nil && !isEffortNone(effectiveEffort) {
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
		fallbackEffort := cmp.Or(profile.DefaultReasoningEffort, "medium")
		if r.Type == gjson.String {
			if s := NormalizeReasoningEffort(r.Str, profile); s != "" {
				fallbackEffort = s
			}
		}
		effectiveEffort = fallbackEffort
		var summaryVal, contextVal string
		if !isEffortNone(effectiveEffort) {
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
		effortVal, effectiveEffort = resolveReasoningObjectEffort(r.Get("effort"), root.Get("reasoning_effort"), profile, populateDefaults)
		summaryVal, explicitOmitted := resolveReasoningObjectSummary(r.Get("summary"), effectiveEffort, hasCodexTurnMetadata)
		if summaryVal == "" && !explicitOmitted && populateDefaults && effortVal != nil && !isEffortNone(effectiveEffort) {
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

	sanitizeTextControls(d, root.Get("text"), root.Get("response_format"), profile, populateDefaults)
	return effectiveEffort, effectiveSummary
}

func resolveReasoningObjectEffort(ef, topRE gjson.Result, profile ModelProfile, populateDefaults bool) (any, string) {
	var effortVal any
	var effective string
	switch {
	case ef.Type == gjson.String:
		if s := NormalizeReasoningEffort(ef.Str, profile); s != "" {
			effortVal, effective = s, s
		}
	case ef.Type == gjson.Number:
		if n := ef.Int(); n > 0 && float64(n) == ef.Float() {
			effortVal, effective = n, strconv.FormatInt(n, 10)
		} else {
			fb := cmp.Or(profile.DefaultReasoningEffort, "medium")
			effortVal, effective = fb, fb
		}
	case ef.Exists() && ef.Type != gjson.Null:
		fb := cmp.Or(profile.DefaultReasoningEffort, "medium")
		effortVal, effective = fb, fb
	}
	if effortVal == nil && populateDefaults {
		if topRE.Type == gjson.String {
			if s := NormalizeReasoningEffort(topRE.Str, profile); s != "" {
				effortVal, effective = s, s
			}
		}
		if effortVal == nil && profile.DefaultReasoningEffort != "" {
			effortVal, effective = profile.DefaultReasoningEffort, profile.DefaultReasoningEffort
		}
	}
	return effortVal, effective
}

func resolveReasoningObjectSummary(sm gjson.Result, effectiveEffort string, hasCodexTurnMetadata bool) (summaryVal string, explicitOmitted bool) {
	if sm.Exists() && sm.Type != gjson.Null {
		if sm.Type == gjson.String {
			normSm, omitted, valid := normalizeReasoningSummaryValue(sm.Str)
			switch {
			case omitted:
				return "", true
			case valid:
				return normSm, false
			case !isEffortNone(effectiveEffort):
				return "auto", false
			default:
				return "", true
			}
		}
		if !isEffortNone(effectiveEffort) {
			return "auto", false
		}
		return "", true
	}
	if hasCodexTurnMetadata && !sm.Exists() {
		return "", true
	}
	return "", false
}

func applyStreamOptions(d *jsonedit.Doc, root gjson.Result, emulateClient, populateDefaults bool, reasoningSummary string) {
	so := root.Get("stream_options")
	if !so.Exists() {
		if populateDefaults && reasoningSummary != "" {
			d.Set("stream_options", []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
		}
		return
	}
	if so.Type == gjson.Null {
		if populateDefaults && reasoningSummary != "" {
			d.Set("stream_options", []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
		} else {
			d.Delete("stream_options")
		}
		return
	}
	rsd := so.Get("reasoning_summary_delivery")
	omitForEmptySummary := (emulateClient || root.Get("reasoning").Exists()) && reasoningSummary == ""
	if !omitForEmptySummary && so.IsObject() && rsd.Type == gjson.String && strings.EqualFold(strings.TrimSpace(rsd.Str), "sequential_cutoff") {
		d.Replace(so, []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
	} else {
		d.Delete("stream_options")
	}
}

func buildTextFormatJSON(f gjson.Result) []byte {
	if !f.IsObject() {
		return nil
	}
	switch strings.TrimSpace(f.Get("type").Str) {
	case "text":
		return []byte(`{"type":"text"}`)
	case "json_object":
		return []byte(`{"type":"json_object"}`)
	case "json_schema":
		src := f
		if !src.Get("schema").IsObject() && f.Get("json_schema").IsObject() {
			src = f.Get("json_schema")
		}
		schemaObj := src.Get("schema")
		if !schemaObj.IsObject() {
			return nil
		}
		name := cmp.Or(strings.TrimSpace(src.Get("name").Str), strings.TrimSpace(f.Get("name").Str), "codex_output_schema")
		strict := "false"
		if src.Get("strict").Type == gjson.True || f.Get("strict").Type == gjson.True {
			strict = "true"
		}
		desc := cmp.Or(strings.TrimSpace(src.Get("description").Str), strings.TrimSpace(f.Get("description").Str))
		schemaRaw := sanitizeJSONSchemaBytes([]byte(schemaObj.Raw))
		nameRaw := strconv.Quote(name)
		if desc != "" {
			return []byte(`{"type":"json_schema","strict":` + strict + `,"schema":` + string(schemaRaw) + `,"name":` + nameRaw + `,"description":` + strconv.Quote(desc) + `}`)
		}
		return []byte(`{"type":"json_schema","strict":` + strict + `,"schema":` + string(schemaRaw) + `,"name":` + nameRaw + `}`)
	default:
		return nil
	}
}

func sanitizeTextControls(d *jsonedit.Doc, txt, responseFormat gjson.Result, profile ModelProfile, populateDefaults bool) {
	supportsVerbosity := profile.SupportsVerbosity && profile.DefaultVerbosity != ""

	var fmtSource gjson.Result
	if txt.IsObject() && txt.Get("format").Exists() {
		fmtSource = txt.Get("format")
	} else if responseFormat.IsObject() {
		fmtSource = responseFormat
	}
	fmtRaw := buildTextFormatJSON(fmtSource)

	var verb string
	if supportsVerbosity {
		if txt.IsObject() {
			if v := txt.Get("verbosity"); v.Type == gjson.String {
				switch nv := strings.ToLower(strings.TrimSpace(v.Str)); nv {
				case "low", "medium", "high":
					verb = nv
				}
			}
		}
		if verb == "" && populateDefaults {
			verb = profile.DefaultVerbosity
		}
	}

	var encoded []byte
	switch {
	case verb == "" && len(fmtRaw) == 0:
		if txt.Exists() {
			d.Delete("text")
		}
		return
	case verb != "" && len(fmtRaw) == 0:
		encoded = []byte(`{"verbosity":` + strconv.Quote(verb) + `}`)
	case verb == "" && len(fmtRaw) > 0:
		encoded = []byte(`{"format":` + string(fmtRaw) + `}`)
	default:
		encoded = []byte(`{"verbosity":` + strconv.Quote(verb) + `,"format":` + string(fmtRaw) + `}`)
	}

	if txt.Exists() && txt.Type != gjson.Null {
		d.Replace(txt, encoded)
	} else {
		d.Set("text", encoded)
	}
}
