use serde_json::{json, Value};
use url::Url;

use crate::env_info::{
    resolve_client_identifier, resolve_client_version, resolve_user_agent, DEFAULT_CLIENT_MODE,
    DEFAULT_TOKEN_AUTH,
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
    pub is_oauth: bool,
    pub client_version: Option<&'a str>,
    pub client_identifier: Option<&'a str>,
    pub user_agent: Option<&'a str>,
    pub user_id: Option<&'a str>,
    pub conv_id: Option<&'a str>,
}

/// Builds official `xai-org/grok-build` v1.0.45 headers.
/// CLI identity headers (`X-XAI-Token-Auth`, `x-grok-client-version`,
/// `x-grok-client-identifier`, `x-grok-client-mode`) are always stamped toward
/// `cli-chat-proxy.grok.com` or OAuth requests, and never leak foreign client UAs.
pub fn build_grok_headers(
    target_url: &str,
    id: &RequestIdentity<'_>,
    accept: &str,
    content_type: Option<&str>,
) -> Vec<(String, String)> {
    let ver = resolve_client_version(id.client_version);
    let ident = resolve_client_identifier(id.client_identifier);
    let ua = resolve_user_agent(id.user_agent, &ident, &ver);

    let mut headers = vec![
        (
            "Authorization".to_string(),
            format!("Bearer {}", id.access_token.trim()),
        ),
        ("Accept".to_string(), accept.to_string()),
        ("User-Agent".to_string(), ua),
    ];
    if let Some(ct) = content_type.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("Content-Type".to_string(), ct.to_string()));
    }
    if id.is_oauth || is_cli_proxy_url(target_url) {
        headers.push((
            "X-XAI-Token-Auth".to_string(),
            DEFAULT_TOKEN_AUTH.to_string(),
        ));
        headers.push(("x-grok-client-version".to_string(), ver));
        headers.push(("x-grok-client-identifier".to_string(), ident));
        headers.push((
            "x-grok-client-mode".to_string(),
            DEFAULT_CLIENT_MODE.to_string(),
        ));
    }
    if let Some(uid) = id.user_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-user-id".to_string(), uid.to_string()));
    }
    if let Some(cid) = id.conv_id.map(str::trim).filter(|s| !s.is_empty()) {
        headers.push(("x-grok-conv-id".to_string(), cid.to_string()));
    }
    headers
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
        "stream": true,
        "store": false
    })
}

/// Extracts assistant text deltas from an OpenAI/xAI Responses SSE payload.
pub fn extract_text_from_responses_sse(raw: &str) -> String {
    let mut out = String::new();
    for line in raw.lines() {
        let trimmed = line.trim();
        let Some(data) = trimmed.strip_prefix("data:") else {
            continue;
        };
        let data = data.trim();
        if data.is_empty() || data == "[DONE]" {
            continue;
        }
        let Ok(val) = serde_json::from_str::<Value>(data) else {
            continue;
        };
        let typ = val.get("type").and_then(Value::as_str).unwrap_or_default();
        if typ == "response.output_text.delta" {
            if let Some(delta) = val.get("delta").and_then(Value::as_str) {
                out.push_str(delta);
            }
        } else if typ == "response.completed" && out.is_empty() {
            if let Some(items) = val.pointer("/response/output").and_then(Value::as_array) {
                for item in items {
                    if let Some(parts) = item.get("content").and_then(Value::as_array) {
                        for part in parts {
                            if let Some(t) = part.get("text").and_then(Value::as_str) {
                                out.push_str(t);
                            }
                        }
                    }
                }
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn builds_cli_proxy_headers_for_oauth() {
        let id = RequestIdentity {
            access_token: "tok-123",
            is_oauth: true,
            client_version: None,
            client_identifier: None,
            user_agent: None,
            user_id: Some("u-1"),
            conv_id: Some("c-1"),
        };
        let h = build_grok_headers(
            "https://cli-chat-proxy.grok.com/v1/responses",
            &id,
            "text/event-stream",
            Some("application/json"),
        );
        assert!(h
            .iter()
            .any(|(k, v)| k == "X-XAI-Token-Auth" && v == "xai-grok-cli"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-client-version" && v == "1.0.45"));
        assert!(h
            .iter()
            .any(|(k, v)| k == "x-grok-client-identifier" && v == "grok-shell"));
        assert!(h.iter().any(|(k, v)| k == "x-grok-conv-id" && v == "c-1"));
    }

    #[test]
    fn extracts_text_from_sse_deltas() {
        let sse = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"pon\"}\n\n\
                   data: {\"type\":\"response.output_text.delta\",\"delta\":\"g\"}\n\n\
                   data: [DONE]\n";
        assert_eq!(extract_text_from_responses_sse(sse), "pong");
    }
}
