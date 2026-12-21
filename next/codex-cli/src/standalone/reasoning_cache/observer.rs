//! Zero-delay pass-through SSE / JSON observer feeding [`ReasoningCache`].

use std::sync::Arc;

use serde_json::Value;

use super::ReasoningCache;
use crate::standalone::cookies::ChatGptCookieStore;
use crate::standalone::turn_state::TurnStateStore;
use crate::stream_decode::{
    scan_bounded_sse_lines, AnchoredBindingEvent, ReasoningAnchorExtractor, StreamDecoder,
    MAX_STREAM_LINE_BUFFER_BYTES,
};

/// Zero-delay pass-through SSE / JSON observer that extracts `response.output_item.done`
/// `reasoning.encrypted_content` items into [`ReasoningCache`] and invalidates
/// [`TurnStateStore`] if the upstream stream emits an `error` or `response.failed` event.
pub struct ReasoningStreamObserver {
    scope: String,
    thread_id: String,
    is_json_body: bool,
    cache: Arc<ReasoningCache>,
    turn_states: Arc<TurnStateStore>,
    cookies: Arc<ChatGptCookieStore>,
    decoder: StreamDecoder,
    line_buf: Vec<u8>,
    buf_overflowed: bool,
    discarding_oversized_line: bool,
    extractor: ReasoningAnchorExtractor,
}

impl ReasoningStreamObserver {
    pub fn new(
        scope: String,
        thread_id: String,
        content_encoding: Option<&str>,
        content_type: Option<&str>,
        cache: Arc<ReasoningCache>,
        turn_states: Arc<TurnStateStore>,
        cookies: Arc<ChatGptCookieStore>,
    ) -> Self {
        let is_json_body = content_type
            .map(|ct| ct.to_ascii_lowercase().contains("application/json"))
            .unwrap_or(false);
        Self {
            scope,
            thread_id,
            is_json_body,
            cache,
            turn_states,
            cookies,
            decoder: StreamDecoder::new(content_encoding),
            line_buf: Vec::new(),
            buf_overflowed: false,
            discarding_oversized_line: false,
            extractor: ReasoningAnchorExtractor::default(),
        }
    }

    pub fn observe_chunk(&mut self, raw_chunk: &[u8]) {
        if raw_chunk.is_empty() {
            return;
        }
        let plain = self.decoder.push_and_take(raw_chunk);
        if plain.is_empty() {
            return;
        }
        if self.is_json_body {
            if !self.buf_overflowed {
                if self.line_buf.len() + plain.len() <= MAX_STREAM_LINE_BUFFER_BYTES {
                    self.line_buf.extend_from_slice(&plain);
                } else {
                    self.line_buf.clear();
                    self.buf_overflowed = true;
                }
            }
            return;
        }
        let scope = &self.scope;
        let thread_id = &self.thread_id;
        let cache = &self.cache;
        let turn_states = &self.turn_states;
        let cookies = &self.cookies;
        let extractor = &mut self.extractor;
        scan_bounded_sse_lines(
            &mut self.line_buf,
            &mut self.discarding_oversized_line,
            &plain,
            MAX_STREAM_LINE_BUFFER_BYTES,
            |line| {
                Self::process_sse_line_inner(
                    extractor,
                    cache,
                    turn_states,
                    cookies,
                    scope,
                    thread_id,
                    line,
                );
                false
            },
        );
    }

    pub fn finish(&mut self) {
        let discarding = std::mem::replace(&mut self.discarding_oversized_line, false);
        if discarding || self.line_buf.is_empty() {
            self.line_buf.clear();
            return;
        }
        let rem = std::mem::take(&mut self.line_buf);
        if self.is_json_body {
            if let Ok(doc) = serde_json::from_slice::<Value>(&rem) {
                if doc.get("error").is_some() {
                    self.turn_states.evict(&self.scope, &self.thread_id);
                    self.cookies.evict_routing_affinity(&self.scope);
                    return;
                }
                if let Some(arr) = doc.get("output").and_then(Value::as_array) {
                    for item in arr {
                        Self::record_item(
                            &mut self.extractor,
                            &self.cache,
                            &self.scope,
                            &self.thread_id,
                            item,
                        );
                    }
                }
            }
        } else {
            Self::process_sse_line_inner(
                &mut self.extractor,
                &self.cache,
                &self.turn_states,
                &self.cookies,
                &self.scope,
                &self.thread_id,
                &rem,
            );
        }
    }

    fn record_item(
        extractor: &mut ReasoningAnchorExtractor,
        cache: &ReasoningCache,
        scope: &str,
        thread_id: &str,
        item: &Value,
    ) {
        match extractor.observe_output_item(item) {
            Some(AnchoredBindingEvent::Message { msg_hash, items }) => {
                cache.record_msg_binding(scope, thread_id, msg_hash, items);
            }
            Some(AnchoredBindingEvent::ToolCall { call_id, binding }) => {
                cache.record_call_binding(scope, thread_id, call_id, binding);
            }
            None => {}
        }
    }

    fn process_sse_line_inner(
        extractor: &mut ReasoningAnchorExtractor,
        cache: &ReasoningCache,
        turn_states: &TurnStateStore,
        cookies: &ChatGptCookieStore,
        scope: &str,
        thread_id: &str,
        raw_line: &[u8],
    ) {
        let Ok(s) = std::str::from_utf8(raw_line) else {
            return;
        };
        let trimmed = s.trim();
        let Some(rest) = trimmed.strip_prefix("data:") else {
            return;
        };
        let payload = rest.trim();
        if payload.is_empty() || payload == "[DONE]" {
            return;
        }
        if !payload.contains("output_item.done")
            && !payload.contains("\"error\"")
            && !payload.contains("response.failed")
        {
            return;
        }
        let Ok(ev) = serde_json::from_str::<Value>(payload) else {
            return;
        };
        match ev.get("type").and_then(Value::as_str).unwrap_or("") {
            "response.output_item.done" => {
                if let Some(item) = ev.get("item") {
                    Self::record_item(extractor, cache, scope, thread_id, item);
                }
            }
            "error" | "response.failed" => {
                turn_states.evict(scope, thread_id);
                cookies.evict_routing_affinity(scope);
            }
            _ => {}
        }
    }
}
