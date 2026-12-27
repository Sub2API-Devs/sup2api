//! Pure stateless `client_metadata` shuffling (`HashMap` random key order matching
//! `codex-rs`) and zero-DOM surgical byte splicing shared by HTTP and WebSocket transports.

use std::collections::HashMap;

use serde_json::{Map, Value};

use crate::header_order::TURN_STATE_HEADER;
use crate::json_scan::{scan_top_level_json_object, TopLevelJsonScan};

pub const OBS_CTX_METADATA_KEY: &str = "__sub2api_obs_ctx";
pub(crate) const TURN_STATE_KEY: &str = TURN_STATE_HEADER;
pub(crate) const STREAM_REQUEST_START_MS_KEY: &str = "x-codex-ws-stream-request-start-ms";

/// Keys that follow `client_metadata` in `ResponseCreateWsRequest`.
const AFTER_CLIENT_METADATA: &[&str] = &["access_programs", "request_country"];

const STRIPPED_TRACE_METADATA_KEYS: &[&str] = &[
    "traceparent",
    "tracestate",
    "baggage",
    "ws_request_header_traceparent",
    "ws_request_header_tracestate",
    "ws_request_header_baggage",
    "ws_request_header_oai_client_session",
];

fn is_stripped_trace_metadata_key(key: &str) -> bool {
    let trimmed = key.trim();
    STRIPPED_TRACE_METADATA_KEYS
        .iter()
        .any(|blocked| trimmed.eq_ignore_ascii_case(blocked))
}

fn is_ws_only_client_metadata_key(key: &str) -> bool {
    let trimmed = key.trim();
    trimmed.eq_ignore_ascii_case(OBS_CTX_METADATA_KEY)
        || trimmed.eq_ignore_ascii_case(TURN_STATE_KEY)
        || trimmed.eq_ignore_ascii_case(STREAM_REQUEST_START_MS_KEY)
}

fn filter_http_client_metadata(cm: &Map<String, Value>) -> HashMap<String, String> {
    let mut map: HashMap<String, String> = HashMap::with_capacity(cm.len());
    for (k, v) in cm {
        if is_ws_only_client_metadata_key(k) || is_stripped_trace_metadata_key(k) {
            continue;
        }
        let s = match v {
            Value::String(s) => s.clone(),
            Value::Null => continue,
            other => other.to_string(),
        };
        map.insert(k.clone(), s);
    }
    map
}

pub(crate) fn splice_ws_client_metadata(
    text: &str,
    scan: &TopLevelJsonScan,
    shuffled_cm: &str,
) -> String {
    if let Some((cm_s, cm_e)) = scan.client_metadata_span {
        let mut out = String::with_capacity(text.len() - (cm_e - cm_s) + shuffled_cm.len());
        out.push_str(&text[..cm_s]);
        out.push_str(shuffled_cm);
        out.push_str(&text[cm_e..]);
        return out;
    }
    if let Some(ins_pos) = scan.insert_before_after_cm_pos {
        let mut out = String::with_capacity(text.len() + shuffled_cm.len() + 20);
        out.push_str(&text[..ins_pos]);
        out.push_str("\"client_metadata\":");
        out.push_str(shuffled_cm);
        out.push(',');
        out.push_str(&text[ins_pos..]);
        return out;
    }
    let close = scan.close_brace_pos;
    let mut out = String::with_capacity(text.len() + shuffled_cm.len() + 20);
    out.push_str(&text[..close]);
    if scan.member_count > 0 {
        out.push(',');
    }
    out.push_str("\"client_metadata\":");
    out.push_str(shuffled_cm);
    out.push_str(&text[close..]);
    out
}

/// `client_metadata` as codex-rs serializes it: a `HashMap<String, String>`
/// (fresh `RandomState` per request, so the key order is random), unconditionally
/// stripping internal `__sub2api_obs_ctx` and trace/session correlation keys,
/// applying `turn_state` when present, and stamping a fresh
/// `x-codex-ws-stream-request-start-ms`.
pub(crate) fn rebuild_client_metadata(
    incoming: Option<&Value>,
    turn_state: Option<&str>,
    now_ms: u128,
) -> HashMap<String, String> {
    let mut out = match incoming {
        Some(Value::Object(m)) => filter_http_client_metadata(m),
        _ => HashMap::new(),
    };
    if let Some(ts) = turn_state {
        out.insert(TURN_STATE_KEY.to_string(), ts.to_string());
    }
    out.insert(STREAM_REQUEST_START_MS_KEY.to_string(), now_ms.to_string());
    out
}

pub(crate) fn set_client_metadata(
    body: &mut Map<String, Value>,
    metadata: HashMap<String, String>,
) {
    let value = Value::Object(
        metadata
            .into_iter()
            .map(|(k, v)| (k, Value::String(v)))
            .collect(),
    );
    if let Some(slot) = body.get_mut("client_metadata") {
        *slot = value;
        return;
    }
    let mut rebuilt = Map::with_capacity(body.len() + 1);
    let mut pending = Some(value);
    for (k, v) in std::mem::take(body) {
        if pending.is_some() && AFTER_CLIENT_METADATA.contains(&k.as_str()) {
            rebuilt.insert(
                "client_metadata".to_string(),
                pending.take().unwrap_or_default(),
            );
        }
        rebuilt.insert(k, v);
    }
    if let Some(v) = pending {
        rebuilt.insert("client_metadata".to_string(), v);
    }
    *body = rebuilt;
}

/// HTTP `ResponsesApiRequest` bodies: surgically locates only the top-level
/// `client_metadata` value span in a single `O(N)` zero-DOM byte pass,
/// re-serializes that small object as a fresh Rust `HashMap` (random key order,
/// like codex-rs) while stripping internal `__sub2api_obs_ctx`, and splices it
/// back in place so every byte of `input[]`, `tools[]`, float formatting, and
/// escape sequences remains 100% untouched.
pub(crate) fn http_client_metadata_in_hashmap_order(body: &[u8]) -> Option<Vec<u8>> {
    let Some(scan) = scan_top_level_json_object(body) else {
        let Value::Object(mut obj) = serde_json::from_slice::<Value>(body).ok()? else {
            return None;
        };
        if let Some(Value::Object(cm)) = obj.get("client_metadata") {
            let map = filter_http_client_metadata(cm);
            if map.is_empty() {
                obj.shift_remove("client_metadata");
            } else {
                set_client_metadata(&mut obj, map);
            }
        }
        return serde_json::to_vec(&Value::Object(obj)).ok();
    };

    let (cm_start, cm_end) = scan.client_metadata_span?;
    let Value::Object(cm) = serde_json::from_slice::<Value>(&body[cm_start..cm_end]).ok()? else {
        return None;
    };
    let map = filter_http_client_metadata(&cm);
    if map.is_empty() {
        let mut out = Vec::with_capacity(body.len());
        if let Some(comma_pos) = scan.client_metadata_prev_comma_pos {
            out.extend_from_slice(&body[..comma_pos]);
            out.extend_from_slice(&body[cm_end..]);
        } else if let Some(next_start) = scan.client_metadata_after_trailing_comma {
            out.extend_from_slice(&body[..scan.client_metadata_key_start]);
            out.extend_from_slice(&body[next_start..]);
        } else {
            out.extend_from_slice(&body[..scan.client_metadata_key_start]);
            out.extend_from_slice(&body[cm_end..]);
        }
        return Some(out);
    }

    let shuffled_cm = serde_json::to_vec(&map).ok()?;
    let mut out = Vec::with_capacity(body.len() - (cm_end - cm_start) + shuffled_cm.len());
    out.extend_from_slice(&body[..cm_start]);
    out.extend_from_slice(&shuffled_cm);
    out.extend_from_slice(&body[cm_end..]);
    Some(out)
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    #[test]
    fn strips_trace_and_session_correlation_keys_case_insensitively() {
        let incoming = json!({
            "x-codex-installation-id": "inst-1",
            "thread_id": "019bfe9b-0000-7000-8000-000000000001",
            "ws_request_header_x_openai_internal_codex_responses_lite": "true",
            "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
            "TraceState": "vendor=trace",
            "BAGGAGE": "userId=alice",
            "ws_request_header_traceparent": "00-11111111111111111111111111111111-2222222222222222-01",
            "WS_REQUEST_HEADER_TRACESTATE": "vendor=ws",
            "Ws_Request_Header_Baggage": "k=v",
            "ws_request_header_oai_client_session": "sess-secret",
            "x-codex-turn-state": "ws-only-turn-state",
            "X-Codex-Turn-State": "mixed-case-stale-turn-state",
            "x-codex-ws-stream-request-start-ms": "1799999999999",
            "X-Codex-Ws-Stream-Request-Start-Ms": "1799999999998",
            "__sub2api_obs_ctx": "{\"account_id\":1}",
            "__SUB2API_OBS_CTX": "{\"account_id\":2}"
        });

        let rebuilt = rebuild_client_metadata(Some(&incoming), Some("ts-ok"), 1_800_000_000_000);
        for blocked in STRIPPED_TRACE_METADATA_KEYS {
            assert!(
                !rebuilt.keys().any(|k| k.eq_ignore_ascii_case(blocked)),
                "rebuild_client_metadata leaked {blocked}: {rebuilt:?}"
            );
        }
        assert!(!rebuilt
            .keys()
            .any(|k| k.eq_ignore_ascii_case(OBS_CTX_METADATA_KEY)));
        assert_eq!(
            rebuilt
                .keys()
                .filter(|k| k.eq_ignore_ascii_case(TURN_STATE_KEY))
                .count(),
            1
        );
        assert_eq!(
            rebuilt
                .keys()
                .filter(|k| k.eq_ignore_ascii_case(STREAM_REQUEST_START_MS_KEY))
                .count(),
            1
        );
        assert_eq!(
            rebuilt.get("x-codex-installation-id").map(String::as_str),
            Some("inst-1")
        );
        assert_eq!(
            rebuilt
                .get("ws_request_header_x_openai_internal_codex_responses_lite")
                .map(String::as_str),
            Some("true")
        );
        assert_eq!(
            rebuilt.get(TURN_STATE_KEY).map(String::as_str),
            Some("ts-ok")
        );
        assert_eq!(
            rebuilt.get(STREAM_REQUEST_START_MS_KEY).map(String::as_str),
            Some("1800000000000")
        );

        let raw_http = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "client_metadata": incoming,
            "input": []
        }))
        .unwrap();
        let out_http = http_client_metadata_in_hashmap_order(&raw_http).unwrap();
        let parsed_http: Value = serde_json::from_slice(&out_http).unwrap();
        let http_cm = parsed_http["client_metadata"].as_object().unwrap();
        for blocked in STRIPPED_TRACE_METADATA_KEYS {
            assert!(
                !http_cm.keys().any(|k| k.eq_ignore_ascii_case(blocked)),
                "http_client_metadata_in_hashmap_order leaked {blocked}: {http_cm:?}"
            );
        }
        assert!(!http_cm.contains_key(OBS_CTX_METADATA_KEY));
        assert!(!http_cm.contains_key(TURN_STATE_KEY));
        assert!(!http_cm.contains_key(STREAM_REQUEST_START_MS_KEY));
        assert_eq!(http_cm["x-codex-installation-id"], "inst-1");
        assert_eq!(http_cm["thread_id"], "019bfe9b-0000-7000-8000-000000000001");
    }
}
