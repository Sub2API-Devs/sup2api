use std::time::{SystemTime, UNIX_EPOCH};

use aws_lc_rs::digest::{digest, SHA1_FOR_LEGACY_USE_ONLY, SHA256};
use bytes::Bytes;
use serde_json::{json, Value};
use url::Url;

use crate::account_scope::hex_encode;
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
    /// Turn of the conversation, counted from "1".
    pub turn_idx: Option<&'a str>,
    pub req_id: Option<&'a str>,
    pub model_override: Option<&'a str>,
}

/// Builds the headers of `xai-org/grok-build` 1.0.45 in the order of its `SamplingClient`.
/// `x-xai-token-auth` and `x-authenticateresponse` are only sent to
/// `cli-chat-proxy.grok.com`; the other `x-grok-*` headers go to every upstream.
pub fn build_grok_headers(
    target_url: &str,
    id: &RequestIdentity<'_>,
    accept: &str,
    content_type: Option<&str>,
) -> Vec<(String, String)> {
    let ver = resolve_client_version(id.client_version);
    let ident = resolve_client_identifier(id.client_identifier);
    let ua = resolve_user_agent(id.user_agent, &ident, &ver);
    let bearer = format!("Bearer {}", id.access_token.trim());
    let cli_proxy = is_cli_proxy_url(target_url);
    let group_id = id.conv_id.map(derive_conversation_group_id);

    [
        ("content-type", content_type),
        ("user-agent", Some(ua.as_str())),
        ("x-xai-token-auth", cli_proxy.then_some(DEFAULT_TOKEN_AUTH)),
        (
            "x-authenticateresponse",
            cli_proxy.then_some(DEFAULT_AUTHENTICATE_RESPONSE),
        ),
        ("x-grok-client-mode", Some(DEFAULT_CLIENT_MODE)),
        ("x-grok-client-version", Some(ver.as_str())),
        ("x-grok-user-id", id.user_id),
        ("x-grok-conv-group-id", group_id.as_deref()),
        ("x-grok-client-identifier", Some(ident.as_str())),
        ("authorization", Some(bearer.as_str())),
        ("x-grok-conv-id", id.conv_id),
        ("x-grok-req-id", id.req_id),
        ("x-grok-model-override", id.model_override),
        ("x-grok-session-id", id.session_id),
        ("x-grok-agent-id", id.agent_id),
        ("x-grok-turn-idx", id.turn_idx),
        ("accept", Some(accept)),
    ]
    .into_iter()
    .filter_map(|(name, value)| {
        let value = value.map(str::trim).filter(|v| !v.is_empty())?;
        Some((name.to_string(), value.to_string()))
    })
    .collect()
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

/// RFC 9562 UUIDv7: 48-bit Unix milliseconds followed by random bits.
pub fn new_uuid_v7() -> String {
    let millis = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_millis() as u64);
    let mut b = [0u8; 16];
    let _ = getrandom::fill(&mut b[6..]);
    b[..6].copy_from_slice(&millis.to_be_bytes()[2..]);
    format_uuid_bytes(b, 7)
}

/// RFC 9562 UUIDv5 of `seed` in `NAMESPACE_OID`.
pub fn new_uuid_v5_oid(seed: &[u8]) -> String {
    const NAMESPACE_OID: [u8; 16] = [
        0x6b, 0xa7, 0xb8, 0x12, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30,
        0xc8,
    ];
    let sum = digest(
        &SHA1_FOR_LEGACY_USE_ONLY,
        &[NAMESPACE_OID.as_slice(), seed].concat(),
    );
    let mut b = [0u8; 16];
    b.copy_from_slice(&sum.as_ref()[..16]);
    format_uuid_bytes(b, 5)
}

/// Agent ID of `seed`, shaped like the official one: UUIDv5 of a hex machine hash
/// (`xai-grok-telemetry/src/id.rs`).
pub fn derive_agent_id_v5(seed: &[u8]) -> String {
    new_uuid_v5_oid(hex_encode(digest(&SHA256, seed).as_ref()).as_bytes())
}

/// ID that a root conversation shares with its sub-agents, derived like in the official
/// client. Empty for an empty `conv_id`.
pub fn derive_conversation_group_id(conv_id: &str) -> String {
    let conv_id = conv_id.trim();
    if conv_id.is_empty() {
        return String::new();
    }
    new_uuid_v5_oid(format!("xai:grok-build:conversation-group:{conv_id}").as_bytes())
}

pub fn new_agent_id_v5() -> String {
    let mut seed = [0u8; 32];
    let _ = getrandom::fill(&mut seed);
    derive_agent_id_v5(&seed)
}

/// Returns `raw` as a lowercase UUID if it is one of RFC variant, whatever its version.
pub fn parse_standard_uuid(raw: &str) -> Option<String> {
    let id = raw.trim().to_ascii_lowercase();
    let well_formed = id.len() == 36
        && id.bytes().enumerate().all(|(i, c)| match i {
            8 | 13 | 18 | 23 => c == b'-',
            14 => matches!(c, b'1'..=b'8'),
            19 => matches!(c, b'8' | b'9' | b'a' | b'b'),
            _ => c.is_ascii_hexdigit(),
        });
    well_formed.then_some(id)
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
    fn builds_sampling_headers_in_the_official_order() {
        let id = RequestIdentity {
            access_token: "tok-123",
            client_version: None,
            client_identifier: None,
            user_agent: Some("grok-shell/1.0.45 (linux; x86_64)"),
            user_id: Some("u-1"),
            conv_id: Some("c-1"),
            session_id: Some("c-1"),
            agent_id: Some("a-1"),
            turn_idx: Some("1"),
            req_id: Some("r-1"),
            model_override: Some("grok-4.6"),
        };
        let build =
            |url: &str| build_grok_headers(url, &id, "text/event-stream", Some("application/json"));
        let c_1_group = derive_conversation_group_id("c-1");
        let want: Vec<(String, String)> = [
            ("content-type", "application/json"),
            ("user-agent", "grok-shell/1.0.45 (linux; x86_64)"),
            ("x-xai-token-auth", "xai-grok-cli"),
            ("x-authenticateresponse", "authenticate-response"),
            ("x-grok-client-mode", "interactive"),
            ("x-grok-client-version", "1.0.45"),
            ("x-grok-user-id", "u-1"),
            ("x-grok-conv-group-id", c_1_group.as_str()),
            ("x-grok-client-identifier", "grok-shell"),
            ("authorization", "Bearer tok-123"),
            ("x-grok-conv-id", "c-1"),
            ("x-grok-req-id", "r-1"),
            ("x-grok-model-override", "grok-4.6"),
            ("x-grok-session-id", "c-1"),
            ("x-grok-agent-id", "a-1"),
            ("x-grok-turn-idx", "1"),
            ("accept", "text/event-stream"),
        ]
        .map(|(k, v)| (k.to_string(), v.to_string()))
        .to_vec();
        assert_eq!(build("https://cli-chat-proxy.grok.com/v1/responses"), want);

        // The API host gets the same headers, without the two of the CLI proxy.
        let mut api_want = want;
        api_want.retain(|(k, _)| k != "x-xai-token-auth" && k != "x-authenticateresponse");
        assert_eq!(build("https://api.x.ai/v1/responses"), api_want);

        // Requests outside of a conversation have no group either.
        let id = RequestIdentity {
            conv_id: None,
            ..id
        };
        let headers = build_grok_headers("https://api.x.ai/v1/models", &id, "*/*", None);
        assert!(!headers.iter().any(|(k, _)| k == "x-grok-conv-group-id"));
    }

    #[test]
    fn conversation_group_id_matches_the_official_test_vector() {
        assert_eq!(
            derive_conversation_group_id("root-session-123"),
            "111fc242-925b-5a7d-826e-2974daad239f"
        );
        assert_eq!(derive_conversation_group_id(" "), "");
    }

    #[test]
    fn uuid_v5_matches_the_reference_value() {
        // Python: uuid.uuid5(uuid.NAMESPACE_OID, "python.org")
        assert_eq!(
            new_uuid_v5_oid(b"python.org"),
            "cd5d0bff-2444-5d26-ab53-4f7db1cb733d"
        );
        let a = new_agent_id_v5();
        assert_eq!(parse_standard_uuid(&a).as_deref(), Some(a.as_str()));
        assert_eq!(&a[14..15], "5");
        assert_ne!(a, new_agent_id_v5());
        assert_eq!(derive_agent_id_v5(b"x"), derive_agent_id_v5(b"x"));
    }

    #[test]
    fn uuid_v7_starts_with_the_current_milliseconds() {
        let now = || {
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_millis() as u64
        };
        let before = now();
        let id = new_uuid_v7();
        let after = now();
        assert_eq!(parse_standard_uuid(&id).as_deref(), Some(id.as_str()));
        assert_eq!(&id[14..15], "7");
        let stamp = u64::from_str_radix(&id.replace('-', "")[..12], 16).unwrap();
        assert!((before..=after).contains(&stamp));
        assert_ne!(id, new_uuid_v7());
    }

    #[test]
    fn standard_uuids_of_any_version_are_accepted() {
        for ok in [
            "550e8400-e29b-41d4-a716-446655440000",
            " 886313E1-3B8A-5372-9B90-0C9AEE199E5D\n",
        ] {
            assert_eq!(parse_standard_uuid(ok), Some(ok.trim().to_lowercase()));
        }
        for bad in [
            "",
            "agent",
            "550e8400e29b41d4a716446655440000",
            "550e8400-e29b-01d4-a716-446655440000",
            "550e8400-e29b-41d4-c716-446655440000",
            "550e8400-e29b-41d4-a716-44665544000g",
        ] {
            assert_eq!(parse_standard_uuid(bad), None, "{bad:?}");
        }
    }

    #[test]
    fn extracts_text_from_sse_deltas() {
        let sse = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"pon\"}\n\n\
                   data: {\"type\":\"response.output_text.delta\",\"delta\":\"g\"}\n\n\
                   data: [DONE]\n";
        assert_eq!(extract_text_from_responses_sse(sse), "pong");
    }
}
