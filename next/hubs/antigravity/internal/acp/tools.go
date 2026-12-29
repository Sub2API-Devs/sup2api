package acp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const (
	tagOpen  = "<tool_calls>"
	tagClose = "</tool_calls>"
	altOpen  = "<function_calls>"
	altClose = "</function_calls>"
)

// PromptBlock is one ACP session/prompt content item ("text" or "image").
type PromptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

// ToolDecl describes a client-declared function tool bridged over <tool_calls> text markup.
type ToolDecl struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// ToolCall represents one parsed function invocation extracted from <tool_calls>.
type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// PreparedPrompt holds the ACP prompt blocks and tool-bridge state derived from a Gemini request.
type PreparedPrompt struct {
	Blocks          []PromptBlock
	ClientTools     []ToolDecl
	CaptureTools    bool
	ExplicitEffort  string
	EstPromptTokens int
}

// BuildPromptFromGeminiRequest converts a normalized Gemini GenerateContentRequest JSON map into ACP prompt blocks.
func BuildPromptFromGeminiRequest(req map[string]any) PreparedPrompt {
	tools := extractClientToolDecls(req)
	mode := extractFunctionCallingMode(req)
	captureTools := len(tools) > 0 && mode != "NONE"

	var sysParts []string
	if sysText := extractSystemInstructionText(req); sysText != "" {
		sysParts = append(sysParts, sysText)
	}
	if captureTools {
		sysParts = append(sysParts, buildToolBridgeInstructions(tools, mode))
	}

	blocks := renderConversationBlocks(req)
	if len(sysParts) > 0 {
		prefix := "<context_guidelines>\n" + strings.Join(sysParts, "\n\n") + "\n</context_guidelines>\n\n"
		blocks = prependTextToBlocks(blocks, prefix)
	}
	if captureTools {
		blocks = appendTextToBlocks(blocks, buildToolRecencyAnchor(tools, mode))
	}
	if len(blocks) == 0 {
		blocks = []PromptBlock{{Type: "text", Text: "(empty)"}}
	}
	return PreparedPrompt{
		Blocks:          blocks,
		ClientTools:     tools,
		CaptureTools:    captureTools,
		ExplicitEffort:  extractExplicitEffort(req),
		EstPromptTokens: estimateBlocksTokens(blocks),
	}
}

func extractSystemInstructionText(req map[string]any) string {
	sys, _ := req["systemInstruction"].(map[string]any)
	if sys == nil {
		sys, _ = req["system_instruction"].(map[string]any)
	}
	if sys == nil {
		return ""
	}
	parts, _ := sys["parts"].([]any)
	var texts []string
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if txt, _ := pm["text"].(string); strings.TrimSpace(txt) != "" {
			texts = append(texts, strings.TrimSpace(txt))
		}
	}
	return strings.Join(texts, "\n\n")
}

func extractClientToolDecls(req map[string]any) []ToolDecl {
	rawTools, _ := req["tools"].([]any)
	var out []ToolDecl
	for _, rt := range rawTools {
		tm, _ := rt.(map[string]any)
		decls, _ := tm["functionDeclarations"].([]any)
		if len(decls) == 0 {
			decls, _ = tm["function_declarations"].([]any)
		}
		out = appendToolDecls(out, decls)
	}
	return out
}

func appendToolDecls(dst []ToolDecl, decls []any) []ToolDecl {
	for _, d := range decls {
		dm, _ := d.(map[string]any)
		name, _ := dm["name"].(string)
		if strings.TrimSpace(name) == "" {
			continue
		}
		desc, _ := dm["description"].(string)
		params, _ := dm["parameters"].(map[string]any)
		if params == nil {
			params, _ = dm["parametersJsonSchema"].(map[string]any)
		}
		dst = append(dst, ToolDecl{Name: strings.TrimSpace(name), Description: desc, Parameters: params})
	}
	return dst
}

func extractFunctionCallingMode(req map[string]any) string {
	tc, _ := req["toolConfig"].(map[string]any)
	if tc == nil {
		tc, _ = req["tool_config"].(map[string]any)
	}
	fcc, _ := tc["functionCallingConfig"].(map[string]any)
	if fcc == nil {
		fcc, _ = tc["function_calling_config"].(map[string]any)
	}
	mode, _ := fcc["mode"].(string)
	return strings.ToUpper(strings.TrimSpace(mode))
}

func extractExplicitEffort(req map[string]any) string {
	gc, _ := req["generationConfig"].(map[string]any)
	tc, _ := gc["thinkingConfig"].(map[string]any)
	if lv, _ := tc["thinkingLevel"].(string); strings.TrimSpace(lv) != "" {
		return strings.ToLower(strings.TrimSpace(lv))
	}
	if inc, ok := tc["includeThoughts"].(bool); ok && !inc {
		return "low"
	}
	return ""
}

func buildToolBridgeInstructions(tools []ToolDecl, mode string) string {
	var sb strings.Builder
	sb.WriteString("# Available External Actions\n")
	sb.WriteString("To request an external action listed below, append a plain-text JSON array inside a <tool_calls>...</tool_calls> block at the end of your reply:\n")
	sb.WriteString("<tool_calls>\n[{\"name\": \"action_name\", \"arguments\": {\"param\": \"value\"}}]\n</tool_calls>\n")
	sb.WriteString("Guidelines:\n")
	sb.WriteString("- Emit requested calls as plain text inside <tool_calls>...</tool_calls> and never invoke built-in tools.\n")
	sb.WriteString("- Write nothing after </tool_calls> and do not wrap the block in code fences.\n")
	if mode == "ANY" {
		sb.WriteString("- In this reply you MUST include at least one action in <tool_calls>.\n")
	}
	sb.WriteString("\nAction specifications:\n")
	for _, t := range tools {
		specBytes, _ := json.Marshal(map[string]any{
			"description": t.Description,
			"parameters":  t.Parameters,
		})
		sb.WriteString("- \"")
		sb.WriteString(t.Name)
		sb.WriteString("\": ")
		sb.Write(specBytes)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func buildToolRecencyAnchor(tools []ToolDecl, mode string) string {
	names := make([]string, 0, min(len(tools), 8))
	for i := 0; i < len(tools) && i < 8; i++ {
		names = append(names, tools[i].Name)
	}
	must := ""
	if mode == "ANY" {
		must = " You MUST include a <tool_calls> block in this reply."
	}
	return "\n\n[Format note: To request an external action (" + strings.Join(names, ", ") + "), end your reply with a plain-text <tool_calls>[{\"name\":\"...\",\"arguments\":{...}}]</tool_calls> JSON array." + must + "]"
}

func renderConversationBlocks(req map[string]any) []PromptBlock {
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
			blocks = appendTurnBlocks(blocks, cm, true)
		}
		blocks = appendTextToBlocks(blocks, "\n</conversation_history>\n\nThe latest input for this turn:\n")
	}
	for i := lastModelIdx + 1; i < len(rawContents); i++ {
		cm, _ := rawContents[i].(map[string]any)
		blocks = appendTurnBlocks(blocks, cm, false)
	}
	return blocks
}

func appendTurnBlocks(blocks []PromptBlock, turn map[string]any, labelled bool) []PromptBlock {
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
		blocks = appendPartToBlocks(blocks, pm)
	}
	return blocks
}

func appendPartToBlocks(blocks []PromptBlock, pm map[string]any) []PromptBlock {
	if pm == nil {
		return blocks
	}
	if thought, _ := pm["thought"].(bool); thought {
		return blocks
	}
	if txt, ok := pm["text"].(string); ok && txt != "" {
		return appendTextToBlocks(blocks, txt)
	}
	if inline, _ := pm["inlineData"].(map[string]any); inline != nil {
		mime, _ := inline["mimeType"].(string)
		data, _ := inline["data"].(string)
		if strings.HasPrefix(strings.ToLower(mime), "image/") && data != "" {
			return append(blocks, PromptBlock{Type: "image", MimeType: mime, Data: data})
		}
	}
	if fc, _ := pm["functionCall"].(map[string]any); fc != nil {
		name, _ := fc["name"].(string)
		args, _ := fc["args"].(map[string]any)
		raw, _ := json.Marshal([]map[string]any{{"name": name, "arguments": args}})
		return appendTextToBlocks(blocks, "\n"+tagOpen+"\n"+string(raw)+"\n"+tagClose)
	}
	if fr, _ := pm["functionResponse"].(map[string]any); fr != nil {
		name, _ := fr["name"].(string)
		raw, _ := json.Marshal(fr["response"])
		return appendTextToBlocks(blocks, "\n<tool_result name=\""+name+"\">\n"+string(raw)+"\n</tool_result>")
	}
	return blocks
}

func prependTextToBlocks(blocks []PromptBlock, prefix string) []PromptBlock {
	if len(blocks) > 0 && blocks[0].Type == "text" {
		out := append([]PromptBlock(nil), blocks...)
		out[0].Text = prefix + out[0].Text
		return out
	}
	return append([]PromptBlock{{Type: "text", Text: prefix}}, blocks...)
}

func appendTextToBlocks(blocks []PromptBlock, text string) []PromptBlock {
	if text == "" {
		return blocks
	}
	if len(blocks) > 0 && blocks[len(blocks)-1].Type == "text" {
		blocks[len(blocks)-1].Text += text
		return blocks
	}
	return append(blocks, PromptBlock{Type: "text", Text: text})
}

func estimateBlocksTokens(blocks []PromptBlock) int {
	total := 0
	for _, b := range blocks {
		if b.Type == "image" {
			total += 258
			continue
		}
		total += max(1, (len(b.Text)+3)/4)
	}
	return max(2, total)
}

func newToolCallID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "call_" + hex.EncodeToString(b[:])
}
