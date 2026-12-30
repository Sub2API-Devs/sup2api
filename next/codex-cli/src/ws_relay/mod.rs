//! Relay between the core's loopback WebSocket and the upstream Responses WebSocket.

mod conn_state;
mod pump;

#[cfg(test)]
mod local_ipc_tests;
#[cfg(test)]
mod tests;

use std::time::{SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use serde::Deserialize;
use serde_json::{Map, Value};
use tokio_tungstenite::tungstenite::protocol::frame::coding::Data;
use tokio_tungstenite::tungstenite::protocol::frame::{Fragment, Frame};
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;
use tokio_tungstenite::tungstenite::{Message, Utf8Bytes};

#[cfg(test)]
pub(crate) use crate::client_metadata_shuffle::STREAM_REQUEST_START_MS_KEY;
pub(crate) use crate::client_metadata_shuffle::TURN_STATE_KEY;
use crate::turn_anchor::{is_continuation_item_type, scan_responses_turn};
pub(crate) use conn_state::ConnState;
pub(crate) use pump::run;
#[cfg(test)]
pub(crate) use pump::UpstreamPump;

/// `responses_websocket.rs` `FRAGMENT_SIZE`.
pub(crate) const FRAGMENT_SIZE: usize = 1024 * 1024;
pub(crate) const INTERRUPT_TYPE: &str = "response.interrupt";
pub(crate) const CANCEL_TYPE: &str = "response.cancel";
pub(crate) const INTERRUPT_MODE: &str = "discard_partial_items";

/// Config of the loopback socket from the local hub only: no size limit of its
/// own, since the hub has already bounded each message by its own body limit.
/// The upstream socket keeps `ws_upstream::websocket_config`.
pub(crate) fn local_ipc_ws_config() -> WebSocketConfig {
    let mut config = WebSocketConfig::default();
    config.max_message_size = None;
    config.max_frame_size = None;
    config
}

/// `responses_websocket.rs` `request_frames`: one Text frame up to 1 MiB,
/// otherwise Text + Continue fragments of 1 MiB.
pub(crate) fn request_frames(text: Utf8Bytes) -> impl Iterator<Item = Message> {
    let (message, mut data) = if text.len() <= FRAGMENT_SIZE {
        (Some(Message::Text(text)), Bytes::new())
    } else {
        (None, Bytes::from(text))
    };
    let mut opcode = Data::Text;
    message.into_iter().chain(std::iter::from_fn(move || {
        if data.is_empty() {
            return None;
        }
        let payload = data.split_to(data.len().min(FRAGMENT_SIZE));
        let fragment = if data.is_empty() {
            Fragment::Final
        } else {
            Fragment::More
        };
        let frame = Frame::message_fragment(payload, opcode, fragment);
        opcode = Data::Continue;
        Some(Message::Frame(frame))
    }))
}

/// Per-user-turn turn-state tracker (`ModelClientSession::turn_state` parity).
#[derive(Debug, Default)]
pub(crate) struct TurnTracker {
    key: Option<String>,
    state: Option<String>,
    handshake: Option<String>,
    started: bool,
    requests: usize,
}

impl TurnTracker {
    pub(crate) fn with_handshake(state: Option<String>) -> Self {
        Self {
            key: None,
            state: None,
            handshake: state,
            started: false,
            requests: 0,
        }
    }

    pub(crate) fn on_request(
        &mut self,
        key: Option<String>,
        continuation: bool,
        prewarm: bool,
    ) -> Option<String> {
        if !self.started {
            self.started = true;
            let handshake = self.handshake.take();
            if !prewarm {
                self.state = handshake;
            }
        }
        if prewarm {
            return None;
        }
        let first = self.requests == 0;
        self.requests += 1;
        match key {
            Some(k) => match &self.key {
                Some(old) if *old != k => {
                    self.state = None;
                    self.key = Some(k);
                }
                Some(_) => {}
                None => self.key = Some(k),
            },
            None if continuation || first => {}
            None => {
                self.state = None;
                self.key = None;
            }
        }
        self.state.clone()
    }

    pub(crate) fn capture(&mut self, value: &str) {
        let v = value.trim();
        if self.state.is_none() && !v.is_empty() {
            self.state = Some(v.to_string());
        }
    }

    pub(crate) fn evict_current(&mut self) {
        self.state = None;
    }
}

/// Action for one outbound message from Core.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum Outbound {
    Send(String),
    Reply(String),
}

/// Whether the handshake's `x-codex-turn-metadata` has `request_kind: "prewarm"`.
pub(crate) fn opened_by_prewarm(headers: &http::HeaderMap) -> bool {
    headers
        .get("x-codex-turn-metadata")
        .and_then(|v| v.to_str().ok())
        .and_then(|v| serde_json::from_str::<Value>(v).ok())
        .and_then(|v| {
            v.get("request_kind")?
                .as_str()
                .map(|k| k.eq_ignore_ascii_case("prewarm"))
        })
        .unwrap_or(false)
}

pub(crate) fn previous_response_not_found(id: &str, stream_id: Option<&str>) -> String {
    let mut event = Map::new();
    event.insert("type".into(), "error".into());
    event.insert("status".into(), 400.into());
    if let Some(s) = stream_id {
        event.insert("stream_id".into(), s.into());
    }
    let mut error = Map::new();
    error.insert("type".into(), "invalid_request_error".into());
    error.insert("code".into(), "previous_response_not_found".into());
    error.insert(
        "message".into(),
        format!("Previous response with id '{id}' not found.").into(),
    );
    error.insert("param".into(), "previous_response_id".into());
    event.insert("error".into(), Value::Object(error));
    Value::Object(event).to_string()
}

pub(crate) fn interrupt_failed(kind: &str, response_id: &str) -> String {
    let mut event = Map::new();
    event.insert("type".into(), "response.interrupt.failed".into());
    event.insert("response_id".into(), response_id.into());
    let mut error = Map::new();
    error.insert("type".into(), "invalid_request_error".into());
    error.insert("code".into(), "response_not_found".into());
    error.insert(
        "message".into(),
        format!("{kind}: response '{response_id}' does not belong to this connection.").into(),
    );
    error.insert("param".into(), "response_id".into());
    event.insert("error".into(), Value::Object(error));
    Value::Object(event).to_string()
}

pub(crate) fn unsupported_client_event(
    event_type: Option<&str>,
    stream_id: Option<&str>,
) -> String {
    let mut event = Map::new();
    event.insert("type".into(), "error".into());
    event.insert("status".into(), 400.into());
    if let Some(s) = stream_id {
        event.insert("stream_id".into(), s.into());
    }
    let msg = match event_type.map(str::trim).filter(|s| !s.is_empty()) {
        Some(t) => format!("Unsupported WebSocket client event type '{t}'."),
        None => "WebSocket client frame must be a JSON object with a supported 'type'.".into(),
    };
    let mut error = Map::new();
    error.insert("type".into(), "invalid_request_error".into());
    error.insert("code".into(), "unsupported_event_type".into());
    error.insert("message".into(), msg.into());
    error.insert("param".into(), "type".into());
    event.insert("error".into(), Value::Object(error));
    Value::Object(event).to_string()
}

pub(crate) fn message_too_large(size: usize, limit: usize) -> String {
    serde_json::json!({
        "type": "error",
        "status": 413,
        "error": {
            "type": "invalid_request_error",
            "code": "websocket_message_too_large",
            "message": format!(
                "WebSocket message of {size} bytes exceeds the connection limit of {limit} bytes."
            ),
        }
    })
    .to_string()
}

pub(crate) fn explicit_turn_key_from_cm(cm: Option<&Map<String, Value>>) -> Option<String> {
    let direct = cm
        .and_then(|m| m.get("turn_id"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string);
    let from_meta = || {
        cm.and_then(|m| m.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|s| serde_json::from_str::<Value>(s).ok())
            .and_then(|v| v.get("turn_id").and_then(Value::as_str).map(str::to_string))
            .filter(|s| !s.trim().is_empty())
    };
    direct.or_else(from_meta).map(|id| format!("turn:{id}"))
}

pub(crate) fn turn_key(body: &Map<String, Value>, raw: &[u8]) -> Option<String> {
    explicit_turn_key_from_cm(body.get("client_metadata").and_then(Value::as_object))
        .or_else(|| scan_responses_turn(raw).map(|s| format!("anchor:{}", s.user_anchor)))
}

#[derive(Deserialize)]
struct ContinuationProbeItem {
    #[serde(default, rename = "type")]
    item_type: Option<String>,
}

pub(crate) fn input_span_has_continuation_items(
    bytes: &[u8],
    input_span: Option<(usize, usize)>,
) -> bool {
    let Some((s, e)) = input_span else {
        return false;
    };
    let Ok(items) = serde_json::from_slice::<Vec<ContinuationProbeItem>>(&bytes[s..e]) else {
        return false;
    };
    items.iter().any(|it| {
        it.item_type
            .as_deref()
            .is_some_and(is_continuation_item_type)
    })
}

pub(crate) fn body_has_continuation_items(body: &Map<String, Value>) -> bool {
    let Some(Value::Array(items)) = body.get("input") else {
        return false;
    };
    items.iter().any(|it| {
        it.get("type")
            .and_then(Value::as_str)
            .is_some_and(is_continuation_item_type)
    })
}

pub(crate) fn cm_is_prewarm(cm: Option<&Map<String, Value>>) -> bool {
    cm.and_then(|m| m.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .and_then(|s| serde_json::from_str::<Value>(s).ok())
        .and_then(|v| {
            v.get("request_kind")
                .and_then(Value::as_str)
                .map(|rk| rk.trim().eq_ignore_ascii_case("prewarm"))
        })
        .unwrap_or(false)
}

pub(crate) fn is_prewarm_request(body: &Map<String, Value>) -> bool {
    body.get("generate") == Some(&Value::Bool(false))
        || cm_is_prewarm(body.get("client_metadata").and_then(Value::as_object))
}

pub(crate) fn ws_error_event_is_failure(event: &Map<String, Value>) -> bool {
    let has_err_status = event
        .get("status")
        .or_else(|| event.get("error").and_then(|e| e.get("status")))
        .and_then(Value::as_u64)
        .is_some_and(|st| st >= 400);
    if has_err_status {
        return true;
    }
    let err_obj = event.get("error");
    let has_code = err_obj
        .and_then(|e| e.get("code"))
        .or_else(|| event.get("code"))
        .and_then(Value::as_str)
        .is_some_and(|s| !s.trim().is_empty());
    let has_msg = err_obj
        .and_then(|e| e.get("message"))
        .or_else(|| event.get("message"))
        .and_then(Value::as_str)
        .is_some_and(|s| !s.trim().is_empty());
    has_code || has_msg
}

pub(crate) fn now_unix_ms() -> u128 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis())
        .unwrap_or_default()
}
