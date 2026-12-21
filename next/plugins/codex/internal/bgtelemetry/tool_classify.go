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

// ClassifyObservedTool is the single shared classifier used by BOTH turn tool-count
// aggregation and analytics detail builders ([P2-2], [P1-5], & [P2] #4).
func ClassifyObservedTool(kind, namespace, name string) (category, canonicalName string) {
	k := strings.ToLower(strings.TrimSpace(kind))
	ns, bare, full := splitNamespaceAndTool(namespace, name)
	fallbackName := cmp.Or(full, bare, "tool")

	// Fast path ([P2] #4): Rust wire_tap already classified this tool with full namespace context as dynamic.
	if k == "dynamic" {
		return ToolCategoryDynamic, fallbackName
	}

	// 1. MCP tools (`mcp__<server>__<tool>`, `namespace: "mcp__*"`, or explicit kind == "mcp").
	if strings.HasPrefix(ns, "mcp__") {
		if strings.HasPrefix(strings.ToLower(full), ns+"__") {
			return ToolCategoryMCP, fallbackName
		}
		return ToolCategoryMCP, ns + "__" + fallbackName
	}
	if k == "mcp" || strings.HasPrefix(strings.ToLower(full), "mcp__") {
		return ToolCategoryMCP, fallbackName
	}

	// 2. Command execution tools (`exec_command`, `write_stdin`, `unified_exec`, `shell*`, `local_shell`, `container.exec`).
	if isCommandTool(k, ns, bare) {
		switch {
		case bare == "exec_command" || k == "exec_command":
			return ToolCategoryCommand, "exec_command"
		case bare == "write_stdin" || k == "write_stdin":
			return ToolCategoryCommand, "write_stdin"
		case bare == "unified_exec" || k == "unified_exec":
			return ToolCategoryCommand, "unified_exec"
		default:
			return ToolCategoryCommand, "shell"
		}
	}

	// 3. File change tools (`apply_patch`, `patch`, `file_change`).
	if k == "patch" || k == "file_change" || k == "apply_patch" || (ns == "" && (bare == "apply_patch" || bare == "patch" || bare == "file_change")) {
		return ToolCategoryFileChange, "apply_patch"
	}

	// 4. Web search (`web.run`, `web_search`).
	if k == "web_search" || (ns == "" && bare == "web_search") || (ns == "web" && bare == "run") {
		return ToolCategoryWebSearch, "web_search"
	}

	// 5. Image generation (`image_gen.imagegen`, `image_generation`).
	if k == "image_generation" || (ns == "" && bare == "image_generation") || (ns == "image_gen" && (bare == "imagegen" || bare == "generate_image")) {
		return ToolCategoryImageGen, "image_generation"
	}

	// 6. Official 9 CollabAgentTool names (NO "stop_agent").
	if (ns == "" || collabNamespaces[ns]) && exactCollabAgentTools[bare] {
		return ToolCategoryCollab, bare
	}
	if bare == "wait" && (k == "collab" || k == "subagent" || collabNamespaces[ns]) {
		return ToolCategoryCollab, "wait_agent"
	}
	if (k == "collab" || k == "subagent") && !isBuiltinHarnessTool(ns, bare) {
		return ToolCategoryCollab, cmp.Or(bare, "spawn_agent")
	}

	// 7. Built-in control tools.
	if k == "control" || isControlToolName(ns, bare) {
		if ns != "" && !strings.HasPrefix(strings.ToLower(fallbackName), ns+".") {
			return ToolCategoryControl, ns + "." + bare
		}
		return ToolCategoryControl, fallbackName
	}

	// 8. Built-in non-control harness tools (excluded from dynamic!).
	if k == "builtin_harness" || isBuiltinHarnessTool(ns, bare) {
		return ToolCategoryBuiltinHarness, fallbackName
	}

	// 9. User / plugin dynamic tools.
	return ToolCategoryDynamic, fallbackName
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
