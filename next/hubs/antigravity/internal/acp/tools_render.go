package acp

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"strings"
)

func renderConversationBlocks(req map[string]any, aliases toolAliases) []PromptBlock {
	rawContents, _ := req["contents"].([]any)
	if len(rawContents) == 0 {
		return nil
	}
	lastModelIdx := -1
	for i, c := range rawContents {
		cm, _ := c.(map[string]any)
		if role, _ := cm["role"].(string); strings.EqualFold(role, "model") || strings.EqualFold(role, "assistant") {
			lastModelIdx = i
		}
	}
	var blocks []PromptBlock
	if lastModelIdx >= 0 {
		blocks = appendTextToBlocks(blocks, "<conversation_history>")
		for i := 0; i <= lastModelIdx; i++ {
			cm, _ := rawContents[i].(map[string]any)
			blocks = appendTurnBlocks(blocks, cm, true, aliases)
		}
		blocks = appendTextToBlocks(blocks, "\n</conversation_history>\n\nThe latest input for this turn:\n")
	}
	for i := lastModelIdx + 1; i < len(rawContents); i++ {
		cm, _ := rawContents[i].(map[string]any)
		blocks = appendTurnBlocks(blocks, cm, false, aliases)
	}
	return blocks
}

func appendTurnBlocks(blocks []PromptBlock, turn map[string]any, labelled bool, aliases toolAliases) []PromptBlock {
	role, _ := turn["role"].(string)
	parts, _ := turn["parts"].([]any)
	if labelled {
		label := "\n\nUser: "
		if strings.EqualFold(role, "model") || strings.EqualFold(role, "assistant") {
			label = "\n\nAssistant: "
		}
		blocks = appendTextToBlocks(blocks, label)
	} else if len(blocks) > 0 {
		blocks = appendTextToBlocks(blocks, "\n\n")
	}
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		blocks = appendPartToBlocks(blocks, pm, aliases)
	}
	return blocks
}

func appendPartToBlocks(blocks []PromptBlock, pm map[string]any, aliases toolAliases) []PromptBlock {
	if thought, _ := pm["thought"].(bool); pm == nil || thought {
		return blocks
	}
	if txt, ok := pm["text"].(string); ok && txt != "" {
		return appendTextToBlocks(blocks, txt)
	}
	if inline := objectAt(pm, "inlineData", "inline_data"); inline != nil {
		return appendInlineData(blocks, inline)
	}
	if fc := objectAt(pm, "functionCall", "function_call"); fc != nil {
		name, _ := fc["name"].(string)
		args, _ := fc["args"].(map[string]any)
		raw, _ := json.Marshal([]map[string]any{{"name": aliases.wire(name), "arguments": args}})
		return appendTextToBlocks(blocks, "\n"+tagOpen+"\n"+string(raw)+"\n"+tagClose)
	}
	if fr := objectAt(pm, "functionResponse", "function_response"); fr != nil {
		return appendFunctionResponse(blocks, fr, aliases)
	}
	return blocks
}

func appendFunctionResponse(blocks []PromptBlock, fr map[string]any, aliases toolAliases) []PromptBlock {
	name, _ := fr["name"].(string)
	raw, _ := json.Marshal(fr["response"])
	blocks = appendTextToBlocks(blocks, "\n<tool_result name=\""+aliases.wire(name)+"\">\n"+string(raw)+"\n</tool_result>")
	parts, _ := fr["parts"].([]any)
	for _, part := range parts {
		pm, _ := part.(map[string]any)
		if inline := objectAt(pm, "inlineData", "inline_data"); inline != nil {
			blocks = appendInlineData(blocks, inline)
		}
	}
	return blocks
}

// appendInlineData adds an image, or the content of a text attachment. InspectUnsupportedACPMedia has already
// refused everything else.
func appendInlineData(blocks []PromptBlock, inline map[string]any) []PromptBlock {
	mime, data := inlineMedia(inline)
	if data == "" {
		return blocks
	}
	if strings.HasPrefix(mime, "image/") {
		return append(blocks, PromptBlock{Type: "image", MimeType: mime, Data: data})
	}
	if raw, err := decodeBase64(data); err == nil && isTextMime(mime) {
		return appendTextToBlocks(blocks, "\n"+strings.ToValidUTF8(string(raw), "\uFFFD")+"\n")
	}
	return blocks
}

func inlineMedia(inline map[string]any) (mime, data string) {
	mime, _ = firstOf(inline, "mimeType", "mime_type").(string)
	data, _ = inline["data"].(string)
	return baseMime(mime), data
}

func baseMime(mime string) string {
	mime, _, _ = strings.Cut(mime, ";")
	return strings.ToLower(strings.TrimSpace(mime))
}

var textMimes = map[string]bool{
	"application/json": true, "application/ld+json": true, "application/x-ndjson": true, "application/xml": true,
	"application/javascript": true, "application/x-javascript": true, "application/ecmascript": true,
	"application/typescript": true, "application/x-typescript": true, "application/yaml": true,
	"application/x-yaml": true, "application/toml": true, "application/x-toml": true, "application/csv": true,
	"application/sql": true, "application/graphql": true, "application/x-sh": true, "application/x-python": true,
	"application/x-httpd-php": true,
}

func isTextMime(mime string) bool {
	return strings.HasPrefix(mime, "text/") || textMimes[mime] || strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml")
}

func decodeBase64(data string) ([]byte, error) {
	data = strings.TrimRight(strings.Join(strings.Fields(data), ""), "=")
	if strings.ContainsAny(data, "-_") {
		return base64.RawURLEncoding.DecodeString(data)
	}
	return base64.RawStdEncoding.DecodeString(data)
}

// InspectUnsupportedACPMedia reports the first attachment in contents or systemInstruction that `agy acp` cannot take: file references,
// and inline data that is neither an image nor decodable text.
func InspectUnsupportedACPMedia(req map[string]any) (unsupportedMime string, hasUnsupported bool) {
	contents, _ := req["contents"].([]any)
	for _, c := range append([]any{req["systemInstruction"], req["system_instruction"]}, contents...) {
		turn, _ := c.(map[string]any)
		parts, _ := turn["parts"].([]any)
		if mime, bad := unsupportedPart(parts); bad {
			return mime, true
		}
	}
	return "", false
}

func unsupportedPart(parts []any) (mime string, bad bool) {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if mime, bad = unsupportedMedia(pm); bad {
			return mime, true
		}
		nested, _ := objectAt(pm, "functionResponse", "function_response")["parts"].([]any)
		if mime, bad = unsupportedPart(nested); bad {
			return mime, true
		}
	}
	return "", false
}

func unsupportedMedia(part map[string]any) (mime string, bad bool) {
	if file := objectAt(part, "fileData", "file_data"); file != nil {
		mime, _ = firstOf(file, "mimeType", "mime_type").(string)
		return cmp.Or(baseMime(mime), "fileData"), true
	}
	inline := objectAt(part, "inlineData", "inline_data")
	if inline == nil {
		return "", false
	}
	mime, data := inlineMedia(inline)
	if strings.HasPrefix(mime, "image/") {
		return "", false
	}
	if _, err := decodeBase64(data); isTextMime(mime) && err == nil {
		return "", false
	}
	return cmp.Or(mime, "application/octet-stream"), true
}
