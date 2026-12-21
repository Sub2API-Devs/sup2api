//! Official `codex-rs` `rust-v0.179.0` tool classification, standalone extension
//! (`web.run` / `image_gen.imagegen`) observation, and built-in control / harness exclusions.

use serde_json::Value;

use super::events::{ObservedImageGenCall, ObservedToolCall, ObservedWebSearchCall, TurnTools};
use super::tool_parsers::{
    extract_call_id, extract_collab_receiver_hints, parse_item_arguments_object,
    parse_observed_image_gen_call, parse_observed_web_search_call, parse_web_run_call,
    web_search_has_query,
};

pub(crate) const MAX_OBSERVED_TOOLS: usize = 32;
pub(crate) const MAX_OBSERVED_WEB_SEARCH_CALLS: usize = 32;
pub(crate) const MAX_OBSERVED_IMAGE_GEN_CALLS: usize = 32;

fn extract_tool_namespace(item: &Value) -> Option<&str> {
    item.get("namespace")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
}

fn push_web_search_observation(
    tools: &mut TurnTools,
    web_search_calls: &mut Vec<ObservedWebSearchCall>,
    web_search_ids: &mut Vec<String>,
    wsc: ObservedWebSearchCall,
    has_query: bool,
) {
    tools.web_search += 1;
    tools.total += 1;
    if has_query {
        tools.web_search_query_present = true;
    }
    if !wsc.id.is_empty() && web_search_ids.len() < MAX_OBSERVED_WEB_SEARCH_CALLS {
        web_search_ids.push(wsc.id.clone());
    }
    if web_search_calls.len() < MAX_OBSERVED_WEB_SEARCH_CALLS {
        web_search_calls.push(wsc);
    }
}

fn push_image_gen_observation(
    tools: &mut TurnTools,
    image_gen_calls: &mut Vec<ObservedImageGenCall>,
    image_generation_ids: &mut Vec<String>,
    ig: ObservedImageGenCall,
) {
    tools.image_generation += 1;
    tools.total += 1;
    if ig.revised_prompt_present {
        tools.image_revised_prompt_present = true;
    }
    if !ig.call_id.is_empty() && image_generation_ids.len() < MAX_OBSERVED_IMAGE_GEN_CALLS {
        image_generation_ids.push(ig.call_id.clone());
    }
    if image_gen_calls.len() < MAX_OBSERVED_IMAGE_GEN_CALLS {
        image_gen_calls.push(ig);
    }
}

fn record_local_shell_call(
    tools: &mut TurnTools,
    observed_tools: &mut Vec<ObservedToolCall>,
    item: &Value,
) {
    tools.shell_command += 1;
    tools.total += 1;
    if observed_tools.len() >= MAX_OBSERVED_TOOLS {
        return;
    }
    let name = item
        .get("name")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("local_shell");
    observed_tools.push(ObservedToolCall {
        kind: "shell".to_string(),
        call_id: extract_call_id(item),
        namespace: extract_tool_namespace(item).map(ToString::to_string),
        name: name.to_string(),
        receiver_thread_count: None,
        target_agent: None,
    });
}

fn record_mcp_tool_call(
    tools: &mut TurnTools,
    observed_tools: &mut Vec<ObservedToolCall>,
    item: &Value,
) {
    tools.mcp_tool += 1;
    tools.total += 1;
    if observed_tools.len() >= MAX_OBSERVED_TOOLS {
        return;
    }
    let raw_name = item
        .get("name")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    let server = item
        .get("server_label")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    let full_name = if !server.is_empty() && !raw_name.is_empty() && !raw_name.starts_with("mcp__")
    {
        format!("mcp__{server}__{raw_name}")
    } else {
        raw_name.to_string()
    };
    observed_tools.push(ObservedToolCall {
        kind: "mcp".to_string(),
        call_id: extract_call_id(item),
        namespace: extract_tool_namespace(item).map(ToString::to_string),
        name: full_name,
        receiver_thread_count: None,
        target_agent: None,
    });
}

fn record_function_or_custom_call(
    tools: &mut TurnTools,
    observed_tools: &mut Vec<ObservedToolCall>,
    web_search_calls: &mut Vec<ObservedWebSearchCall>,
    image_gen_calls: &mut Vec<ObservedImageGenCall>,
    web_search_ids: &mut Vec<String>,
    image_generation_ids: &mut Vec<String>,
    item: &Value,
) {
    let name = item
        .get("name")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    let ns = extract_tool_namespace(item);

    if ns == Some("web") && name == "run" {
        let call_id = extract_call_id(item);
        let args = parse_item_arguments_object(item);
        let (wsc, has_query) = parse_web_run_call(&call_id, args.as_ref());
        push_web_search_observation(tools, web_search_calls, web_search_ids, wsc, has_query);
        return;
    }

    if ns == Some("image_gen") && name == "imagegen" {
        let args = parse_item_arguments_object(item);
        let ig = parse_observed_image_gen_call(item, args.as_ref());
        push_image_gen_observation(tools, image_gen_calls, image_generation_ids, ig);
        return;
    }

    let Some((kind_tag, recorded_name)) = classify_named_tool_call(tools, ns, name) else {
        return;
    };
    if kind_tag == "web_search" || kind_tag == "image_generation" {
        return;
    }
    if observed_tools.len() >= MAX_OBSERVED_TOOLS {
        return;
    }
    let (receiver_thread_count, target_agent) = if kind_tag == "collab" {
        extract_collab_receiver_hints(parse_item_arguments_object(item).as_ref())
    } else {
        (None, None)
    };
    observed_tools.push(ObservedToolCall {
        kind: kind_tag.to_string(),
        call_id: extract_call_id(item),
        namespace: ns.map(ToString::to_string),
        name: recorded_name,
        receiver_thread_count,
        target_agent,
    });
}

pub(crate) fn classify_tool_item(
    tools: &mut TurnTools,
    observed_tools: &mut Vec<ObservedToolCall>,
    web_search_calls: &mut Vec<ObservedWebSearchCall>,
    image_gen_calls: &mut Vec<ObservedImageGenCall>,
    web_search_ids: &mut Vec<String>,
    image_generation_ids: &mut Vec<String>,
    item: &Value,
) {
    let typ = item
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    match typ {
        "web_search_call" => {
            let wsc = parse_observed_web_search_call(item);
            let has_q = web_search_has_query(item);
            push_web_search_observation(tools, web_search_calls, web_search_ids, wsc, has_q);
        }
        "image_generation_call" => {
            let ig = parse_observed_image_gen_call(item, None);
            push_image_gen_observation(tools, image_gen_calls, image_generation_ids, ig);
        }
        "local_shell_call" => record_local_shell_call(tools, observed_tools, item),
        "mcp_tool_call" => record_mcp_tool_call(tools, observed_tools, item),
        "function_call" | "custom_tool_call" => record_function_or_custom_call(
            tools,
            observed_tools,
            web_search_calls,
            image_gen_calls,
            web_search_ids,
            image_generation_ids,
            item,
        ),
        _ => {}
    }
}

fn is_default_tool_namespace(namespace: Option<&str>) -> bool {
    matches!(namespace, None | Some("" | "functions"))
}

fn is_collab_agent_tool_name(name: &str) -> bool {
    matches!(
        name,
        "spawn_agent"
            | "send_input"
            | "resume_agent"
            | "wait_agent"
            | "close_agent"
            | "send_message"
            | "followup_task"
            | "interrupt_agent"
            | "list_agents"
    )
}

fn is_builtin_control_tool(namespace: Option<&str>, name: &str) -> bool {
    if is_default_tool_namespace(namespace) {
        return matches!(
            name,
            "update_plan"
                | "view_image"
                | "request_user_input"
                | "request_user_input_async"
                | "send_message_to_user_async"
                | "send_user_message_async"
                | "curr_time"
                | "sleep"
        );
    }
    matches!(
        (namespace, name),
        (Some("clock"), "curr_time" | "sleep")
            | (
                Some("message_user"),
                "request_user_input"
                    | "request_user_input_async"
                    | "send_message_to_user_async"
                    | "send_user_message_async"
            )
            | (
                Some("notes"),
                "list_files_by_prefix"
                    | "read_file"
                    | "search_contents"
                    | "append_to_file"
                    | "write_file"
            )
            | (
                Some("history"),
                "list_windows" | "list_items" | "read_item" | "search_contents"
            )
            | (Some("goals"), "get_goal" | "create_goal" | "update_goal")
    )
}

fn is_excluded_builtin_harness_tool(namespace: Option<&str>, name: &str) -> bool {
    let is_message_board_tool = matches!(
        name,
        "post"
            | "subscribe"
            | "unsubscribe"
            | "read_board"
            | "list_channels"
            | "create_channel"
            | "upsert_channel"
            | "get_channels"
            | "get_channel_names"
            | "list_threads"
            | "search_posts"
            | "read_thread"
            | "read_post"
            | "subscribed_channels"
            | "append"
    );

    if is_default_tool_namespace(namespace) {
        return is_message_board_tool
            || matches!(
                name,
                "tool_search"
                    | "tool_suggest"
                    | "request_permissions"
                    | "multi_env_copy_file"
                    | "stop_agent"
                    | "list_mcp_resources"
                    | "list_mcp_resource_templates"
                    | "read_mcp_resource"
                    | "environment_info"
                    | "wait_for_environment"
                    | "get_context_remaining"
                    | "new_context"
                    | "list_agent_models"
                    | "request_plugin_install"
                    | "list_available_plugins_to_install"
                    | "test_sync_tool"
            );
    }

    match namespace {
        Some("permissions" | "mcp_utils" | "config") => true,
        Some("skills") => matches!(name, "read" | "list" | "installations"),
        Some("memories") => matches!(name, "add_ad_hoc_note" | "list" | "read" | "search"),
        Some("guardian_board") => matches!(
            name,
            "get_channels"
                | "get_channel_names"
                | "list_threads"
                | "search_posts"
                | "read_thread"
                | "read_post"
                | "subscribed_channels"
                | "subscribe"
                | "unsubscribe"
        ),
        Some("multi_agent_v1" | "agents" | "collaboration") => {
            name == "stop_agent" || is_message_board_tool
        }
        Some("agent_message_board" | "message_board") => is_message_board_tool,
        _ => false,
    }
}

pub(crate) fn classify_named_tool_call(
    tools: &mut TurnTools,
    namespace: Option<&str>,
    name: &str,
) -> Option<(&'static str, String)> {
    if name.is_empty() {
        return None;
    }
    if let Some(ns) = namespace.filter(|ns| ns.starts_with("mcp__")) {
        tools.mcp_tool += 1;
        tools.total += 1;
        let prefix = format!("{ns}__");
        let full_name = if name.starts_with(&prefix) {
            name.to_string()
        } else {
            format!("{ns}__{name}")
        };
        return Some(("mcp", full_name));
    }
    if name.starts_with("mcp__") {
        tools.mcp_tool += 1;
        tools.total += 1;
        return Some(("mcp", name.to_string()));
    }

    if namespace == Some("web") && name == "run" {
        tools.web_search += 1;
        tools.total += 1;
        return Some(("web_search", "web.run".to_string()));
    }
    if namespace == Some("image_gen") && name == "imagegen" {
        tools.image_generation += 1;
        tools.total += 1;
        return Some(("image_generation", "image_gen.imagegen".to_string()));
    }

    if (is_default_tool_namespace(namespace)
        && matches!(
            name,
            "exec_command"
                | "write_stdin"
                | "shell"
                | "shell_command"
                | "local_shell"
                | "container.exec"
        ))
        || (namespace == Some("container") && name == "exec")
    {
        tools.shell_command += 1;
        tools.total += 1;
        let recorded = if namespace == Some("container") && name == "exec" {
            "container.exec".to_string()
        } else {
            name.to_string()
        };
        return Some(("shell", recorded));
    }

    if is_default_tool_namespace(namespace) && name == "apply_patch" {
        tools.file_change += 1;
        tools.total += 1;
        return Some(("patch", name.to_string()));
    }

    if matches!(
        namespace,
        Some("multi_agent_v1" | "agents" | "collaboration")
    ) && (is_collab_agent_tool_name(name) || name == "wait")
    {
        tools.subagent_tool += 1;
        tools.total += 1;
        let reported = if name == "wait" { "wait_agent" } else { name };
        return Some(("collab", reported.to_string()));
    }
    if is_default_tool_namespace(namespace) && is_collab_agent_tool_name(name) {
        tools.subagent_tool += 1;
        tools.total += 1;
        return Some(("collab", name.to_string()));
    }

    if is_builtin_control_tool(namespace, name) {
        tools.total += 1;
        let reported = match namespace {
            Some(ns) if !is_default_tool_namespace(Some(ns)) => format!("{ns}.{name}"),
            _ => name.to_string(),
        };
        return Some(("control", reported));
    }

    if is_excluded_builtin_harness_tool(namespace, name) {
        return None;
    }

    tools.dynamic_tool += 1;
    tools.total += 1;
    Some(("dynamic", name.to_string()))
}
