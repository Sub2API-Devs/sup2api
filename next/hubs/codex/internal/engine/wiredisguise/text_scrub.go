package wiredisguise

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// isOfficialCodexBaseInstructions reports whether text begins with an official
// built-in Codex base prompt template rather than custom instructions.
func isOfficialCodexBaseInstructions(text string) bool {
	trimmed := trimLeadingASCIIWhitespace(text)
	if strings.HasPrefix(trimmed, "You are a coding agent running in the Codex") {
		return true
	}
	rest, ok := strings.CutPrefix(trimmed, "You are Codex")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	c := rest[0]
	isWord := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
	return !isWord
}

func scrubTrack1UserText(text string, nowMs int64) string {
	s := scrubEnvironmentContextBlocks(text, nowMs)
	return stripMediaWrapperPaths(s)
}

func hasRawMediaTagHint(raw string) bool {
	return strings.Contains(raw, "<image") ||
		strings.Contains(raw, `\u003cimage`) ||
		strings.Contains(raw, `\u003Cimage`) ||
		strings.Contains(raw, "<audio") ||
		strings.Contains(raw, `\u003caudio`) ||
		strings.Contains(raw, `\u003Caudio`)
}

func mightNeedTrack1Hygiene(elemSlice []byte) bool {
	raw := string(elemSlice)
	return strings.Contains(raw, "environment_context") ||
		strings.Contains(raw, "The writable root") ||
		hasRawMediaTagHint(raw)
}

// scrubTrack1InputObject performs official Codex Track 1 local-path and OS persona
// hygiene (<environment_context>, media wrapper local path="..." in messages and tool
// output arrays, and writable_roots in <permissions instructions>). Never called on third-party text.
func scrubTrack1InputObject(elemSlice []byte, nowMs int64, runtimeOS string) []byte {
	if !mightNeedTrack1Hygiene(elemSlice) {
		return elemSlice
	}
	item := parseBytesReadOnly(elemSlice)
	if !item.IsObject() {
		return elemSlice
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if isToolOutputItemType(typ) {
		return scrubTrack1ToolOutputMediaPaths(elemSlice, item)
	}
	if typ != "" && typ != "message" {
		return elemSlice
	}
	role := item.Get("role").Str
	isDev := role == "developer" || role == "system"
	if !isDev && role != "user" {
		return elemSlice
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return scrubTrack1StringContent(elemSlice, content, isDev, nowMs, runtimeOS)
	}
	if content.IsArray() {
		return scrubTrack1ArrayContent(elemSlice, content, isDev, nowMs, runtimeOS)
	}
	return elemSlice
}

func scrubTrack1ToolOutputMediaPaths(elemSlice []byte, item gjson.Result) []byte {
	if !hasRawMediaTagHint(string(elemSlice)) {
		return elemSlice
	}
	outSlice := scrubTrack1ToolMediaField(elemSlice, item.Get("output"), "output")
	if outSlice != nil {
		elemSlice = outSlice
		item = parseBytesReadOnly(elemSlice)
	}
	if ciSlice := scrubTrack1ToolMediaField(elemSlice, item.Get("content_items"), "content_items"); ciSlice != nil {
		return ciSlice
	}
	return elemSlice
}

func scrubTrack1ToolMediaField(elemSlice []byte, field gjson.Result, fieldName string) []byte {
	if !field.IsArray() {
		return nil
	}
	parts := field.Array()
	if len(parts) == 0 {
		return nil
	}
	changed := false
	kept := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		editedPart, didChange := scrubTrack1MediaPart(elemSlice, part)
		if didChange {
			changed = true
		}
		kept = append(kept, editedPart)
	}
	if !changed {
		return nil
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get(fieldName), marshalJSONNoEscape(kept))
	})
	if err != nil {
		return nil
	}
	return edited
}

func scrubTrack1MediaPart(elemSlice []byte, part gjson.Result) (json.RawMessage, bool) {
	rawPart := sliceOfResult(elemSlice, part)
	tField := part.Get("text")
	if !part.IsObject() || tField.Type != gjson.String {
		return rawPart, false
	}
	next := stripMediaWrapperPaths(tField.Str)
	if next == tField.Str {
		return rawPart, false
	}
	editedPart, err := jsonedit.Edit(rawPart, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("text"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return rawPart, false
	}
	return editedPart, true
}

func scrubTrack1TextByRole(orig string, isDev bool, nowMs int64, runtimeOS string) string {
	if isDev {
		return scrubForeignPermissionsWritableRoots(orig, runtimeOS)
	}
	return scrubTrack1UserText(orig, nowMs)
}

func scrubTrack1StringContent(elemSlice []byte, content gjson.Result, isDev bool, nowMs int64, runtimeOS string) []byte {
	orig := content.Str
	next := scrubTrack1TextByRole(orig, isDev, nowMs, runtimeOS)
	if next == orig {
		return elemSlice
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return elemSlice
	}
	return edited
}

func scrubTrack1ArrayContent(elemSlice []byte, content gjson.Result, isDev bool, nowMs int64, runtimeOS string) []byte {
	parts := content.Array()
	if len(parts) == 0 {
		return elemSlice
	}
	changed := false
	kept := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		editedPart, didChange := scrubTrack1SinglePart(elemSlice, part, isDev, nowMs, runtimeOS)
		if didChange {
			changed = true
		}
		kept = append(kept, editedPart)
	}
	if !changed {
		return elemSlice
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(kept))
	})
	if err != nil {
		return elemSlice
	}
	return edited
}

func scrubTrack1SinglePart(elemSlice []byte, part gjson.Result, isDev bool, nowMs int64, runtimeOS string) (json.RawMessage, bool) {
	rawPart := sliceOfResult(elemSlice, part)
	tField := part.Get("text")
	if !part.IsObject() || tField.Type != gjson.String {
		return rawPart, false
	}
	orig := tField.Str
	next := scrubTrack1TextByRole(orig, isDev, nowMs, runtimeOS)
	if next == orig {
		return rawPart, false
	}
	editedPart, err := jsonedit.Edit(rawPart, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("text"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return rawPart, false
	}
	return editedPart, true
}
