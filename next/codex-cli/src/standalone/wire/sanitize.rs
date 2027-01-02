//! Input item ID salting and `service_tier` / `reasoning` / `text` / `include` sanitizers.

use serde_json::{json, Map, Value};

use super::identity::{
    salted_entity_uuid_v7, salted_uuid_v4, salted_uuid_v5, thread_content_uuid_v5,
};
use super::TurnIdentity;
use crate::scope::parse_rfc4122_uuid_bytes;

const CLIENT_ITEM_PREFIXES: &[&str] = &[
    "msg_input_",
    "msg_",
    "at_",
    "ctco_",
    "mtco_",
    "lsco_",
    "fco_",
    "tso_",
];

#[derive(Default)]
pub(super) struct SanitizedReasoning {
    pub value: Option<Value>,
    pub effort: String,
    pub summary: String,
}

impl SanitizedReasoning {
    fn null() -> Self {
        Self {
            value: Some(Value::Null),
            effort: String::new(),
            summary: String::new(),
        }
    }
}

pub(super) fn role_message_item(role: &str, text: &str, item_id: Option<String>) -> Value {
    let mut m = Map::new();
    m.insert("type".to_string(), Value::String("message".to_string()));
    if let Some(id) = item_id.filter(|s| !s.is_empty()) {
        m.insert("id".to_string(), Value::String(id));
    }
    m.insert("role".to_string(), Value::String(role.to_string()));
    m.insert(
        "content".to_string(),
        json!([{ "type": "input_text", "text": text }]),
    );
    Value::Object(m)
}

fn is_tool_output_item_type(item_type: &str) -> bool {
    matches!(
        item_type,
        "function_call_output"
            | "custom_tool_call_output"
            | "mcp_tool_call_output"
            | "local_shell_call_output"
            | "tool_search_output"
    )
}

fn is_client_allocated_input_item(map: &Map<String, Value>) -> bool {
    if map.get("encrypted_content").is_some_and(|v| !v.is_null())
        || map
            .get("encrypted_function_args")
            .is_some_and(|v| !v.is_null())
    {
        return false;
    }
    let item_type = map.get("type").and_then(Value::as_str).unwrap_or_default();
    if is_tool_output_item_type(item_type) {
        return true;
    }
    match item_type {
        "additional_tools" | "configuration_update" => true,
        "" | "message" => matches!(
            map.get("role").and_then(Value::as_str).unwrap_or_default(),
            "user" | "developer" | "system"
        ),
        _ => false,
    }
}

pub(super) fn extract_message_input_text(content: Option<&Value>) -> String {
    match content {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(parts)) => parts
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect(),
        _ => String::new(),
    }
}

pub(super) fn rewrite_input_element(item: &mut Value, ids: &TurnIdentity) {
    let Some(map) = item.as_object_mut() else {
        return;
    };
    if map.get("role").and_then(Value::as_str) == Some("system") {
        map.insert("role".to_string(), Value::String("developer".to_string()));
    }
    rewrite_input_item_id(map, ids);
}

fn split_client_item_id(raw: &str) -> Option<(&'static str, &str)> {
    CLIENT_ITEM_PREFIXES
        .iter()
        .find_map(|&prefix| raw.strip_prefix(prefix).map(|rest| (prefix, rest)))
}

fn recompute_client_item_uuid_v5(
    prefix: &str,
    uuid_part: &str,
    map: &Map<String, Value>,
    ids: &TurnIdentity,
) -> Option<String> {
    if ids.raw_client_thread_id.is_empty() {
        return None;
    }
    match prefix {
        "msg_" => {
            let txt = extract_message_input_text(map.get("content"));
            let expected = thread_content_uuid_v5(&ids.raw_client_thread_id, txt.as_bytes());
            uuid_part
                .eq_ignore_ascii_case(&expected)
                .then(|| thread_content_uuid_v5(&ids.thread_id, txt.as_bytes()))
        }
        "at_" => {
            let raw_tools = serde_json::to_vec(map.get("tools")?).ok()?;
            let expected = thread_content_uuid_v5(&ids.raw_client_thread_id, &raw_tools);
            uuid_part
                .eq_ignore_ascii_case(&expected)
                .then(|| thread_content_uuid_v5(&ids.thread_id, &raw_tools))
        }
        _ => None,
    }
}

fn rewrite_input_item_id(map: &mut Map<String, Value>, ids: &TurnIdentity) {
    if !is_client_allocated_input_item(map) {
        return;
    }
    if map.get("type").and_then(Value::as_str) == Some("configuration_update") {
        map.remove("id");
        return;
    }
    let Some(id_str) = map
        .get("id")
        .and_then(Value::as_str)
        .map(ToString::to_string)
    else {
        return;
    };
    let Some((prefix, uuid_part)) = split_client_item_id(&id_str) else {
        return;
    };
    let Some((_, ver)) = parse_rfc4122_uuid_bytes(uuid_part) else {
        return;
    };
    let new_uuid = match ver {
        4 => salted_uuid_v4(&ids.salt, "item", uuid_part),
        5 => recompute_client_item_uuid_v5(prefix, uuid_part, map, ids)
            .unwrap_or_else(|| salted_uuid_v5(&ids.salt, uuid_part)),
        7 => salted_entity_uuid_v7(&ids.salt, uuid_part, 0, ids.now_ms),
        _ => return,
    };
    map.insert(
        "id".to_string(),
        Value::String(format!("{prefix}{new_uuid}")),
    );
}

const MAX_ECHOED_PARAM_CHARS: usize = 64;

fn clip_echoed_param(s: &str) -> String {
    let mut chars = s.chars();
    let head: String = chars.by_ref().take(MAX_ECHOED_PARAM_CHARS).collect();
    if chars.next().is_some() {
        format!("{head}...")
    } else {
        head
    }
}

fn supported_paid_tiers_for_model(slug: &str) -> &'static [&'static str] {
    match slug {
        "gpt-6.2-sol" | "gpt-6.2-astra" | "gpt-6-astra" | "gpt-6.1-sol" => {
            &["priority", "ultrafast"]
        }
        "gpt-6.3-astra" | "gpt-6.1-terra" | "gpt-6" | "gpt-6-sol" | "gpt-6-luna" | "gpt-5.6"
        | "gpt-5.6-luna" | "codex-auto-review" => &["priority"],
        "gpt-daybreak-blue-latest" | "gpt-daybreak-red-latest" | "gpt-5" => &[],
        _ if slug.starts_with("gpt-6.3")
            || slug.starts_with("gpt-6.2")
            || slug.starts_with("gpt-6.1")
            || slug.starts_with("gpt-6-") =>
        {
            &["priority"]
        }
        _ if slug.starts_with("gpt-daybreak")
            || slug.starts_with("gpt-5-")
            || slug.starts_with("gpt-5.")
            || slug.starts_with("o1")
            || slug.starts_with("o3")
            || slug.starts_with("o4")
            || slug.starts_with("gpt-4")
            || slug.starts_with("gpt-3.5") =>
        {
            &[]
        }
        // Unknown future models inherit profGPT63 (`priority`).
        _ => &["priority"],
    }
}

fn describe_service_tiers(paid_tiers: &[&str]) -> String {
    let mut names = Vec::with_capacity(paid_tiers.len() + 1);
    for &tier in paid_tiers {
        if tier == "priority" {
            names.push("priority (fast)");
        } else {
            names.push(tier);
        }
    }
    names.push("flex");
    names.join(", ")
}

pub(super) fn resolve_service_tier(
    raw: Option<Value>,
    model: &str,
    is_guardian: bool,
) -> Result<&'static str, String> {
    let Some(val) = raw else {
        return Ok("");
    };
    if is_guardian || val.is_null() {
        return Ok("");
    }
    let Some(raw_str) = val.as_str() else {
        return Err("Invalid type for 'service_tier': expected a string.".to_string());
    };
    let requested = raw_str.trim();
    let lower = requested.to_ascii_lowercase();
    let candidate = match lower.as_str() {
        "" | "default" | "auto" => return Ok(""),
        "flex" => return Ok("flex"),
        "fast" | "priority" => "priority",
        "ultrafast" => "ultrafast",
        other => other,
    };
    let slug = canonical_model_slug(model);
    let paid_tiers = supported_paid_tiers_for_model(&slug);
    if candidate == "priority" && paid_tiers.contains(&"priority") {
        return Ok("priority");
    }
    if candidate == "ultrafast" && paid_tiers.contains(&"ultrafast") {
        return Ok("ultrafast");
    }
    Err(format!(
        "Model '{}' does not support service_tier '{}'. Supported service tiers: {}.",
        clip_echoed_param(model),
        clip_echoed_param(requested),
        describe_service_tiers(paid_tiers)
    ))
}

fn canonical_model_slug(model: &str) -> String {
    let lower = model.trim().to_ascii_lowercase();
    lower
        .rsplit('/')
        .next()
        .unwrap_or(&lower)
        .trim()
        .to_string()
}

fn default_reasoning_effort_for_model(model: &str) -> &'static str {
    let slug = canonical_model_slug(model);
    match slug.as_str() {
        "gpt-6.3-astra"
        | "gpt-6.2-sol"
        | "gpt-6.2-astra"
        | "gpt-6.1-sol"
        | "gpt-6.1-terra"
        | "gpt-6-astra"
        | "gpt-daybreak-blue-latest" => "low",
        "gpt-6"
        | "gpt-6-sol"
        | "gpt-6-luna"
        | "gpt-5.6"
        | "gpt-5.6-luna"
        | "codex-auto-review"
        | "gpt-daybreak-red-latest" => "medium",
        _ if slug.starts_with("gpt-6") => "low",
        _ => "medium",
    }
}

fn model_uses_responses_lite(model: &str) -> bool {
    let slug = canonical_model_slug(model);
    slug.starts_with("gpt-6")
        || slug.starts_with("gpt-5.6")
        || slug.starts_with("gpt-daybreak")
        || slug == "codex-auto-review"
}

fn model_supports_persistent_effort(model: &str) -> bool {
    canonical_model_slug(model).starts_with("gpt-6.3")
}

fn model_supports_verbosity(model: &str) -> bool {
    let slug = canonical_model_slug(model);
    slug.starts_with("gpt-6")
        || slug.starts_with("gpt-5")
        || slug.starts_with("gpt-daybreak")
        || slug.contains("codex")
        || slug.starts_with("o1")
        || slug.starts_with("o3")
        || slug.starts_with("o4")
}

fn normalize_reasoning_effort_str(raw: &str, model: &str) -> String {
    let lower = raw.trim().to_ascii_lowercase();
    if lower == "minimal" && model_uses_responses_lite(model) {
        return "low".to_string();
    }
    match lower.as_str() {
        "none" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max" => lower,
        "persistent" | "disabled" if model_supports_persistent_effort(model) => {
            "disabled".to_string()
        }
        _ => default_reasoning_effort_for_model(model).to_string(),
    }
}

fn resolve_object_effort(
    in_map: &Map<String, Value>,
    model: &str,
    out: &mut Map<String, Value>,
) -> String {
    let Some(ef) = in_map.get("effort") else {
        return String::new();
    };
    match ef {
        Value::String(s) if !s.trim().is_empty() => {
            let norm = normalize_reasoning_effort_str(s, model);
            out.insert("effort".to_string(), Value::String(norm.clone()));
            norm
        }
        Value::Number(n) if n.as_u64().is_some_and(|u| u > 0) => {
            let u = n.as_u64().unwrap();
            out.insert("effort".to_string(), Value::Number(u.into()));
            u.to_string()
        }
        Value::Null => String::new(),
        _ => {
            let fb = default_reasoning_effort_for_model(model).to_string();
            out.insert("effort".to_string(), Value::String(fb.clone()));
            fb
        }
    }
}

fn resolve_object_summary(
    in_map: &Map<String, Value>,
    eff_str: &str,
    has_codex_turn_metadata: bool,
    out: &mut Map<String, Value>,
) -> String {
    let is_none = eff_str.eq_ignore_ascii_case("none");
    if let Some(sm) = in_map.get("summary").filter(|v| !v.is_null()) {
        let norm = sm.as_str().map(|s| s.trim().to_ascii_lowercase());
        return match norm.as_deref() {
            Some("none") => String::new(),
            Some(s @ ("auto" | "concise" | "detailed")) => {
                out.insert("summary".to_string(), Value::String(s.to_string()));
                s.to_string()
            }
            _ if !is_none => {
                out.insert("summary".to_string(), Value::String("auto".to_string()));
                "auto".to_string()
            }
            _ => String::new(),
        };
    }

    let raw_was_persistent = in_map
        .get("effort")
        .and_then(Value::as_str)
        .is_some_and(|s| s.trim().eq_ignore_ascii_case("persistent"));
    let explicit_codex_omit =
        has_codex_turn_metadata && !in_map.contains_key("summary") && !raw_was_persistent;
    if !explicit_codex_omit && !eff_str.is_empty() && !is_none {
        out.insert("summary".to_string(), Value::String("auto".to_string()));
        return "auto".to_string();
    }
    String::new()
}

pub(super) fn sanitize_reasoning_value(
    raw: Option<Value>,
    model: &str,
    allow_all_turns: bool,
    has_codex_turn_metadata: bool,
) -> SanitizedReasoning {
    let Some(val) = raw else {
        return SanitizedReasoning::default();
    };
    if val.is_null() {
        return SanitizedReasoning::null();
    }
    let Some(in_map) = val.as_object() else {
        let fb = match val.as_str() {
            Some(s) if !s.trim().is_empty() => normalize_reasoning_effort_str(s, model),
            _ => default_reasoning_effort_for_model(model).to_string(),
        };
        let mut rebuilt = Map::new();
        rebuilt.insert("effort".to_string(), Value::String(fb.clone()));
        let summary = if fb != "none" {
            rebuilt.insert("summary".to_string(), Value::String("auto".to_string()));
            "auto".to_string()
        } else {
            String::new()
        };
        return SanitizedReasoning {
            value: Some(Value::Object(rebuilt)),
            effort: fb,
            summary,
        };
    };

    let mut out = Map::new();
    let eff_str = resolve_object_effort(in_map, model, &mut out);
    let summary_str = resolve_object_summary(in_map, &eff_str, has_codex_turn_metadata, &mut out);

    if let Some(cx) = in_map.get("context").and_then(Value::as_str) {
        match cx.trim().to_ascii_lowercase().as_str() {
            c @ ("auto" | "current_turn") => {
                out.insert("context".to_string(), Value::String(c.to_string()));
            }
            "all_turns" if allow_all_turns => {
                out.insert(
                    "context".to_string(),
                    Value::String("all_turns".to_string()),
                );
            }
            _ => {}
        }
    }

    if out.is_empty() {
        SanitizedReasoning::null()
    } else {
        SanitizedReasoning {
            value: Some(Value::Object(out)),
            effort: eff_str,
            summary: summary_str,
        }
    }
}

fn sanitize_json_schema_format(fmt: &Map<String, Value>) -> Option<Value> {
    let schema = fmt.get("schema").filter(|v| v.is_object())?;
    let name = fmt
        .get("name")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|n| !n.is_empty())?;
    let strict = fmt.get("strict").and_then(Value::as_bool).unwrap_or(false);
    let mut clean_fmt = Map::new();
    clean_fmt.insert("type".to_string(), Value::String("json_schema".to_string()));
    clean_fmt.insert("strict".to_string(), Value::Bool(strict));
    clean_fmt.insert("schema".to_string(), schema.clone());
    clean_fmt.insert("name".to_string(), Value::String(name.to_string()));
    if let Some(desc) = fmt
        .get("description")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|d| !d.is_empty())
    {
        clean_fmt.insert("description".to_string(), Value::String(desc.to_string()));
    }
    Some(Value::Object(clean_fmt))
}

pub(super) fn sanitize_text_controls_value(raw: Option<Value>, model: &str) -> Option<Value> {
    let Value::Object(in_map) = raw? else {
        return None;
    };
    let mut out = Map::new();
    if model_supports_verbosity(model) {
        if let Some(v) = in_map
            .get("verbosity")
            .and_then(Value::as_str)
            .map(|s| s.trim().to_ascii_lowercase())
            .filter(|s| matches!(s.as_str(), "low" | "medium" | "high"))
        {
            out.insert("verbosity".to_string(), Value::String(v));
        }
    }
    if let Some(Value::Object(fmt)) = in_map.get("format") {
        let clean = match fmt.get("type").and_then(Value::as_str).map(str::trim) {
            Some("text") => Some(json!({ "type": "text" })),
            Some("json_object") => Some(json!({ "type": "json_object" })),
            Some("json_schema") => sanitize_json_schema_format(fmt),
            _ => None,
        };
        if let Some(val) = clean {
            out.insert("format".to_string(), val);
        }
    }
    (!out.is_empty()).then_some(Value::Object(out))
}

pub(super) fn is_valid_encrypted_content_include_item(s: &str) -> bool {
    let Some(prefix) = s.strip_suffix(".encrypted_content") else {
        return false;
    };
    !prefix.is_empty()
        && !prefix.starts_with('.')
        && !prefix.ends_with('.')
        && !prefix.contains("..")
        && prefix
            .bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'.')
}
