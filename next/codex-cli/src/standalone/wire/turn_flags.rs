//! Turn source, sandbox mode, history initialization, and boolean feature flags
//! for `x-codex-turn-metadata`.

use serde_json::{Map, Value};

use super::non_empty_trimmed;

fn model_requires_node_repl_auto_review(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    m.starts_with("gpt-6.3-astra")
        || m.starts_with("gpt-6.2-")
        || m.starts_with("gpt-6.1-")
        || m == "gpt-6-astra"
        || m == "gpt-6-sol"
}

fn normalize_sandbox_mode(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(m @ ("read-only" | "workspace-write" | "danger-full-access" | "external-sandbox")) => {
            Some(m.to_string())
        }
        _ => None,
    }
}

fn normalize_history_initialization(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(
            h
            @ ("new" | "cleared" | "cold_resume" | "warm_fork" | "cold_fork" | "supplied_history"),
        ) => Some(h.to_string()),
        Some("resumed") => Some("cold_resume".to_string()),
        Some("forked") => Some("warm_fork".to_string()),
        _ => None,
    }
}

fn normalize_workspace_kind(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(w @ ("projectless" | "project")) => Some(w.to_string()),
        _ => None,
    }
}

fn is_valid_root_agent_path(s: &str) -> bool {
    if s == "/root" {
        return true;
    }
    let Some(rest) = s.strip_prefix("/root/") else {
        return false;
    };
    if rest.is_empty() || rest.ends_with('/') {
        return false;
    }
    rest.split('/').all(|seg| {
        !seg.is_empty()
            && seg != "."
            && seg != ".."
            && seg != "root"
            && seg
                .bytes()
                .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'-')
    })
}

fn apply_memory_turn_source(map: &mut Map<String, Value>) {
    let mode =
        normalize_sandbox_mode(map.get("sandbox_mode")).unwrap_or_else(|| "read-only".to_string());
    map.insert("sandbox_mode".to_string(), Value::String(mode));
    if map.contains_key("history_initialization") {
        let hi = normalize_history_initialization(map.get("history_initialization"))
            .unwrap_or_else(|| "new".to_string());
        map.insert("history_initialization".to_string(), Value::String(hi));
    }
    map.insert(
        "thread_source".to_string(),
        Value::String("memory_consolidation".to_string()),
    );
    map.insert(
        "turn_trigger".to_string(),
        Value::String("memory_consolidation".to_string()),
    );
    map.remove("workspace_kind");
}

fn apply_active_turn_or_prewarm_source(
    map: &mut Map<String, Value>,
    default_sandbox_mode: &str,
    subagent: Option<&str>,
    is_prewarm: bool,
    is_guardian: bool,
    is_subagent_turn: bool,
) {
    let mode = match map.get("sandbox_mode") {
        None => default_sandbox_mode.to_string(),
        Some(Value::String(s)) if s.trim().is_empty() => default_sandbox_mode.to_string(),
        other => normalize_sandbox_mode(other).unwrap_or_else(|| "workspace-write".to_string()),
    };
    map.insert("sandbox_mode".to_string(), Value::String(mode));
    let hi = normalize_history_initialization(map.get("history_initialization"))
        .unwrap_or_else(|| "new".to_string());
    map.insert("history_initialization".to_string(), Value::String(hi));

    if is_guardian {
        map.insert(
            "thread_source".to_string(),
            Value::String("guardian_review".to_string()),
        );
        map.remove("turn_trigger");
        map.remove("workspace_kind");
        return;
    }

    let existing_ts = non_empty_trimmed(map.get("thread_source")).unwrap_or_default();
    let ts = if is_subagent_turn
        && (existing_ts.is_empty() || existing_ts.eq_ignore_ascii_case("user"))
    {
        "subagent".to_string()
    } else if existing_ts.is_empty() {
        "user".to_string()
    } else {
        existing_ts
    };
    map.insert("thread_source".to_string(), Value::String(ts.clone()));

    if is_prewarm {
        map.remove("turn_trigger");
        map.remove("workspace_kind");
        return;
    }

    if non_empty_trimmed(map.get("turn_trigger")).is_none() {
        if subagent == Some("memory_consolidation") {
            map.insert(
                "turn_trigger".to_string(),
                Value::String("memory_consolidation".to_string()),
            );
        } else if ts == "user" || ts == "subagent" {
            map.insert(
                "turn_trigger".to_string(),
                Value::String("user".to_string()),
            );
        } else {
            map.remove("turn_trigger");
        }
    }

    if is_subagent_turn || ts != "user" {
        map.remove("workspace_kind");
    } else if map.contains_key("workspace_kind") {
        let wk = normalize_workspace_kind(map.get("workspace_kind"))
            .unwrap_or_else(|| "projectless".to_string());
        map.insert("workspace_kind".to_string(), Value::String(wk));
    } else if map.get("turn_trigger").and_then(Value::as_str) == Some("user") {
        map.insert(
            "workspace_kind".to_string(),
            Value::String("projectless".to_string()),
        );
    }
}

fn apply_other_request_kind_source(
    map: &mut Map<String, Value>,
    is_guardian: bool,
    is_subagent_turn: bool,
) {
    if map.contains_key("sandbox_mode") {
        let sm = normalize_sandbox_mode(map.get("sandbox_mode"))
            .unwrap_or_else(|| "workspace-write".to_string());
        map.insert("sandbox_mode".to_string(), Value::String(sm));
    }
    if map.contains_key("history_initialization") {
        let hi = normalize_history_initialization(map.get("history_initialization"))
            .unwrap_or_else(|| "new".to_string());
        map.insert("history_initialization".to_string(), Value::String(hi));
    }
    if is_guardian {
        map.insert(
            "thread_source".to_string(),
            Value::String("guardian_review".to_string()),
        );
        map.remove("turn_trigger");
        map.remove("workspace_kind");
    } else if is_subagent_turn {
        map.remove("workspace_kind");
    } else if map.contains_key("workspace_kind") {
        let wk = normalize_workspace_kind(map.get("workspace_kind"))
            .unwrap_or_else(|| "projectless".to_string());
        map.insert("workspace_kind".to_string(), Value::String(wk));
    }
}

#[allow(clippy::too_many_arguments)]
fn apply_turn_feature_flags_and_model(
    map: &mut Map<String, Value>,
    req_kind: &str,
    default_sandbox_mode: &str,
    is_memory: bool,
    is_turn_or_prewarm: bool,
    is_guardian: bool,
    is_subagent_turn: bool,
    model: &str,
    reasoning_effort: &str,
    responses_lite: bool,
) {
    let ensure_analytics = is_turn_or_prewarm || map.contains_key("analytics_enabled");
    if ensure_analytics && !map.get("analytics_enabled").is_some_and(Value::is_boolean) {
        map.insert("analytics_enabled".to_string(), Value::Bool(true));
    }

    if is_memory {
        map.remove("agent_name");
    } else {
        let valid_agent = map
            .get("agent_name")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| is_valid_root_agent_path(s))
            .map(ToString::to_string);
        map.insert(
            "agent_name".to_string(),
            Value::String(valid_agent.unwrap_or_else(|| "/root".to_string())),
        );
    }

    let eff_sandbox_mode = map
        .get("sandbox_mode")
        .and_then(Value::as_str)
        .unwrap_or(default_sandbox_mode);
    let default_auto_review =
        !is_memory && !is_guardian && !is_subagent_turn && eff_sandbox_mode == "workspace-write";
    let repl_req = model_requires_node_repl_auto_review(model);
    for (key, def_bool, require_non_mem) in [
        ("auto_review_enabled", default_auto_review, true),
        ("node_repl_auto_review_required", repl_req, true),
        ("node_repl_disabled", false, true),
        ("guardian_recorded_items", false, false),
        ("history_ingest_requested", false, false),
    ] {
        let needs_bool = if map.contains_key(key) {
            !map.get(key).is_some_and(Value::is_boolean)
        } else {
            require_non_mem && !is_memory
        };
        if needs_bool {
            map.insert(key.to_string(), Value::Bool(def_bool));
        }
    }

    if map
        .get("tool_namespaces_info")
        .is_some_and(|v| !v.is_object() || !responses_lite)
    {
        map.remove("tool_namespaces_info");
    }
    if map.get("compaction").is_some_and(|v| !v.is_object()) {
        map.remove("compaction");
    }

    if req_kind != "compaction" {
        if !model.is_empty() {
            map.insert("model".to_string(), Value::String(model.to_string()));
        }
        if !reasoning_effort.is_empty() {
            map.insert(
                "reasoning_effort".to_string(),
                Value::String(reasoning_effort.to_string()),
            );
        }
    }
}

#[allow(clippy::too_many_arguments)]
pub(super) fn apply_turn_source_and_flags(
    map: &mut Map<String, Value>,
    req_kind: &str,
    final_sandbox: &str,
    subagent: Option<&str>,
    is_guardian: bool,
    is_subagent_turn: bool,
    model: &str,
    reasoning_effort: &str,
    responses_lite: bool,
) {
    let is_memory = req_kind == "memory";
    let is_prewarm = req_kind == "prewarm";
    let is_turn_or_prewarm = req_kind == "turn" || is_prewarm;
    let default_sandbox_mode = if final_sandbox == "none" {
        "danger-full-access"
    } else {
        "workspace-write"
    };

    if is_memory {
        apply_memory_turn_source(map);
    } else if is_turn_or_prewarm {
        apply_active_turn_or_prewarm_source(
            map,
            default_sandbox_mode,
            subagent,
            is_prewarm,
            is_guardian,
            is_subagent_turn,
        );
    } else {
        apply_other_request_kind_source(map, is_guardian, is_subagent_turn);
    }

    apply_turn_feature_flags_and_model(
        map,
        req_kind,
        default_sandbox_mode,
        is_memory,
        is_turn_or_prewarm,
        is_guardian,
        is_subagent_turn,
        model,
        reasoning_effort,
        responses_lite,
    );
}
