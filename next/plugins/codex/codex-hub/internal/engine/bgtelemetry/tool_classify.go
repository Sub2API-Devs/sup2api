package bgtelemetry

import (
	"cmp"
	"strings"
)

const (
	ToolCategoryMCP            = "mcp"
	ToolCategoryCommand        = "command"
	ToolCategoryFileChange     = "file_change"
	ToolCategoryWebSearch      = "web_search"
	ToolCategoryImageGen       = "image_generation"
	ToolCategoryCollab         = "collab"
	ToolCategoryControl        = "control"
	ToolCategoryBuiltinHarness = "builtin_harness"
	ToolCategoryDynamic        = "dynamic"
)

// exactCollabAgentTools is the exact 9-variant CollabAgentTool enum in
// codex-rs/protocol/src/items.rs:272-284 (strictly excluding "stop_agent", [P1-5] & [P2-2]).
var exactCollabAgentTools = map[string]bool{
	"spawn_agent":     true,
	"send_input":      true,
	"resume_agent":    true,
	"wait_agent":      true,
	"close_agent":     true,
	"send_message":    true,
	"followup_task":   true,
	"interrupt_agent": true,
	"list_agents":     true,
}

var collabNamespaces = map[string]bool{
	"multi_agent_v1": true,
	"agents":         true,
	"collaboration":  true,
}

// defaultControlToolNames matches default-namespace control tools in
// next/codex-cli/src/wire_tap/tool_classify.rs:239-251.
var defaultControlToolNames = map[string]bool{
	"update_plan":                true,
	"view_image":                 true,
	"request_user_input":         true,
	"request_user_input_async":   true,
	"send_message_to_user_async": true,
	"send_user_message_async":    true,
	"curr_time":                  true,
	"sleep":                      true,
}

// namespacedControlTools matches exact (namespace, tool_name) control pairs in
// next/codex-cli/src/wire_tap/tool_classify.rs:252-275 ([P2] #4).
var namespacedControlTools = map[string]map[string]bool{
	"clock": {
		"curr_time": true,
		"sleep":     true,
	},
	"message_user": {
		"request_user_input":         true,
		"request_user_input_async":   true,
		"send_message_to_user_async": true,
		"send_user_message_async":    true,
	},
	"notes": {
		"list_files_by_prefix": true,
		"read_file":            true,
		"search_contents":      true,
		"append_to_file":       true,
		"write_file":           true,
	},
	"history": {
		"list_windows":    true,
		"list_items":      true,
		"read_item":       true,
		"search_contents": true,
	},
	"goals": {
		"get_goal":    true,
		"create_goal": true,
		"update_goal": true,
	},
}

// messageBoardToolNames matches exact MessageBoardTool wire names in
// next/codex-cli/src/wire_tap/tool_classify.rs:279-296.
var messageBoardToolNames = map[string]bool{
	"post":                true,
	"subscribe":           true,
	"unsubscribe":         true,
	"read_board":          true,
	"list_channels":       true,
	"create_channel":      true,
	"upsert_channel":      true,
	"get_channels":        true,
	"get_channel_names":   true,
	"list_threads":        true,
	"search_posts":        true,
	"read_thread":         true,
	"read_post":           true,
	"subscribed_channels": true,
	"append":              true,
}

// defaultBuiltinHarnessTools matches default-namespace excluded built-in harness tools in
// next/codex-cli/src/wire_tap/tool_classify.rs:298-319.
var defaultBuiltinHarnessTools = map[string]bool{
	"tool_search":                       true,
	"tool_suggest":                      true,
	"request_permissions":               true,
	"multi_env_copy_file":               true,
	"stop_agent":                        true,
	"list_mcp_resources":                true,
	"list_mcp_resource_templates":       true,
	"read_mcp_resource":                 true,
	"environment_info":                  true,
	"wait_for_environment":              true,
	"get_context_remaining":             true,
	"new_context":                       true,
	"list_agent_models":                 true,
	"request_plugin_install":            true,
	"list_available_plugins_to_install": true,
	"test_sync_tool":                    true,
}

// namespacedBuiltinHarnessTools matches exact (namespace, tool_name) built-in harness pairs in
// next/codex-cli/src/wire_tap/tool_classify.rs:321-342 ([P2] #4).
var namespacedBuiltinHarnessTools = map[string]map[string]bool{
	"skills": {
		"read":          true,
		"list":          true,
		"installations": true,
	},
	"memories": {
		"add_ad_hoc_note": true,
		"list":            true,
		"read":            true,
		"search":          true,
	},
	"guardian_board": {
		"get_channels":        true,
		"get_channel_names":   true,
		"list_threads":        true,
		"search_posts":        true,
		"read_thread":         true,
		"read_post":           true,
		"subscribed_channels": true,
		"subscribe":           true,
		"unsubscribe":         true,
	},
}

// IsOfficialCollabToolName reports whether name is one of the 9 official CollabAgentTool names.
func IsOfficialCollabToolName(name string) bool {
	return exactCollabAgentTools[strings.ToLower(strings.TrimSpace(name))]
}

func splitNamespaceAndTool(namespace, name string) (nsLower, bareLower, fullTrimmed string) {
	ns := strings.ToLower(strings.TrimSpace(namespace))
	if ns == "functions" {
		ns = ""
	}
	fullTrimmed = strings.TrimSpace(name)
	lower := strings.ToLower(fullTrimmed)
	if ns == "" {
		if dot := strings.IndexByte(lower, '.'); dot > 0 && dot < len(lower)-1 && !strings.HasPrefix(lower, "mcp__") {
			lhs, rhs := lower[:dot], lower[dot+1:]
			if lhs == "functions" {
				return "", rhs, fullTrimmed
			}
			return lhs, rhs, fullTrimmed
		}
		return "", lower, fullTrimmed
	}
	if after, ok := strings.CutPrefix(lower, ns+"."); ok && after != "" {
		return ns, after, fullTrimmed
	}
	return ns, lower, fullTrimmed
}

var (
	commandCanonicalByKey = map[string]string{
		"exec_command": "exec_command",
		"write_stdin":  "write_stdin",
		"unified_exec": "unified_exec",
	}
	fileChangeKeys = map[string]bool{
		"apply_patch": true,
		"patch":       true,
		"file_change": true,
	}
	imageGenNamespaceTools = map[string]bool{
		"imagegen":       true,
		"generate_image": true,
	}
)

// ClassifyObservedTool is the single shared classifier used by BOTH turn tool-count
// aggregation and analytics detail builders ([P2-2], [P1-5], & [P2] #4).
func ClassifyObservedTool(kind, namespace, name string) (category, canonicalName string) {
	k := strings.ToLower(strings.TrimSpace(kind))
	ns, bare, full := splitNamespaceAndTool(namespace, name)
	fallbackName := cmp.Or(full, bare, "tool")
	if k == "dynamic" {
		return ToolCategoryDynamic, fallbackName
	}
	if mcpName, ok := classifyMCPToolName(k, ns, full, fallbackName); ok {
		return ToolCategoryMCP, mcpName
	}
	if isCommandTool(k, ns, bare) {
		return ToolCategoryCommand, cmp.Or(commandCanonicalByKey[bare], commandCanonicalByKey[k], "shell")
	}
	if cat, canon, ok := classifyStaticDomainTool(k, ns, bare); ok {
		return cat, canon
	}
	if collabName, ok := classifyCollabToolName(k, ns, bare); ok {
		return ToolCategoryCollab, collabName
	}
	if k == "control" || isControlToolName(ns, bare) {
		return ToolCategoryControl, formatControlCanonicalName(ns, bare, fallbackName)
	}
	if k == "builtin_harness" || isBuiltinHarnessTool(ns, bare) {
		return ToolCategoryBuiltinHarness, fallbackName
	}
	return ToolCategoryDynamic, fallbackName
}

func classifyMCPToolName(k, ns, full, fallbackName string) (string, bool) {
	lowerFull := strings.ToLower(full)
	if strings.HasPrefix(ns, "mcp__") {
		if strings.HasPrefix(lowerFull, ns+"__") {
			return fallbackName, true
		}
		return ns + "__" + fallbackName, true
	}
	if k == "mcp" || strings.HasPrefix(lowerFull, "mcp__") {
		return fallbackName, true
	}
	return "", false
}

func classifyStaticDomainTool(k, ns, bare string) (string, string, bool) {
	switch {
	case fileChangeKeys[k] || (ns == "" && fileChangeKeys[bare]):
		return ToolCategoryFileChange, "apply_patch", true
	case k == "web_search" || (ns == "" && bare == "web_search") || (ns == "web" && bare == "run"):
		return ToolCategoryWebSearch, "web_search", true
	case k == "image_generation" || (ns == "" && bare == "image_generation") || (ns == "image_gen" && imageGenNamespaceTools[bare]):
		return ToolCategoryImageGen, "image_generation", true
	default:
		return "", "", false
	}
}

func classifyCollabToolName(k, ns, bare string) (string, bool) {
	isCollabKind := k == "collab" || k == "subagent"
	inCollabNS := collabNamespaces[ns]
	switch {
	case (ns == "" || inCollabNS) && exactCollabAgentTools[bare]:
		return bare, true
	case bare == "wait" && (isCollabKind || inCollabNS):
		return "wait_agent", true
	case isCollabKind && !isBuiltinHarnessTool(ns, bare):
		return cmp.Or(bare, "spawn_agent"), true
	default:
		return "", false
	}
}

func formatControlCanonicalName(ns, bare, fallbackName string) string {
	if ns != "" && !strings.HasPrefix(strings.ToLower(fallbackName), ns+".") {
		return ns + "." + bare
	}
	return fallbackName
}

func isCommandTool(kindLower, nsLower, bareLower string) bool {
	switch kindLower {
	case "shell", "command", "local_shell", "exec_command", "write_stdin", "unified_exec":
		return true
	}
	if nsLower == "container" && bareLower == "exec" {
		return true
	}
	if nsLower != "" {
		return false
	}
	switch bareLower {
	case "unified_exec", "exec_command", "write_stdin", "local_shell", "shell", "shell_command":
		return true
	}
	return strings.HasPrefix(bareLower, "shell_")
}

func isControlToolName(nsLower, bareLower string) bool {
	if nsLower == "" {
		return defaultControlToolNames[bareLower]
	}
	return namespacedControlTools[nsLower][bareLower]
}

func isBuiltinHarnessTool(nsLower, bareLower string) bool {
	if nsLower == "" {
		return messageBoardToolNames[bareLower] || defaultBuiltinHarnessTools[bareLower]
	}
	switch nsLower {
	case "permissions", "mcp_utils", "config":
		return true
	case "multi_agent_v1", "agents", "collaboration":
		return bareLower == "stop_agent" || messageBoardToolNames[bareLower]
	case "agent_message_board", "message_board":
		return messageBoardToolNames[bareLower]
	default:
		return namespacedBuiltinHarnessTools[nsLower][bareLower]
	}
}

func eqASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func resolveMCPServerName(serverName, toolName string) string {
	if srv := strings.TrimSpace(serverName); srv != "" {
		return srv
	}
	t := strings.TrimSpace(toolName)
	if len(t) > 5 && eqASCIIFold(t[:5], "mcp__") {
		if srv, tl, ok := strings.Cut(t[5:], "__"); ok && srv != "" && tl != "" {
			return srv
		}
	}
	return ""
}

// IsFirstPartyCodexMCPServer reports whether serverName or an `mcp__<srv>__<tool>`
// toolName belongs to an official built-in Codex MCP server ("codex_tui" or "codex_apps").
func IsFirstPartyCodexMCPServer(serverName, toolName string) bool {
	srv := resolveMCPServerName(serverName, toolName)
	return eqASCIIFold(srv, "codex_tui") || eqASCIIFold(srv, "codex_apps")
}

// IsReportableAnalyticsTool reports whether a classified tool may emit detail events
// to analytics-events/events without leaking third-party tools or private MCP servers.
func IsReportableAnalyticsTool(cat, serverName, toolName string) bool {
	switch cat {
	case ToolCategoryCommand, ToolCategoryFileChange, ToolCategoryCollab,
		ToolCategoryControl, ToolCategoryWebSearch, ToolCategoryImageGen:
		return true
	case ToolCategoryMCP:
		return IsFirstPartyCodexMCPServer(serverName, toolName)
	default:
		return false
	}
}
