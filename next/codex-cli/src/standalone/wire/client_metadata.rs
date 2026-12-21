//! `client_metadata` merging and WS/trace pseudo-header stripping.

use serde_json::{Map, Value};

use super::identity::salted_entity_uuid_v7;
use super::turn_metadata::{merge_turn_metadata_map, normalize_subagent_header};
use super::{non_empty_trimmed, MergedMetadata, SaltedLineage, TurnIdentity};

#[derive(Default)]
struct InboundClientMeta {
    extra: Map<String, Value>,
    raw_tm: Option<String>,
    raw_parent_thread: Option<String>,
    raw_parent_turn: Option<String>,
    raw_root_turn: Option<String>,
}

fn extract_inbound_client_metadata(existing: Option<Value>) -> InboundClientMeta {
    let mut out = InboundClientMeta::default();
    let Some(Value::Object(in_map)) = existing else {
        return out;
    };
    for (k, v) in in_map {
        let key = k.trim();
        let Some(val_str) = v.as_str() else {
            continue;
        };
        if key.is_empty() {
            continue;
        }
        let trimmed_val = val_str.trim();
        match key {
            "x-codex-installation-id"
            | "session_id"
            | "thread_id"
            | "turn_id"
            | "x-codex-window-id" => {}
            "x-codex-turn-metadata" => out.raw_tm = Some(val_str.to_string()),
            "x-codex-parent-thread-id" if !trimmed_val.is_empty() => {
                out.raw_parent_thread = Some(trimmed_val.to_string());
            }
            "parent_turn_id" if !trimmed_val.is_empty() => {
                out.raw_parent_turn = Some(trimmed_val.to_string());
            }
            "root_turn_id" if !trimmed_val.is_empty() => {
                out.raw_root_turn = Some(trimmed_val.to_string());
            }
            "x-codex-parent-thread-id" | "parent_turn_id" | "root_turn_id" => {}
            _ => {
                out.extra
                    .insert(key.to_string(), Value::String(val_str.to_string()));
            }
        }
    }
    out
}

#[allow(clippy::too_many_arguments)]
fn build_clean_client_metadata_map(
    ids: &TurnIdentity,
    cm: &Map<String, Value>,
    originator: &str,
    subagent: Option<&str>,
    lineage: SaltedLineage<'_>,
    body_turn_meta: String,
    is_guardian: bool,
) -> Map<String, Value> {
    let mut clean_cm = Map::new();
    clean_cm.insert(
        "x-codex-installation-id".to_string(),
        Value::String(ids.installation_id.clone()),
    );
    let eff_orig = non_empty_trimmed(cm.get("originator"))
        .or_else(|| {
            let trimmed = originator.trim();
            (!trimmed.is_empty()).then(|| trimmed.to_string())
        })
        .unwrap_or_else(|| "codex_cli_rs".to_string());
    clean_cm.insert("originator".to_string(), Value::String(eff_orig));
    clean_cm.insert(
        "session_id".to_string(),
        Value::String(ids.session_id.clone()),
    );
    clean_cm.insert(
        "thread_id".to_string(),
        Value::String(ids.thread_id.clone()),
    );
    clean_cm.insert("turn_id".to_string(), Value::String(ids.turn_id.clone()));
    clean_cm.insert(
        "x-codex-window-id".to_string(),
        Value::String(ids.window_id.clone()),
    );
    if let Some(sa) = subagent {
        clean_cm.insert(
            "x-openai-subagent".to_string(),
            Value::String(sa.to_string()),
        );
    }
    if let Some(pt) = lineage.parent_thread {
        clean_cm.insert(
            "x-codex-parent-thread-id".to_string(),
            Value::String(pt.to_string()),
        );
    }
    if let Some(ptu) = lineage.parent_turn {
        clean_cm.insert("parent_turn_id".to_string(), Value::String(ptu.to_string()));
    }
    if let Some(rtu) = lineage.root_turn {
        clean_cm.insert("root_turn_id".to_string(), Value::String(rtu.to_string()));
    }
    clean_cm.insert(
        "x-codex-turn-metadata".to_string(),
        Value::String(body_turn_meta),
    );
    if !is_guardian {
        let gcr = match non_empty_trimmed(cm.get("guardian_credits_requested")).as_deref() {
            Some(s) if s.eq_ignore_ascii_case("false") => "false",
            _ => "true",
        };
        clean_cm.insert(
            "guardian_credits_requested".to_string(),
            Value::String(gcr.to_string()),
        );
    }
    clean_cm
}

pub fn merge_client_metadata(
    existing: Option<Value>,
    ids: &TurnIdentity,
    originator: &str,
    model: &str,
    reasoning_effort: &str,
    inferred_lite: bool,
) -> MergedMetadata {
    let mut inbound = extract_inbound_client_metadata(existing);
    let tm_map = inbound
        .raw_tm
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .and_then(|s| match serde_json::from_str::<Value>(s) {
            Ok(Value::Object(m)) => Some(m),
            _ => None,
        })
        .unwrap_or_default();

    let resolve_salted_id =
        |precomputed: &Option<String>, raw_opt: Option<String>, tm_key: &str| {
            precomputed.clone().or_else(|| {
                raw_opt
                    .or_else(|| non_empty_trimmed(tm_map.get(tm_key)))
                    .map(|p| salted_entity_uuid_v7(&ids.salt, &p, 0, ids.now_ms))
            })
        };

    let salted_parent_thread = resolve_salted_id(
        &ids.salted_parent_thread,
        inbound.raw_parent_thread,
        "parent_thread_id",
    );
    let salted_parent_turn = resolve_salted_id(
        &ids.salted_parent_turn,
        inbound.raw_parent_turn,
        "parent_turn_id",
    );
    let mut salted_root_turn =
        resolve_salted_id(&ids.salted_root_turn, inbound.raw_root_turn, "root_turn_id");

    let subagent = ids.subagent.clone().or_else(|| {
        inbound
            .extra
            .get("x-openai-subagent")
            .and_then(Value::as_str)
            .and_then(normalize_subagent_header)
    });
    inbound.extra.remove("x-openai-subagent");

    let is_memory_kind = tm_map
        .get("request_kind")
        .and_then(Value::as_str)
        .is_some_and(|rk| rk.trim().eq_ignore_ascii_case("memory"));
    let is_guardian = subagent.as_deref() == Some("guardian")
        || tm_map
            .get("thread_source")
            .and_then(Value::as_str)
            .is_some_and(|ts| ts.trim().eq_ignore_ascii_case("guardian_review"));
    if is_memory_kind && salted_parent_turn.is_none() {
        salted_root_turn = None;
    }

    let turn_state = non_empty_trimmed(inbound.extra.get("x-codex-turn-state"));
    let is_bool_str = |key: &str, want: &str| {
        inbound
            .extra
            .get(key)
            .and_then(Value::as_str)
            .is_some_and(|s| s.trim().eq_ignore_ascii_case(want))
    };
    let responses_lite = !is_bool_str("x-openai-internal-codex-responses-lite", "false")
        && (inferred_lite || is_bool_str("x-openai-internal-codex-responses-lite", "true"));
    let memgen_request = ids.session_prefix == "memory_consolidation"
        || subagent.as_deref() == Some("memory_consolidation")
        || is_bool_str("x-openai-memgen-request", "true");

    let (header_turn_meta, body_turn_meta) = merge_turn_metadata_map(
        tm_map,
        ids,
        SaltedLineage {
            parent_thread: salted_parent_thread.as_deref(),
            parent_turn: salted_parent_turn.as_deref(),
            root_turn: salted_root_turn.as_deref(),
        },
        subagent.as_deref(),
        is_guardian,
        model,
        reasoning_effort,
        responses_lite,
    );

    let clean_cm = build_clean_client_metadata_map(
        ids,
        &inbound.extra,
        originator,
        subagent.as_deref(),
        SaltedLineage {
            parent_thread: salted_parent_thread.as_deref(),
            parent_turn: salted_parent_turn.as_deref(),
            root_turn: salted_root_turn.as_deref(),
        },
        body_turn_meta,
        is_guardian,
    );

    MergedMetadata {
        header_turn_meta,
        client_metadata: clean_cm,
        subagent,
        parent_thread_id: salted_parent_thread,
        turn_state,
        responses_lite,
        memgen_request,
        is_guardian,
    }
}
