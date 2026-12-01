package codex

import (
	"bytes"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	// Verbatim lead identity sentences from official `codex-rs/models-manager/models.json`
	// base instructions, free of CLI-specific tool names (`apply_patch`, `update_plan`)
	// and prose-only formatting restrictions.
	codexIdentityGPT6    = "You are Codex, an agent based on GPT-6. You and the user share one workspace, and your job is to collaborate with them until their intended goal is completely handled."
	codexIdentityGPT5    = "You are Codex, a coding agent based on GPT-5. You and the user share one workspace, and your job is to collaborate with them until their goal is genuinely handled."
	codexIdentityCodexCL = "You are Codex, based on GPT-5. You are running as a coding agent in the Codex CLI on a user's computer."

	envContextMarker        = "<environment_context>"
	permissionsMarker       = "<permissions instructions>"
	maxPromptScanItemSample = 16 * 1024
)

// officialClientUAPrefixes lists the first-party Codex client User-Agent prefixes
// (`codex-rs` `is_first_party_originator` / `is_first_party_chat_originator`, TUI,
// VS Code / Copilot extension, exec, and TypeScript SDK).
var officialClientUAPrefixes = []string{
	"codex_cli_rs/",
	"codex-tui/",
	"codex_vscode/",
	"codex_vscode_copilot/",
	"codex_app/",
	"codex_chatgpt_desktop/",
	"codex_atlas/",
	"codex_exec/",
	"codex_sdk_ts/",
}

// officialClientOriginators is the exact set of lowercase official Codex `originator` values.
var officialClientOriginators = map[string]bool{
	"codex_cli_rs":          true,
	"codex-tui":             true,
	"codex_vscode":          true,
	"codex_vscode_copilot":  true,
	"codex_app":             true,
	"codex_chatgpt_desktop": true,
	"codex_atlas":           true,
	"codex_exec":            true,
	"codex_sdk_ts":          true,
}

// officialClientFamilyPrefix matches `Codex ` family clients (e.g. `Codex Desktop`),
// keeping the trailing space so bare `"codex"` substrings do not match arbitrarily.
const officialClientFamilyPrefix = "codex "

type syntheticContext struct {
	devItem     []byte
	envUserItem []byte
}

func codexIdentityForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(m, '/'); slash >= 0 {
		m = strings.TrimSpace(m[slash+1:])
	}
	switch {
	case m == "" || strings.HasPrefix(m, "gpt-6"):
		return codexIdentityGPT6
	case strings.Contains(m, "codex"):
		return codexIdentityCodexCL
	default:
		return codexIdentityGPT5
	}
}

func formatEnvironmentContextUTC(nowMs int64) string {
	tsMs := nowMs
	if tsMs < minPlausibleUUIDv7Ms {
		tsMs = fallbackEpoch2026Ms
	}
	dateUTC := time.UnixMilli(tsMs).UTC().Format("2006-01-02")
	return "<environment_context>\n  <current_date>" + dateUTC + "</current_date>\n  <timezone>UTC</timezone>\n</environment_context>"
}

// buildSyntheticContext returns the official `You are Codex...` developer item
// and `<environment_context>` user item to inject for non-Codex API clients.
// If the request already comes from an official Codex client, targets an image
// generation endpoint, or carries no injectable turn input, both fields are nil.
func buildSyntheticContext(
	root gjson.Result,
	inboundHeaders map[string]string,
	clientProtocol string,
	model string,
	ids turnIdentity,
	nowMs int64,
) syntheticContext {
	if clientProtocol == ProtocolImages || clientProtocol == ProtocolImagesEdit {
		return syntheticContext{}
	}
	if isCodexClientRequest(inboundHeaders, root) {
		return syntheticContext{}
	}
	if isImageGenerationToolRequest(root) || !hasInjectableTurnInput(root.Get("input")) {
		return syntheticContext{}
	}

	hasIdentity, hasEnvCtx := detectExistingCodexBlocks(root)
	var out syntheticContext
	if !hasIdentity {
		identText := codexIdentityForModel(model)
		msgID := "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(identText))
		out.devItem = roleMessageItemWithID("developer", identText, msgID)
	}
	if !hasEnvCtx {
		envText := formatEnvironmentContextUTC(nowMs)
		envTsMs := threadBaseTimestampMs(ids.ThreadID, ids.TurnTimestampMs)
		envID := "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "env_ctx:"+ids.ThreadID+":"+envText, envTsMs, nowMs)
		out.envUserItem = roleMessageItemWithID("user", envText, envID)
	}
	return out
}

func threadBaseTimestampMs(threadID string, fallbackTsMs int64) int64 {
	if parsed, ver, ok := parseUUIDBytes(threadID); ok && ver == 7 {
		if ts := extractUUIDv7TimestampMs(parsed); ts >= minPlausibleUUIDv7Ms {
			return ts + 1
		}
	}
	return fallbackTsMs
}

// isCodexClientRequest reports whether inbound headers or `ResponsesApiRequest`
// wire metadata identify an official Codex client (`codex-rs` CLI, TUI, Desktop,
// VS Code / Cursor extension, exec, or SDK). Only non-account-bound headers and
// validated wire shapes are checked so failover across accounts stays identical.
func isCodexClientRequest(inboundHeaders map[string]string, root gjson.Result) bool {
	if isOfficialCodexOriginator(inboundHeader(inboundHeaders, "originator")) ||
		isOfficialCodexUserAgent(inboundHeader(inboundHeaders, "user-agent")) {
		return true
	}
	if root.Get("client_metadata").IsObject() {
		return true
	}
	if tm := inboundHeader(inboundHeaders, "x-codex-turn-metadata"); tm != "" && gjson.Valid(tm) && gjson.Parse(tm).IsObject() {
		return true
	}
	if win := inboundHeader(inboundHeaders, "x-codex-window-id"); win != "" {
		if _, ok := parseClientWindowSuffix(win); ok {
			return true
		}
	}
	if strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), "true") {
		return true
	}
	if pt := inboundHeader(inboundHeaders, "x-codex-parent-thread-id"); pt != "" {
		if _, _, ok := parseUUIDBytes(pt); ok {
			return true
		}
	}
	return false
}

func isOfficialCodexOriginator(originator string) bool {
	v := strings.ToLower(strings.TrimSpace(originator))
	if v == "" {
		return false
	}
	if officialClientOriginators[v] {
		return true
	}
	return strings.HasPrefix(v, officialClientFamilyPrefix)
}

func isOfficialCodexUserAgent(userAgent string) bool {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return false
	}
	for _, prefix := range officialClientUAPrefixes {
		if strings.HasPrefix(ua, prefix) || strings.Contains(ua, prefix) {
			return true
		}
	}
	if strings.HasPrefix(ua, officialClientFamilyPrefix) {
		return true
	}
	if trailer := codexUATrailerName(ua); trailer != "" {
		return isOfficialCodexOriginator(trailer)
	}
	return false
}

// codexUATrailerName extracts `name` from a trailing `(name; version)` group
// written by `codex-rs` when `CODEX_INTERNAL_ORIGINATOR_OVERRIDE` replaces the
// leading product token.
func codexUATrailerName(ua string) string {
	last := strings.LastIndexByte(ua, '(')
	if last < 0 {
		return ""
	}
	rest := ua[last+1:]
	closeIdx := strings.IndexByte(rest, ')')
	if closeIdx < 0 {
		return ""
	}
	inner := strings.TrimSpace(rest[:closeIdx])
	if semi := strings.IndexByte(inner, ';'); semi >= 0 {
		inner = strings.TrimSpace(inner[:semi])
	}
	return inner
}

func isImageGenerationToolRequest(root gjson.Result) bool {
	if root.Get("tool_choice.type").Str == "image_generation" {
		return true
	}
	return false
}

func hasInjectableTurnInput(input gjson.Result) bool {
	switch {
	case !input.Exists() || input.Type == gjson.Null:
		return false
	case input.Type == gjson.String:
		return strings.TrimSpace(input.Str) != ""
	case input.IsObject():
		return input.Get("type").Str != "compaction_trigger"
	case input.IsArray():
		injectable := false
		input.ForEach(func(_, item gjson.Result) bool {
			if !item.IsObject() || item.Get("type").Str != "compaction_trigger" {
				injectable = true
				return false
			}
			return true
		})
		return injectable
	default:
		return false
	}
}

func detectExistingCodexBlocks(root gjson.Result) (hasIdentity, hasEnvCtx bool) {
	checkIdentity := func(s string) {
		if hasIdentity || s == "" {
			return
		}
		if len(s) > maxPromptScanItemSample {
			s = s[:maxPromptScanItemSample]
		}
		lower := strings.ToLower(s)
		if strings.Contains(lower, "you are codex") ||
			strings.Contains(lower, "running in the codex cli") ||
			strings.Contains(lower, permissionsMarker) {
			hasIdentity = true
		}
	}
	checkEnv := func(s string) {
		if hasEnvCtx || s == "" {
			return
		}
		if len(s) > maxPromptScanItemSample {
			s = s[:maxPromptScanItemSample]
		}
		if strings.Contains(s, envContextMarker) {
			hasEnvCtx = true
		}
	}

	if instr := root.Get("instructions"); instr.Type == gjson.String {
		checkIdentity(instr.Str)
		checkEnv(instr.Str)
	}

	inspectItem := func(item gjson.Result) {
		if !item.IsObject() {
			return
		}
		typ := item.Get("type").Str
		if typ != "" && typ != "message" {
			return
		}
		role := item.Get("role").Str
		raw := item.Raw
		if len(raw) > maxPromptScanItemSample {
			raw = raw[:maxPromptScanItemSample]
		}
		switch role {
		case "developer", "system":
			if bytes.Contains([]byte(raw), []byte(envContextMarker)) {
				hasEnvCtx = true
			}
			checkIdentity(sampleMessageText(item.Get("content")))
		case "user":
			if bytes.Contains([]byte(raw), []byte(envContextMarker)) {
				hasEnvCtx = true
			}
		}
	}

	in := root.Get("input")
	switch {
	case in.Type == gjson.String:
		checkEnv(in.Str)
	case in.IsObject():
		inspectItem(in)
	case in.IsArray():
		in.ForEach(func(_, item gjson.Result) bool {
			inspectItem(item)
			return !hasIdentity || !hasEnvCtx
		})
	}
	return hasIdentity, hasEnvCtx
}

func sampleMessageText(content gjson.Result) string {
	if content.Type == gjson.String {
		if len(content.Str) > maxPromptScanItemSample {
			return content.Str[:maxPromptScanItemSample]
		}
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if t := part.Get("text"); t.Type == gjson.String {
			rem := maxPromptScanItemSample - sb.Len()
			if rem <= 0 {
				return false
			}
			if len(t.Str) > rem {
				sb.WriteString(t.Str[:rem])
				return false
			}
			sb.WriteString(t.Str)
		}
		return true
	})
	return sb.String()
}
