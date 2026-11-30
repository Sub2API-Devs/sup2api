use bytes::Bytes;
use ring::digest::{digest, SHA256};
use serde_json::{json, Value};
use url::Url;

use crate::env_info::{
    resolve_client_identifier, resolve_client_version, resolve_user_agent,
    DEFAULT_AUTHENTICATE_RESPONSE, DEFAULT_CLIENT_MODE, DEFAULT_TOKEN_AUTH,
};

pub const DEFAULT_CLI_BASE_URL: &str = "https://cli-chat-proxy.grok.com/v1";
pub const DEFAULT_API_BASE_URL: &str = "https://api.x.ai/v1";
pub const DEFAULT_RESPONSES_MODEL: &str = "grok-4.6";

pub fn is_cli_proxy_url(raw: &str) -> bool {
    Url::parse(raw)
        .ok()
        .and_then(|u| {
            u.host_str()
                .map(|h| h.eq_ignore_ascii_case("cli-chat-proxy.grok.com"))
        })
        .unwrap_or(false)
}

pub fn build_endpoint_url(base_url: &str, path: &str) -> String {
    let base = base_url.trim().trim_end_matches('/');
    let rel = path.trim_start_matches('/');
    if base.ends_with("/v1") && rel.starts_with("v1/") {
        format!("{base}/{}", rel.trim_start_matches("v1/"))
    } else {
        format!("{base}/{rel}")
    }
}

pub struct RequestIdentity<'a> {
    pub access_token: &'a str,
    pub client_version: Option<&'a str>,
    pub client_identifier: Option<&'a str>,
    pub user_agent: Option<&'a str>,
    pub user_id: Option<&'a str>,
    pub conv_id: Option<&'a str>,
    pub session_id: Option<&'a str>,
    pub agent_id: Option<&'a str>,
    pub req_id: Option<&'a str>,
    pub model_override: Option<&'a str>,
}

/// Builds official `xai-org/grok-build` v1.0.45 headers.
/// `X-XAI-Token-Auth` and `x-authenticateresponse` are stamped exclusively toward
/// `cli-chat-proxy.grok.com`, while `x-grok-client-*` headers identify the client
/// across both `cli-chat-proxy.grok.com` and `api.x.ai`.
pub fn build_grok_headers(
    target_url: &str,
    id: &RequestIdentity<'_>,
    accept: &str,
    content_type: Option<&str>,
) -> Vec<(String, String)> {
    let ver = resolve_client_version(id.client_version);
    let ident = resolve_client_identifier(id.client_identifier);
    let ua = resolve_user_agent(id.user_agent, &ident, &ver);
    let cli_proxy = is_cli_proxy_url(target_url);

    let mut headers = vec![
        (
            "Authorization".to_string(),
            format!("Bearer {}", id.access_token.trim()),
        ),
        ("User-Agent".to_string(), ua),
    ];
    if !accept.trim().is_empty() {
        headers.push(("Accept".to_string(), accept.trim().to_string()));
    }
    if let Some(ct) = content_type.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("Content-Type".to_string(), ct.to_string()));
    }
    if cli_proxy {
        headers.push((
            "x-authenticateresponse".to_string(),
            DEFAULT_AUTHENTICATE_RESPONSE.to_string(),
        ));
        headers.push((
            "X-XAI-Token-Auth".to_string(),
            DEFAULT_TOKEN_AUTH.to_string(),
        ));
    }
    headers.push(("x-grok-client-version".to_string(), ver));
    headers.push(("x-grok-client-identifier".to_string(), ident));
    headers.push((
        "x-grok-client-mode".to_string(),
        DEFAULT_CLIENT_MODE.to_string(),
    ));
    if let Some(uid) = id.user_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-user-id".to_string(), uid.to_string()));
    }
    if let Some(cid) = id.conv_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-conv-id".to_string(), cid.to_string()));
    }
    if let Some(sid) = id.session_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-session-id".to_string(), sid.to_string()));
    }
    if let Some(aid) = id.agent_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-agent-id".to_string(), aid.to_string()));
    }
    if let Some(rid) = id.req_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-req-id".to_string(), rid.to_string()));
    }
    if cli_proxy {
        if let Some(model) = id.model_override.map(str::trim).filter(|s| !s.is_empty()) {
            headers.push(("x-grok-model-override".to_string(), model.to_string()));
        }
    }
    headers
}

pub fn format_uuid_bytes(mut b: [u8; 16], version_nibble: u8) -> String {
    b[6] = (b[6] & 0x0f) | (version_nibble << 4);
    b[8] = (b[8] & 0x3f) | 0x80;
    format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7],
        b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]
    )
}

pub fn random_uuid_v4() -> String {
    let mut b = [0u8; 16];
    let _ = getrandom::fill(&mut b);
    format_uuid_bytes(b, 4)
}

/// Derives a deterministic UUIDv4 (`x-grok-session-id` or `x-grok-agent-id`)
/// scoped strictly to the account identity (never to any inbound gateway API key).
pub fn derive_account_uuid_v4(account_scope: &str, kind: &str) -> String {
    let sum = digest(
        &SHA256,
        format!("sub2api-grok-{kind}:{account_scope}").as_bytes(),
    );
    let mut b = [0u8; 16];
    b.copy_from_slice(&sum.as_ref()[..16]);
    format_uuid_bytes(b, 4)
}

pub fn derive_conv_id(scope: &str, body: &[u8]) -> String {
    let mut seed = format!("sub2api-grok-conv:{scope}");
    if let Ok(val) = serde_json::from_slice::<Value>(body) {
        for field in [
            "prompt_cache_key",
            "previous_response_id",
            "conversation_id",
        ] {
            if let Some(s) = val
                .get(field)
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                seed = format!("sub2api-grok-conv:{scope}:{field}:{s}");
                break;
            }
        }
    }
    let sum = digest(&SHA256, seed.as_bytes());
    let mut b = [0u8; 16];
    b.copy_from_slice(&sum.as_ref()[..16]);
    format_uuid_bytes(b, 5)
}

/// Ensures ZDR-compliant `"store": false` default and (on `cli-chat-proxy.grok.com`)
/// `"include": ["reasoning.encrypted_content"]` on `/responses` JSON bodies,
/// returning the normalized body and extracted `model` name.
pub fn normalize_responses_body(body: Bytes, cli_proxy: bool) -> (Bytes, Option<String>) {
    let Ok(mut val) = serde_json::from_slice::<Value>(&body) else {
        return (body, None);
    };
    let Some(obj) = val.as_object_mut() else {
        return (body, None);
    };
    let model = obj
        .get("model")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string);
    let mut mutated = false;
    if !obj.contains_key("store") {
        obj.insert("store".to_string(), Value::Bool(false));
        mutated = true;
    }
    if cli_proxy {
        const ENC_ITEM: &str = "reasoning.encrypted_content";
        match obj.get_mut("include") {
            None | Some(Value::Null) => {
                obj.insert("include".to_string(), json!([ENC_ITEM]));
                mutated = true;
            }
            Some(Value::Array(arr)) if !arr.iter().any(|v| v.as_str() == Some(ENC_ITEM)) => {
                arr.push(Value::String(ENC_ITEM.to_string()));
                mutated = true;
            }
            _ => {}
        }
    }
    if mutated {
        if let Ok(encoded) = serde_json::to_vec(&val) {
            return (Bytes::from(encoded), model);
        }
    }
    (body, model)
}

pub fn build_responses_test_body(model: Option<&str>, prompt: &str) -> Value {
    let m = model
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_RESPONSES_MODEL);
    json!({
        "model": m,
        "input": [
            {
                "role": "user",
                "content": [
                    { "type": "input_text", "text": prompt }
                ]
            }
        ],
        "include": ["reasoning.encrypted_content"],
        "stream": true,
        "store": false
    })
}

fn extract_completed_output_text(val: &Value) -> String {
    let Some(items) = val.pointer("/response/output").and_then(Value::as_array) else {
        return String::new();
    };
    items
        .iter()
        .filter_map(|item| item.get("content").and_then(Value::as_array))
        .flatten()
        .filter_map(|part| part.get("text").and_then(Value::as_str))
        .collect()
}

/// Extracts assistant text deltas from an OpenAI/xAI Responses SSE payload.
pub fn extract_text_from_responses_sse(raw: &str) -> String {
    let mut out = String::new();
    for line in raw.lines() {
        let Some(data) = line.trim().strip_prefix("data:") else {
            continue;
        };
        let data = data.trim();
        if data.is_empty() || data == "[DONE]" {
            continue;
        }
        let Ok(val) = serde_json::from_str::<Value>(data) else {
            continue;
        };
        match val.get("type").and_then(Value::as_str).unwrap_or_default() {
            "response.output_text.delta" => {
                if let Some(delta) = val.get("delta").and_then(Value::as_str) {
                    out.push_str(delta);
                }
            }
            "response.completed" if out.is_empty() => {
                out.push_str(&extract_completed_output_text(&val));
            }
            _ => {}
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn builds_cli_proxy_headers_for_oauth() {
        let sid = derive_account_uuid_v4("user:u-1", "session");
        let aid = derive_account_uuid_v4("user:u-1", "agent");
        let sid_other = derive_account_uuid_v4("user:u-2", "session");
        assert_ne!(sid, aid);
        assert_ne!(sid, sid_other);
        assert_eq!(sid.len(), 36);
        assert_eq!(&sid[14..15], "4");

        let id = RequestIdentity {
            access_token: "tok-123",
            client_version: None,
            client_identifier: None,
            user_agent: None,
            user_id: Some("u-1"),
            conv_id: Some("c-1"),
            session_id: Some(&sid),
            agent_id: Some(&aid),
            req_id: Some("r-1"),
            model_override: Some("grok-4.6"),
        };
        let h = build_grok_headers(
            "https://cli-chat-proxy.grok.com/v1/responses",
            &id,
            "text/event-stream",
            Some("application/json"),
        );
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-authenticateresponse" && v == "authenticate-response"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "X-XAI-Token-Auth" && v == "xai-grok-cli"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-client-version" && v == "1.0.45"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-client-identifier" && v == "grok-shell"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-client-mode" && v == "interactive"));
        assert!(h.iter().any(|(k, v)| k == "x-grok-conv-id" && v == "c-1"));
        assert!(h.iter().any(|(k, v)| k == "x-grok-session-id" && v == &sid));
        assert!(h.iter().any(|(k, v)| k == "x-grok-agent-id" && v == &aid));
        assert!(h.iter().any(|(k, v)| k == "x-grok-req-id" && v == "r-1"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-model-override" && v == "grok-4.6"));

        let api_h = build_grok_headers(
            "https://api.x.ai/v1/responses",
            &id,
            "text/event-stream",
            Some("application/json"),
        );
        assert!(!api_h.iter().any(|(k, _)| k == "x-authenticateresponse"
            || k == "X-XAI-Token-Auth"
            || k == "x-grok-model-override"));
    }

    #[test]
    fn extracts_text_from_sse_deltas() {
        let sse = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"pon\"}\n\n\
                   data: {\"type\":\"response.output_text.delta\",\"delta\":\"g\"}\n\n\
                   data: [DONE]\n";
        assert_eq!(extract_text_from_responses_sse(sse), "pong");
    }
}
