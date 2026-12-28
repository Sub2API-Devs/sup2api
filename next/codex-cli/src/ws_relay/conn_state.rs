//! Per-connection WebSocket frame rewrite, `previous_response_id` / `response.interrupt`
//! ownership enforcement, and passive `WsTurnTap` observation.

use std::collections::{HashSet, VecDeque};

use serde_json::{Map, Value};

use super::{
    body_has_continuation_items, cm_is_prewarm, explicit_turn_key_from_cm,
    input_span_has_continuation_items, interrupt_failed, is_prewarm_request, message_too_large,
    previous_response_not_found, unsupported_client_event, ws_error_event_is_failure, Outbound,
    TurnTracker, CANCEL_TYPE, INTERRUPT_MODE, INTERRUPT_TYPE, TURN_STATE_KEY,
};
pub(crate) use super::{now_unix_ms, turn_key};
use crate::client_metadata_shuffle::{
    rebuild_client_metadata, set_client_metadata, splice_ws_client_metadata,
};
use crate::json_scan::{decode_json_str_span, scan_top_level_json_object};
use crate::turn_anchor::{scan_responses_turn, TurnScan};
use crate::wire_tap::{ObsCtx, WireTap, WsTurnTap};

/// Response ids remembered per upstream connection (oldest dropped first).
pub(crate) const MAX_TRACKED_RESPONSE_IDS: usize = 4096;

pub(crate) struct ConnState {
    pub max_message_bytes: Option<usize>,
    pub(crate) response_ids: HashSet<String>,
    prewarm_response_ids: HashSet<String>,
    response_order: VecDeque<String>,
    awaiting_prewarm_response: bool,
    pub turn: TurnTracker,
    wire_tap: WireTap,
    base_obs: ObsCtx,
    ws_conn_id: Option<String>,
    from_bridge: bool,
    first_frame_pending: bool,
    pending_connect_ms: Option<u64>,
    handshake_models_etag: Option<String>,
    active_ws_turn: Option<WsTurnTap>,
}

impl ConnState {
    pub(crate) fn new(
        wire_tap: WireTap,
        base_obs: ObsCtx,
        connect_ms: Option<u64>,
        max_message_bytes: Option<usize>,
        handshake_turn_state: Option<String>,
        handshake_models_etag: Option<String>,
    ) -> Self {
        Self {
            max_message_bytes,
            response_ids: HashSet::new(),
            prewarm_response_ids: HashSet::new(),
            response_order: VecDeque::new(),
            awaiting_prewarm_response: false,
            turn: TurnTracker::with_handshake(handshake_turn_state),
            wire_tap,
            base_obs,
            ws_conn_id: None,
            from_bridge: false,
            first_frame_pending: true,
            pending_connect_ms: connect_ms,
            handshake_models_etag,
            active_ws_turn: None,
        }
    }

    pub(crate) fn with_bridge_conn(mut self, ws_conn_id: String) -> Self {
        self.ws_conn_id = Some(ws_conn_id);
        self.from_bridge = true;
        self
    }

    pub(crate) fn finish_on_disconnect(&mut self, upstream_gone: bool) {
        if let Some(mut active) = self.active_ws_turn.take() {
            active.finish_aborted(upstream_gone);
        }
    }

    pub(crate) fn remember_response_id(&mut self, id: &str) {
        if id.is_empty() {
            return;
        }
        if self.awaiting_prewarm_response {
            self.prewarm_response_ids.insert(id.to_string());
        }
        if self.response_ids.contains(id) {
            return;
        }
        if self.response_order.len() >= MAX_TRACKED_RESPONSE_IDS {
            if let Some(old) = self.response_order.pop_front() {
                self.response_ids.remove(&old);
                self.prewarm_response_ids.remove(&old);
            }
        }
        self.response_ids.insert(id.to_string());
        self.response_order.push_back(id.to_string());
    }

    pub(crate) fn observe_upstream(&mut self, text: &str) {
        if let Some(ref mut active_tap) = self.active_ws_turn {
            if active_tap.observe_message(text) {
                self.active_ws_turn = None;
            }
        }

        let interesting = text.contains("\"response.metadata\"")
            || text.contains("\"response.created\"")
            || text.contains("\"response.in_progress\"")
            || text.contains("\"response.completed\"")
            || text.contains("\"response.incomplete\"")
            || text.contains("\"response.failed\"")
            || text.contains("\"response.done\"")
            || text.contains("\"error\"");
        if !interesting {
            return;
        }
        let Ok(Value::Object(event)) = serde_json::from_str::<Value>(text) else {
            return;
        };
        let kind = event.get("type").and_then(Value::as_str).unwrap_or("");
        if kind == "response.failed" || (kind == "error" && ws_error_event_is_failure(&event)) {
            self.awaiting_prewarm_response = false;
            self.turn.evict_current();
        }
        if kind == "response.metadata" {
            if let Some(headers) = event.get("headers").and_then(Value::as_object) {
                for (name, value) in headers {
                    if name.eq_ignore_ascii_case(TURN_STATE_KEY) {
                        let candidate = match value {
                            Value::String(s) => Some(s.as_str()),
                            Value::Array(a) => a.first().and_then(Value::as_str),
                            _ => None,
                        };
                        if let Some(s) = candidate {
                            self.turn.capture(s);
                        }
                        break;
                    }
                }
            }
            return;
        }
        if let Some(id) = event
            .get("response")
            .and_then(|r| r.get("id"))
            .and_then(Value::as_str)
        {
            self.remember_response_id(id);
        }
        if matches!(
            kind,
            "response.completed" | "response.incomplete" | "response.done"
        ) {
            self.awaiting_prewarm_response = false;
        }
    }

    pub(crate) fn prepare_outbound(&mut self, text: &str) -> Outbound {
        let bytes = text.as_bytes();
        let Some(scan) = scan_top_level_json_object(bytes) else {
            return self.prepare_outbound_dom_fallback(text);
        };
        let Some(msg_type) = decode_json_str_span(text, scan.type_span) else {
            if self.from_bridge {
                let stream_id = decode_json_str_span(text, scan.stream_id_span);
                return Outbound::Reply(unsupported_client_event(None, stream_id.as_deref()));
            }
            return self.limit(text.to_string());
        };
        match msg_type.as_ref() {
            "response.create" => {}
            kind @ (INTERRUPT_TYPE | CANCEL_TYPE) => {
                let id = decode_json_str_span(text, scan.response_id_span);
                return self.prepare_interrupt_id(kind, id.as_deref().unwrap_or_default());
            }
            other if self.from_bridge => {
                let stream_id = decode_json_str_span(text, scan.stream_id_span);
                return Outbound::Reply(unsupported_client_event(
                    Some(other),
                    stream_id.as_deref(),
                ));
            }
            _ => return self.limit(text.to_string()),
        }

        let mut continuation = false;
        let mut prev_is_turn = false;
        if let Some(prev) =
            decode_json_str_span(text, scan.previous_response_id_span).filter(|s| !s.is_empty())
        {
            if !self.response_ids.contains(prev.as_ref()) {
                let stream_id = decode_json_str_span(text, scan.stream_id_span);
                return Outbound::Reply(previous_response_not_found(&prev, stream_id.as_deref()));
            }
            continuation = true;
            prev_is_turn = !self.prewarm_response_ids.contains(prev.as_ref());
        }

        let cm_val: Option<Value> = scan
            .client_metadata_span
            .and_then(|(s, e)| serde_json::from_str::<Value>(&text[s..e]).ok());
        let cm_obj = cm_val.as_ref().and_then(Value::as_object);

        let generate_is_false = scan
            .generate_span
            .is_some_and(|(s, e)| &bytes[s..e] == b"false");
        let prewarm = generate_is_false || cm_is_prewarm(cm_obj);
        let is_first_frame = std::mem::replace(&mut self.first_frame_pending, false);
        let frame_obs = self.base_obs.for_ws_frame(cm_obj, is_first_frame, prewarm);

        let mut cached_turn_scan: Option<Option<TurnScan>> = None;
        let is_incremental_tool_followup = !prewarm
            && continuation
            && prev_is_turn
            && {
                let ts = scan_responses_turn(bytes);
                let none = ts.is_none();
                cached_turn_scan = Some(ts);
                none
            }
            && input_span_has_continuation_items(bytes, scan.input_span);
        let turn_key = if is_incremental_tool_followup {
            None
        } else {
            explicit_turn_key_from_cm(cm_obj).or_else(|| {
                let ts = cached_turn_scan.unwrap_or_else(|| scan_responses_turn(bytes));
                ts.map(|s| format!("anchor:{}", s.user_anchor))
            })
        };

        let conn_turn_state = self.turn.on_request(turn_key, continuation, prewarm);
        let plugin_turn_state = cm_obj
            .and_then(|cm| cm.get(TURN_STATE_KEY))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string);
        let effective_turn_state = if prewarm {
            None
        } else {
            conn_turn_state.or(plugin_turn_state)
        };

        let metadata = rebuild_client_metadata(
            cm_val.as_ref(),
            effective_turn_state.as_deref(),
            now_unix_ms(),
        );
        let outbound = match serde_json::to_string(&metadata) {
            Ok(shuffled_cm) => {
                let spliced = splice_ws_client_metadata(text, &scan, &shuffled_cm);
                self.limit(spliced)
            }
            Err(_) => self.limit(text.to_string()),
        };

        if matches!(outbound, Outbound::Send(_)) {
            self.start_active_turn(prewarm, frame_obs, effective_turn_state);
        }
        outbound
    }

    fn prepare_outbound_dom_fallback(&mut self, text: &str) -> Outbound {
        let Ok(Value::Object(mut body)) = serde_json::from_str::<Value>(text) else {
            if self.from_bridge {
                return Outbound::Reply(unsupported_client_event(None, None));
            }
            return self.limit(text.to_string());
        };
        match body.get("type").and_then(Value::as_str) {
            Some("response.create") => {}
            Some(kind @ (INTERRUPT_TYPE | CANCEL_TYPE)) => {
                let id = body
                    .get("response_id")
                    .and_then(Value::as_str)
                    .unwrap_or_default();
                return self.prepare_interrupt_id(kind, id);
            }
            other if self.from_bridge => {
                return Outbound::Reply(unsupported_client_event(
                    other,
                    body.get("stream_id").and_then(Value::as_str),
                ));
            }
            _ => {
                let deduped = serde_json::to_string(&Value::Object(body))
                    .unwrap_or_else(|_| text.to_string());
                return self.limit(deduped);
            }
        }
        let mut continuation = false;
        let mut prev_is_turn = false;
        match body.get("previous_response_id") {
            None | Some(Value::Null) => {}
            Some(Value::String(prev)) if prev.is_empty() => {}
            Some(Value::String(prev)) => {
                if !self.response_ids.contains(prev.as_str()) {
                    return Outbound::Reply(previous_response_not_found(
                        prev,
                        body.get("stream_id").and_then(Value::as_str),
                    ));
                }
                continuation = true;
                prev_is_turn = !self.prewarm_response_ids.contains(prev.as_str());
            }
            Some(other) => {
                let bad = other.to_string();
                return Outbound::Reply(previous_response_not_found(
                    &bad,
                    body.get("stream_id").and_then(Value::as_str),
                ));
            }
        }
        let prewarm = is_prewarm_request(&body);
        let is_first_frame = std::mem::replace(&mut self.first_frame_pending, false);
        let frame_obs = self.base_obs.for_ws_frame(
            body.get("client_metadata").and_then(Value::as_object),
            is_first_frame,
            prewarm,
        );
        let is_incremental_tool_followup = !prewarm
            && continuation
            && prev_is_turn
            && scan_responses_turn(text.as_bytes()).is_none()
            && body_has_continuation_items(&body);
        let turn_key = if is_incremental_tool_followup {
            None
        } else {
            turn_key(&body, text.as_bytes())
        };
        let conn_turn_state = self.turn.on_request(turn_key, continuation, prewarm);
        let plugin_turn_state = body
            .get("client_metadata")
            .and_then(Value::as_object)
            .and_then(|cm| cm.get(TURN_STATE_KEY))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string);
        let effective_turn_state = if prewarm {
            None
        } else {
            conn_turn_state.or(plugin_turn_state)
        };
        let metadata = rebuild_client_metadata(
            body.get("client_metadata"),
            effective_turn_state.as_deref(),
            now_unix_ms(),
        );
        set_client_metadata(&mut body, metadata);
        let outbound = match serde_json::to_string(&Value::Object(body)) {
            Ok(s) => self.limit(s),
            Err(_) => self.limit(text.to_string()),
        };
        if matches!(outbound, Outbound::Send(_)) {
            self.start_active_turn(prewarm, frame_obs, effective_turn_state);
        }
        outbound
    }

    fn start_active_turn(
        &mut self,
        prewarm: bool,
        frame_obs: ObsCtx,
        effective_turn_state: Option<String>,
    ) {
        self.awaiting_prewarm_response = prewarm;
        if let Some(mut prev_active) = self.active_ws_turn.take() {
            prev_active.finish_aborted(false);
        }
        let connect_ms = self.pending_connect_ms.take();
        let hs_etag = self.handshake_models_etag.take();
        let ws_conn_id = self.ws_conn_id.clone();
        self.active_ws_turn = WsTurnTap::new(
            self.wire_tap.clone(),
            frame_obs,
            connect_ms,
            effective_turn_state,
            hs_etag,
        )
        .map(|tap| tap.with_ws_conn_id(ws_conn_id));
    }

    fn prepare_interrupt_id(&mut self, kind: &str, id: &str) -> Outbound {
        if id.is_empty() || !self.response_ids.contains(id) {
            return Outbound::Reply(interrupt_failed(kind, id));
        }
        if let Some(ref mut active) = self.active_ws_turn {
            active.mark_interrupt_requested(id);
        }
        let mut out = Map::new();
        out.insert("type".into(), INTERRUPT_TYPE.into());
        out.insert("response_id".into(), id.into());
        out.insert("mode".into(), INTERRUPT_MODE.into());
        self.limit(Value::Object(out).to_string())
    }

    fn limit(&self, text: String) -> Outbound {
        match self.max_message_bytes {
            Some(limit) if text.len() > limit => {
                Outbound::Reply(message_too_large(text.len(), limit))
            }
            _ => Outbound::Send(text),
        }
    }
}
