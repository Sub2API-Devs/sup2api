//! `input[]` UUIDv5 / UUIDv7 item rebinding, inbound turn metadata parsing, and JSON body patching.

use http::HeaderMap;
use serde_json::{Map, Value};

use super::turn_slots::RootTurnPool;
use super::uuid_v7::{
    align_uuid_v7_min_ts, rewrite_uuid_v7_exact_ts, uuid_v7_ts_ms, uuid_version_from_bytes,
};
use super::MAX_POOLED_ITEM_OFFSET_MS;
use crate::scope::{parse_uuid_bytes, to_ascii_json_string};
use crate::standalone::wire::thread_content_uuid_v5;

pub(super) struct InboundTurnMeta {
    pub hdr_tm_raw: Option<String>,
    pub orig_root_turn_id: Option<String>,
    pub orig_parent_turn_id: Option<String>,
    pub orig_turn_id: Option<String>,
    pub orig_ctx_win: Option<String>,
    pub is_memory_without_root: bool,
    pub is_prewarm: bool,
    pub is_subagent: bool,
}

pub(super) struct TurnMetaPatch<'a> {
    pub rewrite_session: bool,
    pub pooled_session: &'a str,
    pub pooled_thread: &'a str,
    pub pooled_window_id: &'a str,
    pub pooled_parent: Option<&'a str>,
    pub effective_ctx_win: Option<&'a str>,
    pub effective_root_turn: Option<&'a str>,
    pub effective_parent_turn: Option<&'a str>,
    pub effective_turn_id: Option<&'a str>,
}

pub(super) fn header_str(header_map: &HeaderMap, name: &str) -> Option<String> {
    header_map
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

pub(super) fn extract_inbound_turn_meta(
    header_map: &HeaderMap,
    doc_opt: Option<&Value>,
    orig_parent_hdr: Option<&str>,
) -> InboundTurnMeta {
    let hdr_tm_raw = header_str(header_map, "x-codex-turn-metadata");
    let hdr_tm_val = hdr_tm_raw
        .as_deref()
        .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
    let body_cm = doc_opt.and_then(|d| d.get("client_metadata"));
    let body_tm_val = body_cm
        .and_then(|cm| cm.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .and_then(|raw| serde_json::from_str::<Value>(raw).ok());

    let pick_meta_str = |key: &str| -> Option<String> {
        let from_val = |v: &Value| {
            v.get(key)
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_string)
        };
        body_tm_val
            .as_ref()
            .and_then(from_val)
            .or_else(|| body_cm.and_then(from_val))
            .or_else(|| hdr_tm_val.as_ref().and_then(from_val))
    };

    let orig_root_turn_id = pick_meta_str("root_turn_id");
    let orig_parent_turn_id = pick_meta_str("parent_turn_id");
    let orig_parent_thread_meta = pick_meta_str("parent_thread_id");
    let orig_turn_id = pick_meta_str("turn_id");
    let request_kind = pick_meta_str("request_kind");
    let thread_source = pick_meta_str("thread_source");
    let orig_ctx_win = pick_meta_str("context_window_id");
    let has_subagent_hdr = header_str(header_map, "x-openai-subagent").is_some()
        || pick_meta_str("x-openai-subagent").is_some();

    let is_memory_without_root = request_kind
        .as_deref()
        .is_some_and(|rk| rk.eq_ignore_ascii_case("memory"))
        && orig_root_turn_id.is_none()
        && orig_parent_turn_id.is_none();
    let is_prewarm = request_kind
        .as_deref()
        .is_some_and(|rk| rk.eq_ignore_ascii_case("prewarm"))
        || doc_opt
            .and_then(|d| d.get("generate"))
            .and_then(Value::as_bool)
            == Some(false);
    let root_differs_from_turn = match (orig_root_turn_id.as_deref(), orig_turn_id.as_deref()) {
        (Some(rt), Some(ti)) => !rt.eq_ignore_ascii_case(ti),
        _ => false,
    };
    let is_subagent = orig_parent_hdr.is_some()
        || orig_parent_thread_meta.is_some()
        || orig_parent_turn_id.is_some()
        || has_subagent_hdr
        || thread_source
            .as_deref()
            .is_some_and(|ts| ts.eq_ignore_ascii_case("subagent"))
        || root_differs_from_turn;

    InboundTurnMeta {
        hdr_tm_raw,
        orig_root_turn_id,
        orig_parent_turn_id,
        orig_turn_id,
        orig_ctx_win,
        is_memory_without_root,
        is_prewarm,
        is_subagent,
    }
}

fn extract_message_content_text(content: Option<&Value>) -> String {
    match content {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(arr)) => arr
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect(),
        _ => String::new(),
    }
}

fn split_pooled_client_v7_item_id(raw: &str) -> Option<(&'static str, &str)> {
    for prefix in ["msg_input_", "ctco_", "mtco_", "lsco_", "fco_", "tso_"] {
        if let Some(rest) = raw.strip_prefix(prefix) {
            return Some((prefix, rest));
        }
    }
    None
}

fn is_uuid_v5_str(uuid_part: &str) -> bool {
    parse_uuid_bytes(uuid_part).is_some_and(|b| uuid_version_from_bytes(&b) == 5)
}

fn try_rebind_additional_tools_v5(
    map: &mut Map<String, Value>,
    cur_id: &str,
    orig_thread_id: &str,
    pooled_thread: &str,
) -> bool {
    let Some(uuid_part) = cur_id.strip_prefix("at_") else {
        return false;
    };
    if !is_uuid_v5_str(uuid_part) {
        return false;
    }
    let Some(raw_tools) = map.get("tools").and_then(|v| serde_json::to_vec(v).ok()) else {
        return false;
    };
    let expected = thread_content_uuid_v5(orig_thread_id, &raw_tools);
    if !uuid_part.eq_ignore_ascii_case(&expected) {
        return false;
    }
    let rebound = thread_content_uuid_v5(pooled_thread, &raw_tools);
    map.insert("id".to_string(), Value::String(format!("at_{rebound}")));
    true
}

fn try_rebind_developer_message_v5(
    map: &mut Map<String, Value>,
    cur_id: &str,
    orig_thread_id: &str,
    pooled_thread: &str,
) -> bool {
    let Some(uuid_part) = cur_id.strip_prefix("msg_") else {
        return false;
    };
    if !is_uuid_v5_str(uuid_part) {
        return false;
    }
    let txt = extract_message_content_text(map.get("content"));
    let expected = thread_content_uuid_v5(orig_thread_id, txt.as_bytes());
    if !uuid_part.eq_ignore_ascii_case(&expected) {
        return false;
    }
    let rebound = thread_content_uuid_v5(pooled_thread, txt.as_bytes());
    map.insert("id".to_string(), Value::String(format!("msg_{rebound}")));
    true
}

fn try_align_pooled_item_v7(
    map: &mut Map<String, Value>,
    cur_id: &str,
    orig_thread_ts: u64,
    thread_ts: u64,
) -> Option<(bool, u64)> {
    if thread_ts == 0 {
        return None;
    }
    let (prefix, uuid_part) = split_pooled_client_v7_item_id(cur_id)?;
    let item_ts = uuid_v7_ts_ms(uuid_part)?;
    if item_ts >= thread_ts {
        return Some((false, item_ts));
    }
    let delta = if orig_thread_ts > 0 && item_ts > orig_thread_ts {
        (item_ts - orig_thread_ts).min(MAX_POOLED_ITEM_OFFSET_MS)
    } else {
        1
    };
    let target_ts = thread_ts.saturating_add(delta);
    let mut changed = false;
    if let Some(rewritten_uuid) = rewrite_uuid_v7_exact_ts(uuid_part, target_ts) {
        map.insert(
            "id".to_string(),
            Value::String(format!("{prefix}{rewritten_uuid}")),
        );
        changed = true;
    }
    Some((changed, target_ts))
}

pub(super) fn rewrite_input_thread_items(
    doc: &mut Value,
    orig_thread_id: &str,
    orig_thread_ts: u64,
    pooled_thread: &str,
    thread_ts: u64,
) -> (bool, u64) {
    let Some(items) = doc.get_mut("input").and_then(Value::as_array_mut) else {
        return (false, 0);
    };
    let thread_changed = !pooled_thread.eq_ignore_ascii_case(orig_thread_id);
    let mut changed = false;
    let mut max_item_ts = 0u64;

    for item in items.iter_mut() {
        let Some(map) = item.as_object_mut() else {
            continue;
        };
        let Some(cur_id) = map.get("id").and_then(Value::as_str).map(str::to_string) else {
            continue;
        };
        let item_type = map.get("type").and_then(Value::as_str).unwrap_or("");

        if thread_changed && item_type == "additional_tools" {
            changed |= try_rebind_additional_tools_v5(map, &cur_id, orig_thread_id, pooled_thread);
            continue;
        }

        let is_dev_msg = (item_type.is_empty() || item_type == "message")
            && matches!(
                map.get("role").and_then(Value::as_str).unwrap_or(""),
                "developer" | "system"
            );
        if thread_changed && is_dev_msg {
            changed |= try_rebind_developer_message_v5(map, &cur_id, orig_thread_id, pooled_thread);
            continue;
        }

        if let Some((item_changed, final_ts)) =
            try_align_pooled_item_v7(map, &cur_id, orig_thread_ts, thread_ts)
        {
            changed |= item_changed;
            max_item_ts = max_item_ts.max(final_ts);
        }
    }

    (changed, max_item_ts)
}

pub(super) fn rewrite_input_passthrough_turn_ids(
    doc: &mut Value,
    orig_turn_id: Option<&str>,
    effective_turn_id: Option<&str>,
    rt_pool: Option<&RootTurnPool>,
    thread_ts: u64,
) -> bool {
    let Some(items) = doc.get_mut("input").and_then(Value::as_array_mut) else {
        return false;
    };
    let mut changed = false;
    for item in items.iter_mut() {
        let Some(pt) = item
            .get_mut("internal_chat_message_metadata_passthrough")
            .and_then(Value::as_object_mut)
        else {
            continue;
        };
        let Some(raw_pt_turn) = pt
            .get("turn_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
        else {
            continue;
        };
        let matches_active = orig_turn_id.is_some_and(|ot| raw_pt_turn.eq_ignore_ascii_case(ot));
        let replacement = if matches_active && effective_turn_id.is_some() {
            effective_turn_id.map(str::to_string)
        } else {
            rt_pool.and_then(|rtp| rtp.lookup_mapped_turn(&raw_pt_turn))
        }
        .or_else(|| {
            (thread_ts > 0).then(|| align_uuid_v7_min_ts(&raw_pt_turn, thread_ts.saturating_add(1)))
        });

        if let Some(new_tid) = replacement.filter(|tid| tid != &raw_pt_turn) {
            pt.insert("turn_id".to_string(), Value::String(new_tid));
            changed = true;
        }
    }
    changed
}

fn overwrite_if_present(obj: &mut Map<String, Value>, key: &str, value: Option<&str>) -> bool {
    let Some(val) = value else {
        return false;
    };
    if !obj.contains_key(key) {
        return false;
    }
    obj.insert(key.to_string(), Value::String(val.to_string()));
    true
}

pub(super) fn patch_turn_metadata_json<F>(
    raw: &str,
    patch: &TurnMetaPatch<'_>,
    resolve_forked: &mut F,
) -> Option<String>
where
    F: FnMut(&str) -> String,
{
    let mut val: Value = serde_json::from_str(raw).ok()?;
    let obj = val.as_object_mut()?;
    if patch.rewrite_session {
        overwrite_if_present(obj, "session_id", Some(patch.pooled_session));
        overwrite_if_present(obj, "thread_id", Some(patch.pooled_thread));
        overwrite_if_present(obj, "window_id", Some(patch.pooled_window_id));
        overwrite_if_present(obj, "context_window_id", patch.effective_ctx_win);
        overwrite_if_present(obj, "parent_thread_id", patch.pooled_parent);
        if let Some(f) = obj
            .get("forked_from_thread_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
        {
            obj.insert(
                "forked_from_thread_id".to_string(),
                Value::String(resolve_forked(&f)),
            );
        }
    }
    overwrite_if_present(obj, "root_turn_id", patch.effective_root_turn);
    overwrite_if_present(obj, "parent_turn_id", patch.effective_parent_turn);
    overwrite_if_present(obj, "turn_id", patch.effective_turn_id);
    let json_str = serde_json::to_string(&val).ok()?;
    Some(to_ascii_json_string(&json_str))
}

pub(super) fn apply_pooled_body_metadata<F>(
    doc: &mut Value,
    pooled_pck: Option<&str>,
    tm_patch: &TurnMetaPatch<'_>,
    resolve_forked: &mut F,
) -> Option<bool>
where
    F: FnMut(&str) -> String,
{
    let obj = doc.as_object_mut()?;
    let mut changed = false;

    if tm_patch.rewrite_session {
        if let Some(pck) = pooled_pck {
            if obj.get("prompt_cache_key").and_then(Value::as_str) != Some(pck) {
                obj.insert(
                    "prompt_cache_key".to_string(),
                    Value::String(pck.to_string()),
                );
                changed = true;
            }
        }
    }

    let Some(cm) = obj
        .get_mut("client_metadata")
        .and_then(Value::as_object_mut)
    else {
        return Some(changed);
    };

    if tm_patch.rewrite_session {
        changed |= overwrite_if_present(cm, "session_id", Some(tm_patch.pooled_session));
        changed |= overwrite_if_present(cm, "thread_id", Some(tm_patch.pooled_thread));
        changed |= overwrite_if_present(cm, "x-codex-window-id", Some(tm_patch.pooled_window_id));
        changed |= overwrite_if_present(cm, "x-codex-parent-thread-id", tm_patch.pooled_parent);
    }
    changed |= overwrite_if_present(cm, "root_turn_id", tm_patch.effective_root_turn);
    changed |= overwrite_if_present(cm, "parent_turn_id", tm_patch.effective_parent_turn);
    changed |= overwrite_if_present(cm, "turn_id", tm_patch.effective_turn_id);

    if let Some(raw_tm) = cm.get("x-codex-turn-metadata").and_then(Value::as_str) {
        if let Some(rewritten_tm) = patch_turn_metadata_json(raw_tm, tm_patch, resolve_forked) {
            cm.insert(
                "x-codex-turn-metadata".to_string(),
                Value::String(rewritten_tm),
            );
            changed = true;
        }
    }
    Some(changed)
}
