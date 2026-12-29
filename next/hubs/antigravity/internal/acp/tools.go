package acp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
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

	aliases toolAliases
}

// BuildPromptFromGeminiRequest converts a normalized Gemini GenerateContentRequest JSON map into ACP prompt blocks.
func BuildPromptFromGeminiRequest(req map[string]any) PreparedPrompt {
	callingConfig := functionCallingConfig(req)
	mode := functionCallingMode(callingConfig)
	declared := extractClientToolDecls(req)
	aliases := newToolAliases(declared)
	tools := aliases.rename(allowedTools(declared, callingConfig))
	captureTools := len(tools) > 0 && mode != "NONE"

	var sysParts []string
	if sysText := extractSystemInstructionText(req); sysText != "" {
		sysParts = append(sysParts, sysText)
	}
	if captureTools {
		sysParts = append(sysParts, buildToolBridgeInstructions(tools, mode))
	}
	if rule := outputFormatRule(req); rule != "" {
		sysParts = append(sysParts, rule)
	}

	blocks := renderConversationBlocks(req, aliases)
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
		aliases:         aliases,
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

func functionCallingConfig(req map[string]any) map[string]any {
	return objectAt(objectAt(req, "toolConfig", "tool_config"), "functionCallingConfig", "function_calling_config")
}

func functionCallingMode(cfg map[string]any) string {
	mode, _ := cfg["mode"].(string)
	return strings.ToUpper(strings.TrimSpace(mode))
}

// allowedTools applies allowedFunctionNames. A list that names no declared tool is ignored.
func allowedTools(tools []ToolDecl, cfg map[string]any) []ToolDecl {
	names, _ := firstOf(cfg, "allowedFunctionNames", "allowed_function_names").([]any)
	var out []ToolDecl
	for _, t := range tools {
		if slices.Contains(names, any(t.Name)) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return tools
	}
	return out
}

// outputFormatRule asks for the JSON output that generationConfig requires; ACP has no parameter for it.
func outputFormatRule(req map[string]any) string {
	cfg := objectAt(req, "generationConfig", "generation_config")
	mime, _ := firstOf(cfg, "responseMimeType", "response_mime_type").(string)
	schema := firstOf(cfg, "responseSchema", "response_schema", "responseJsonSchema", "response_json_schema")
	if schema == nil && !strings.EqualFold(strings.TrimSpace(mime), "application/json") {
		return ""
	}
	rule := "# Output format\nReply with exactly one valid JSON value and nothing else: no code fences, no comments, no extra text."
	if schema != nil {
		raw, _ := json.Marshal(schema)
		rule += "\nIt must match this JSON Schema:\n" + string(raw)
	}
	return rule
}

func firstOf(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v := m[k]; v != nil {
			return v
		}
	}
	return nil
}

func objectAt(m map[string]any, keys ...string) map[string]any {
	out, _ := firstOf(m, keys...).(map[string]any)
	return out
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
	if must := requiredCall(tools, mode); must != "" {
		sb.WriteString("- In this reply you MUST " + must + " in <tool_calls>.\n")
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

// requiredCall words what function calling mode ANY demands.
func requiredCall(tools []ToolDecl, mode string) string {
	switch {
	case mode != "ANY":
		return ""
	case len(tools) == 1:
		return "call the action \"" + tools[0].Name + "\""
	default:
		return "include at least one action"
	}
}

func buildToolRecencyAnchor(tools []ToolDecl, mode string) string {
	names := make([]string, 0, min(len(tools), 8))
	for i := 0; i < len(tools) && i < 8; i++ {
		names = append(names, tools[i].Name)
	}
	must := ""
	if call := requiredCall(tools, mode); call != "" {
		must = " You MUST " + call + " in a <tool_calls> block in this reply."
	}
	return "\n\n[Format note: To request an external action (" + strings.Join(names, ", ") + "), end your reply with a plain-text <tool_calls>[{\"name\":\"...\",\"arguments\":{...}}]</tool_calls> JSON array." + must + "]"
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
