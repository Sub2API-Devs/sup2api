//! `x-codex-turn-metadata` sanitization, OS sandbox alignment, and ASCII JSON fitting.

use serde_json::{Map, Value};

use super::identity::{salted_entity_uuid_v7, valid_turn_start_ms};
use super::turn_flags::apply_turn_source_and_flags;
use super::{
    non_empty_trimmed, SaltedLineage, TurnIdentity, KNOWN_TURN_METADATA_KEYS,
    MAX_TURN_METADATA_BYTES, OFFICIAL_SANDBOX_TAGS,
};
use crate::scope::to_ascii_json_string;
use crate::standalone::env_info::default_sandbox;

fn sandbox_os_family(tag: &str) -> Option<&'static str> {
    match tag {
        "seatbelt" => Some("macos"),
        "windows_sandbox" | "windows_elevated" | "windows_mxc" => Some("windows"),
        "seccomp" => Some("linux"),
        _ => None,
    }
}

fn align_turn_sandbox(
    raw_client_sb: &str,
    ids: &TurnIdentity,
    eff_sandbox: &'static str,
) -> String {
    let target = ids.explicit_sandbox.unwrap_or(eff_sandbox);
    let trimmed = raw_client_sb.trim();
    if trimmed.is_empty() {
        return target.to_string();
    }
    let normalized = match trimmed {
        "landlock" | "bwrap" | "linux_bubblewrap" | "linux" => "seccomp",
        "windows" | "windows_restricted_token" => "windows_sandbox",
        other => other,
    };
    if !OFFICIAL_SANDBOX_TAGS.contains(&normalized) {
        return target.to_string();
    }
    if let (Some(in_fam), Some(target_fam)) =
        (sandbox_os_family(normalized), sandbox_os_family(target))
    {
        if in_fam != target_fam {
            return target.to_string();
        }
    }
    normalized.to_string()
}

pub(super) fn normalize_subagent_header(raw: &str) -> Option<String> {
    match raw.trim().to_ascii_lowercase().as_str() {
        s @ ("collab_spawn" | "review" | "compact" | "memory_consolidation" | "guardian") => {
            Some(s.to_string())
        }
        _ => None,
    }
}

fn subagent_kind_for_header(subagent: &str) -> Option<&'static str> {
    match subagent {
        "collab_spawn" => Some("thread_spawn"),
        "review" => Some("review"),
        "compact" => Some("compact"),
        "memory_consolidation" => Some("memory_consolidation"),
        "guardian" => Some("guardian"),
        _ => None,
    }
}

fn is_valid_subagent_kind(s: &str) -> bool {
    matches!(
        s,
        "thread_spawn" | "review" | "compact" | "memory_consolidation" | "guardian" | "other"
    )
}

fn normalize_request_kind(raw: Option<&Value>) -> (String, bool) {
    let lower = raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase());
    match lower.as_deref() {
        Some(k @ ("turn" | "prewarm" | "compaction" | "memory")) => (k.to_string(), false),
        Some("thread_title") => ("turn".to_string(), true),
        _ => ("turn".to_string(), false),
    }
}

/// Default value of `features.tool_registry.turn_metadata_includes_tool_info`
/// in `codex-rs` `0.180.0` (`false`).
const DEFAULT_TURN_METADATA_INCLUDES_TOOL_INFO: bool = false;

fn sanitize_body_only_sampling_metadata(map: &mut Map<String, Value>) {
    if let Some(val) = map.get("sampling_request_id") {
        let valid = val
            .as_str()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string);
        match valid {
            Some(clean) => {
                map.insert("sampling_request_id".to_string(), Value::String(clean));
            }
            None => {
                map.remove("sampling_request_id");
            }
        }
    }
    if let Some(val) = map.get("predecessor_response_ids") {
        let valid_list = val.as_array().and_then(|arr| {
            let mut out = Vec::with_capacity(arr.len());
            for item in arr {
                let s = item.as_str()?.trim();
                if s.is_empty() {
                    return None;
                }
                out.push(Value::String(s.to_string()));
            }
            Some(out)
        });
        match valid_list {
            Some(list) => {
                map.insert("predecessor_response_ids".to_string(), Value::Array(list));
            }
            None => {
                map.remove("predecessor_response_ids");
            }
        }
    }
}

fn fit_turn_metadata_ascii(
    src: &Map<String, Value>,
    include_body_internal: bool,
    fallback_sandbox: &str,
) -> String {
    let mut cp = src.clone();
    if !include_body_internal {
        cp.remove("tool_namespaces_info");
        cp.remove("sampling_request_id");
        cp.remove("predecessor_response_ids");
    }
    let encode = |m: &Map<String, Value>| -> String {
        let raw = serde_json::to_string(m).unwrap_or_else(|_| "{}".to_string());
        to_ascii_json_string(&raw)
    };
    let mut ascii = encode(&cp);
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    // codex-rs/core/src/responses_metadata.rs:677-686: drop predecessor_response_ids
    // first, then sampling_request_id, before touching other metadata fields.
    for drop_internal in ["predecessor_response_ids", "sampling_request_id"] {
        if ascii.len() <= MAX_TURN_METADATA_BYTES {
            break;
        }
        if cp.remove(drop_internal).is_some() {
            ascii = encode(&cp);
        }
    }
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    cp.retain(|k, _| KNOWN_TURN_METADATA_KEYS.contains(&k.as_str()));
    ascii = encode(&cp);
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    for drop_key in ["tool_namespaces_info", "model", "reasoning_effort"] {
        if ascii.len() <= MAX_TURN_METADATA_BYTES {
            break;
        }
        cp.remove(drop_key);
        ascii = encode(&cp);
    }
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    let sb = cp
        .get("sandbox")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| {
            if fallback_sandbox.is_empty() {
                default_sandbox()
            } else {
                fallback_sandbox
            }
        })
        .to_string();
    let req_kind = cp
        .get("request_kind")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("turn")
        .to_string();
    let mut minimal = Map::new();
    if let Some(tid) = cp.get("turn_id").filter(|v| !v.is_null()) {
        minimal.insert("turn_id".to_string(), tid.clone());
    }
    minimal.insert("request_kind".to_string(), Value::String(req_kind));
    minimal.insert("sandbox".to_string(), Value::String(sb));
    for key in [
        "installation_id",
        "session_id",
        "thread_id",
        "window_id",
        "window_number",
        "context_window_id",
    ] {
        if let Some(v) = cp.get(key).filter(|v| !v.is_null()) {
            minimal.insert(key.to_string(), v.clone());
        }
    }
    encode(&minimal)
}

fn apply_turn_identity_fields(
    map: &mut Map<String, Value>,
    ids: &TurnIdentity,
    is_memory: bool,
    is_prewarm: bool,
) {
    let string_pairs = [
        ("installation_id", &ids.installation_id),
        ("session_id", &ids.session_id),
        ("thread_id", &ids.thread_id),
        ("window_id", &ids.window_id),
        ("context_window_id", &ids.context_window_id),
    ];
    if !is_memory {
        for (key, val) in string_pairs {
            map.insert(key.to_string(), Value::String(val.clone()));
        }
        map.insert(
            "window_number".to_string(),
            Value::Number(ids.window_number.into()),
        );
    } else {
        for (key, val) in string_pairs {
            if map.contains_key(key) {
                map.insert(key.to_string(), Value::String(val.clone()));
            }
        }
        if map.contains_key("window_number") {
            map.insert(
                "window_number".to_string(),
                Value::Number(ids.window_number.into()),
            );
        }
    }
    let turn_val = if is_prewarm {
        String::new()
    } else {
        ids.turn_id.clone()
    };
    map.insert("turn_id".to_string(), Value::String(turn_val));
}

fn apply_turn_lineage_and_start_time(
    map: &mut Map<String, Value>,
    ids: &TurnIdentity,
    lineage: &SaltedLineage<'_>,
    is_prewarm: bool,
) {
    if let Some(pt) = lineage.parent_thread {
        map.insert(
            "parent_thread_id".to_string(),
            Value::String(pt.to_string()),
        );
        map.remove("forked_from_thread_id");
        map.remove("forked_from_ordinal_exclusive");
    } else if let Some(f) = non_empty_trimmed(map.get("forked_from_thread_id")) {
        map.remove("parent_thread_id");
        map.insert(
            "forked_from_thread_id".to_string(),
            Value::String(salted_entity_uuid_v7(&ids.salt, &f, 0, ids.now_ms)),
        );
    } else {
        map.remove("parent_thread_id");
        map.remove("forked_from_thread_id");
    }
    if let Some(ord_val) = map.get("forked_from_ordinal_exclusive") {
        let valid_ord = ord_val.as_u64().or_else(|| {
            let f = ord_val.as_f64()?;
            (f.is_finite() && f >= 0.0 && f.fract() == 0.0 && f <= u64::MAX as f64)
                .then_some(f as u64)
        });
        match valid_ord {
            Some(ord) => {
                map.insert(
                    "forked_from_ordinal_exclusive".to_string(),
                    Value::Number(ord.into()),
                );
            }
            None => {
                map.remove("forked_from_ordinal_exclusive");
            }
        }
    }
    match lineage.parent_turn {
        Some(ptu) => {
            map.insert("parent_turn_id".to_string(), Value::String(ptu.to_string()));
        }
        None => {
            map.remove("parent_turn_id");
        }
    }
    match lineage.root_turn.filter(|_| !is_prewarm) {
        Some(rtu) => {
            map.insert("root_turn_id".to_string(), Value::String(rtu.to_string()));
        }
        None => {
            map.remove("root_turn_id");
        }
    }

    if is_prewarm {
        map.remove("turn_started_at_unix_ms");
        return;
    }
    if let Some(ts) = map
        .get("turn_started_at_unix_ms")
        .and_then(|v| valid_turn_start_ms(v, ids.now_ms))
    {
        map.insert(
            "turn_started_at_unix_ms".to_string(),
            Value::Number(ts.into()),
        );
        return;
    }
    map.remove("turn_started_at_unix_ms");
    if ids.now_ms > 0 {
        map.insert(
            "turn_started_at_unix_ms".to_string(),
            Value::Number(ids.now_ms.into()),
        );
    }
}

fn apply_turn_subagent_kind(
    map: &mut Map<String, Value>,
    subagent: Option<&str>,
    is_memory: bool,
    is_subagent_turn: bool,
) {
    if is_memory || !is_subagent_turn {
        map.remove("subagent_kind");
        return;
    }
    let existing_sk = map
        .get("subagent_kind")
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .filter(|s| is_valid_subagent_kind(s));
    if let Some(sk) = existing_sk {
        map.insert("subagent_kind".to_string(), Value::String(sk));
    } else if let Some(mapped) = subagent.and_then(subagent_kind_for_header) {
        map.insert(
            "subagent_kind".to_string(),
            Value::String(mapped.to_string()),
        );
    } else {
        map.remove("subagent_kind");
    }
}

#[allow(clippy::too_many_arguments)]
pub(super) fn merge_turn_metadata_map(
    mut map: Map<String, Value>,
    ids: &TurnIdentity,
    lineage: SaltedLineage<'_>,
    subagent: Option<&str>,
    is_guardian: bool,
    model: &str,
    reasoning_effort: &str,
    responses_lite: bool,
) -> (String, String) {
    map.remove("workspaces");
    if !DEFAULT_TURN_METADATA_INCLUDES_TOOL_INFO {
        map.remove("tool_namespaces_info");
    }
    map.retain(|k, _| KNOWN_TURN_METADATA_KEYS.contains(&k.as_str()));
    sanitize_body_only_sampling_metadata(&mut map);

    let (req_kind, was_thread_title) = normalize_request_kind(map.get("request_kind"));
    if was_thread_title && non_empty_trimmed(map.get("thread_source")).is_none() {
        map.insert(
            "thread_source".to_string(),
            Value::String("thread_title".to_string()),
        );
    }
    map.insert("request_kind".to_string(), Value::String(req_kind.clone()));
    let is_memory = req_kind == "memory";
    let is_prewarm = req_kind == "prewarm";

    apply_turn_identity_fields(&mut map, ids, is_memory, is_prewarm);
    apply_turn_lineage_and_start_time(&mut map, ids, &lineage, is_prewarm);

    let eff_sandbox = if ids.sandbox.is_empty() {
        default_sandbox()
    } else {
        ids.sandbox
    };
    let existing_sb = map
        .get("sandbox")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string();
    let final_sandbox = align_turn_sandbox(&existing_sb, ids, eff_sandbox);
    map.insert("sandbox".to_string(), Value::String(final_sandbox.clone()));

    let is_subagent_turn = subagent.is_some() || lineage.parent_thread.is_some() || is_guardian;
    apply_turn_subagent_kind(&mut map, subagent, is_memory, is_subagent_turn);
    apply_turn_source_and_flags(
        &mut map,
        &req_kind,
        &final_sandbox,
        subagent,
        is_guardian,
        is_subagent_turn,
        model,
        reasoning_effort,
        responses_lite,
    );

    let body_tm = fit_turn_metadata_ascii(&map, true, eff_sandbox);
    let header_tm = fit_turn_metadata_ascii(&map, false, eff_sandbox);
    (header_tm, body_tm)
}
