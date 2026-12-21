//! `build_codex_responses_request` and `chat_completions_to_responses_body`.

use serde_json::{json, Map, Value};

use super::client_metadata::merge_client_metadata;
use super::identity::{derive_turn_identity, thread_content_uuid_v5};
use super::sanitize::{
    extract_message_input_text, is_valid_encrypted_content_include_item, normalize_service_tier,
    rewrite_input_element, role_message_item, sanitize_reasoning_value,
    sanitize_text_controls_value,
};
use super::{
    build_responses_headers, normalize_responses_url, push_valid_header, BuiltCodexRequest,
    MergedMetadata, TurnIdentity, ALLOWED_HTTP_RESPONSES_FIELDS, DEFAULT_RESPONSES_MODEL,
    UNSUPPORTED_FIELDS,
};
use crate::standalone::auth::StoredAccount;

fn sanitize_top_level_optional_fields(obj: &mut Map<String, Value>) {
    if obj.get("tools").is_some_and(|v| !v.is_array()) {
        obj.remove("tools");
    }
    if obj
        .get("prompt_cache_options")
        .is_some_and(|v| !v.is_object())
    {
        obj.remove("prompt_cache_options");
    }
    if obj
        .get("access_programs")
        .is_some_and(|v| !v.is_null() && !v.is_object())
    {
        obj.remove("access_programs");
    }
    if let Some(rc) = obj.get("request_country") {
        let valid_rc = rc.is_null()
            || rc
                .as_str()
                .is_some_and(|s| s.len() == 2 && s.bytes().all(|b| b.is_ascii_uppercase()));
        if !valid_rc {
            obj.remove("request_country");
        }
    }
    for &field in UNSUPPORTED_FIELDS {
        obj.remove(field);
    }
}

fn apply_stream_options(
    obj: &mut Map<String, Value>,
    had_reasoning: bool,
    reasoning_summary: &str,
) {
    let raw_so = obj.remove("stream_options");
    match raw_so {
        None | Some(Value::Null) => {
            if !reasoning_summary.is_empty() {
                obj.insert(
                    "stream_options".to_string(),
                    json!({ "reasoning_summary_delivery": "sequential_cutoff" }),
                );
            }
        }
        Some(so) => {
            let omit_for_empty_summary = had_reasoning && reasoning_summary.is_empty();
            let valid_seq = !omit_for_empty_summary
                && so
                    .as_object()
                    .and_then(|m| m.get("reasoning_summary_delivery"))
                    .and_then(Value::as_str)
                    .is_some_and(|s| s.trim().eq_ignore_ascii_case("sequential_cutoff"));
            if valid_seq {
                obj.insert(
                    "stream_options".to_string(),
                    json!({ "reasoning_summary_delivery": "sequential_cutoff" }),
                );
            }
        }
    }
}

fn rewrite_responses_input(obj: &mut Map<String, Value>, ids: &TurnIdentity) -> Value {
    let dev_prefix = match obj.remove("instructions") {
        Some(Value::String(s)) if !s.is_empty() => {
            let msg_id = format!(
                "msg_{}",
                thread_content_uuid_v5(&ids.thread_id, s.as_bytes())
            );
            Some(role_message_item("developer", &s, Some(msg_id)))
        }
        _ => None,
    };

    match obj.remove("input") {
        None | Some(Value::Null) => Value::Array(dev_prefix.into_iter().collect()),
        Some(Value::String(s)) if s.trim().is_empty() => {
            Value::Array(dev_prefix.into_iter().collect())
        }
        Some(Value::String(s)) => {
            let mut out: Vec<Value> = dev_prefix.into_iter().collect();
            out.push(role_message_item("user", &s, None));
            Value::Array(out)
        }
        Some(Value::Array(items)) => {
            let mut out = Vec::with_capacity(items.len() + usize::from(dev_prefix.is_some()));
            if let Some(dev) = dev_prefix {
                out.push(dev);
            }
            for mut item in items {
                rewrite_input_element(&mut item, ids);
                out.push(item);
            }
            Value::Array(out)
        }
        Some(mut other) => {
            rewrite_input_element(&mut other, ids);
            let mut out: Vec<Value> = dev_prefix.into_iter().collect();
            out.push(other);
            Value::Array(out)
        }
    }
}

fn normalize_tool_choice_and_includes(obj: &mut Map<String, Value>) {
    let normalized_tc = match obj.remove("tool_choice") {
        Some(Value::String(s)) => match s.trim().to_ascii_lowercase().as_str() {
            tc @ ("auto" | "none" | "required") => Value::String(tc.to_string()),
            _ => Value::String("auto".to_string()),
        },
        Some(Value::Object(m))
            if m.get("type")
                .and_then(Value::as_str)
                .is_some_and(|t| !t.trim().is_empty()) =>
        {
            Value::Object(m)
        }
        _ => Value::String("auto".to_string()),
    };
    obj.insert("tool_choice".to_string(), normalized_tc);
    if !obj
        .get("parallel_tool_calls")
        .is_some_and(Value::is_boolean)
    {
        obj.insert("parallel_tool_calls".to_string(), Value::Bool(false));
    }

    let mut include_vec: Vec<Value> = Vec::new();
    if let Some(Value::Array(arr)) = obj.remove("include") {
        for v in arr {
            let Some(s) = v.as_str().map(str::trim) else {
                continue;
            };
            if is_valid_encrypted_content_include_item(s)
                && !include_vec.iter().any(|x| x.as_str() == Some(s))
            {
                include_vec.push(Value::String(s.to_string()));
            }
        }
    }
    if !include_vec
        .iter()
        .any(|v| v.as_str() == Some("reasoning.encrypted_content"))
    {
        include_vec.push(Value::String("reasoning.encrypted_content".to_string()));
    }
    obj.insert("include".to_string(), Value::Array(include_vec));
}

fn finalize_responses_headers(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    ids: &TurnIdentity,
    merged: &MergedMetadata,
    model: &str,
    service_tier: &str,
) -> Vec<(String, String)> {
    let mut headers = build_responses_headers(
        acc,
        cli_originator,
        cli_user_agent,
        ids,
        &merged.header_turn_meta,
        model,
        service_tier,
    );
    if merged.is_guardian {
        headers.retain(|(k, _)| k != "x-codex-routing-hint");
    }
    if let Some(ref sa) = merged.subagent {
        push_valid_header(&mut headers, "x-openai-subagent", sa);
    }
    if merged.memgen_request {
        headers.push(("x-openai-memgen-request".to_string(), "true".to_string()));
    }
    if let Some(ref pid) = merged.parent_thread_id {
        push_valid_header(&mut headers, "x-codex-parent-thread-id", pid);
    }
    if let Some(ref ts) = merged.turn_state {
        push_valid_header(&mut headers, "x-codex-turn-state", ts);
    }
    if merged.responses_lite {
        headers.push((
            "x-openai-internal-codex-responses-lite".to_string(),
            "true".to_string(),
        ));
    }
    headers
}

/// Rewrites an incoming Responses JSON payload into the exact official `codex-rs`
/// `0.179.0` HTTP `ResponsesApiRequest` shape and builds matching headers.
pub fn build_codex_responses_request(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    base_url: Option<&str>,
    raw_body: &[u8],
) -> Result<BuiltCodexRequest, String> {
    let parsed: Value =
        serde_json::from_slice(raw_body).map_err(|e| format!("invalid JSON request body: {e}"))?;
    let Value::Object(mut obj) = parsed else {
        return Err("request body must be a JSON object".to_string());
    };

    let pck_hint = obj
        .get("prompt_cache_key")
        .and_then(Value::as_str)
        .map(ToString::to_string);
    let eff_orig = acc.effective_originator(cli_originator);
    let eff_ua = acc.effective_user_agent(cli_user_agent, &eff_orig);
    let mut ids = derive_turn_identity(&acc.installation_id, pck_hint.as_deref(), raw_body);
    ids.apply_user_agent(&eff_ua);

    let model = obj
        .get("model")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_RESPONSES_MODEL)
        .to_string();
    obj.insert("model".to_string(), Value::String(model.clone()));

    let mut service_tier = normalize_service_tier(obj.remove("service_tier")).unwrap_or_default();
    sanitize_top_level_optional_fields(&mut obj);

    let has_codex_tm = obj
        .get("client_metadata")
        .and_then(Value::as_object)
        .and_then(|cm| cm.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .is_some_and(|s| !s.trim().is_empty());
    let inferred_lite = obj
        .get("reasoning")
        .and_then(Value::as_object)
        .and_then(|r| r.get("context"))
        .and_then(Value::as_str)
        .is_some_and(|s| s.trim().eq_ignore_ascii_case("all_turns"));
    let raw_reasoning = obj.remove("reasoning");
    let had_reasoning = raw_reasoning.as_ref().is_some_and(|v| !v.is_null());
    let sanitized = sanitize_reasoning_value(raw_reasoning, &model, inferred_lite, has_codex_tm);
    if let Some(r_val) = sanitized.value {
        obj.insert("reasoning".to_string(), r_val);
    }
    match sanitize_text_controls_value(obj.remove("text"), &model) {
        Some(t_val) => {
            obj.insert("text".to_string(), t_val);
        }
        None => {
            obj.remove("text");
        }
    }

    let merged = merge_client_metadata(
        obj.remove("client_metadata"),
        &ids,
        &eff_orig,
        &model,
        &sanitized.effort,
        inferred_lite,
    );
    if merged.is_guardian {
        service_tier = "";
    }
    if !service_tier.is_empty() {
        obj.insert(
            "service_tier".to_string(),
            Value::String(service_tier.to_string()),
        );
    }

    apply_stream_options(&mut obj, had_reasoning, &sanitized.summary);
    let rewritten_input = rewrite_responses_input(&mut obj, &ids);
    obj.insert("input".to_string(), rewritten_input);
    obj.insert("store".to_string(), Value::Bool(false));
    obj.insert("stream".to_string(), Value::Bool(true));
    normalize_tool_choice_and_includes(&mut obj);

    obj.insert(
        "prompt_cache_key".to_string(),
        Value::String(ids.prompt_cache_key.clone()),
    );
    obj.insert(
        "client_metadata".to_string(),
        Value::Object(merged.client_metadata.clone()),
    );
    obj.retain(|k, _| ALLOWED_HTTP_RESPONSES_FIELDS.contains(&k.as_str()));

    let body =
        serde_json::to_vec(&Value::Object(obj)).map_err(|e| format!("encode request JSON: {e}"))?;
    let headers = finalize_responses_headers(
        acc,
        cli_originator,
        cli_user_agent,
        &ids,
        &merged,
        &model,
        service_tier,
    );

    Ok(BuiltCodexRequest {
        url: normalize_responses_url(base_url),
        headers,
        body,
        model,
    })
}

/// Converts a standard OpenAI `/v1/chat/completions` JSON request body into a
/// Responses JSON payload ready for `build_codex_responses_request`.
pub fn chat_completions_to_responses_body(raw_body: &[u8]) -> Result<(Vec<u8>, bool), String> {
    let val: Value = serde_json::from_slice(raw_body)
        .map_err(|e| format!("invalid chat completions JSON: {e}"))?;
    let Some(obj) = val.as_object() else {
        return Err("chat completions body must be a JSON object".to_string());
    };
    let stream = obj.get("stream").and_then(Value::as_bool).unwrap_or(false);
    let model = obj
        .get("model")
        .and_then(Value::as_str)
        .unwrap_or(DEFAULT_RESPONSES_MODEL);

    let mut input_items = Vec::new();
    if let Some(messages) = obj.get("messages").and_then(Value::as_array) {
        for msg in messages {
            let role = msg.get("role").and_then(Value::as_str).unwrap_or("user");
            let mapped_role = if role == "system" { "developer" } else { role };
            let content_type = if mapped_role == "assistant" {
                "output_text"
            } else {
                "input_text"
            };
            let text = extract_message_input_text(msg.get("content"));
            input_items.push(json!({
                "type": "message",
                "role": mapped_role,
                "content": [{ "type": content_type, "text": text }],
            }));
        }
    }

    let mut out = Map::new();
    out.insert("model".to_string(), Value::String(model.to_string()));
    out.insert("stream".to_string(), Value::Bool(stream));
    out.insert("input".to_string(), Value::Array(input_items));
    if let Some(st) = obj.get("service_tier") {
        out.insert("service_tier".to_string(), st.clone());
    }
    if let Some(re) = obj.get("reasoning_effort").and_then(Value::as_str) {
        out.insert("reasoning".to_string(), json!({ "effort": re }));
    }
    if let Some(pck) = obj.get("prompt_cache_key") {
        out.insert("prompt_cache_key".to_string(), pck.clone());
    }
    let bytes = serde_json::to_vec(&Value::Object(out)).map_err(|e| e.to_string())?;
    Ok((bytes, stream))
}
