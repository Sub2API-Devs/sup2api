//! Streaming HTTP `/backend-api/codex/responses` observer supporting plaintext,
//! `gzip`, and `zstd` SSE or JSON responses.

use std::time::Instant;

use http::{header, HeaderMap};

use super::accumulator::TurnAccumulator;
use super::obs_ctx::ObsCtx;
use super::sse_assembler::SseEventAssembler;
use super::WireTap;
use crate::header_order::{header_map_trimmed, TURN_STATE_HEADER};
use crate::stream_decode::{StreamDecoder, MAX_STREAM_LINE_BUFFER_BYTES};

pub struct HttpTurnTap {
    tap: WireTap,
    is_sse: bool,
    is_json_body: bool,
    decoder: StreamDecoder,
    json_buf: Vec<u8>,
    json_overflowed: bool,
    sse_assembler: SseEventAssembler,
    acc: Option<TurnAccumulator>,
}

impl HttpTurnTap {
    #[cfg(test)]
    pub fn new(
        tap: WireTap,
        status: u16,
        ctx: ObsCtx,
        started_at: Instant,
        headers_received_at: Instant,
        connect_ms: u64,
        resp_headers: &HeaderMap,
    ) -> Option<Self> {
        Self::new_with_rectify(
            tap,
            status,
            ctx,
            started_at,
            started_at,
            headers_received_at,
            connect_ms,
            resp_headers,
            0,
            Vec::new(),
        )
    }

    #[allow(clippy::too_many_arguments)]
    pub fn new_with_rectify(
        tap: WireTap,
        status: u16,
        ctx: ObsCtx,
        started_at: Instant,
        attempt_started_at: Instant,
        headers_received_at: Instant,
        connect_ms: u64,
        resp_headers: &HeaderMap,
        retry_count: u32,
        rectified_enc_hashes: Vec<String>,
    ) -> Option<Self> {
        if !tap.is_enabled() {
            return None;
        }
        let ce = resp_headers
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok());
        let ct = resp_headers
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("");
        let is_sse = ct.to_ascii_lowercase().contains("text/event-stream");
        let is_json_body = !is_sse
            && (ct.to_ascii_lowercase().contains("application/json")
                || !(200..300).contains(&status));
        let turn_state = header_map_trimmed(resp_headers, TURN_STATE_HEADER);
        let models_etag = header_map_trimmed(resp_headers, "x-models-etag");

        Some(Self {
            tap,
            is_sse,
            is_json_body,
            decoder: StreamDecoder::new(ce),
            json_buf: Vec::new(),
            json_overflowed: false,
            sse_assembler: SseEventAssembler::default(),
            acc: Some(
                TurnAccumulator::new(
                    "http",
                    status,
                    ctx,
                    started_at,
                    headers_received_at,
                    Some(connect_ms),
                    turn_state,
                    models_etag,
                )
                .with_rectify_observation(
                    attempt_started_at,
                    retry_count,
                    rectified_enc_hashes,
                ),
            ),
        })
    }

    pub fn is_sse(&self) -> bool {
        self.is_sse
    }

    pub fn observe_chunk(&mut self, raw_chunk: &[u8]) {
        if raw_chunk.is_empty() || self.acc.is_none() {
            return;
        }
        let plain = self.decoder.push_and_take(raw_chunk);
        if plain.is_empty() {
            return;
        }
        if self.is_json_body {
            if !self.json_overflowed {
                if self.json_buf.len() + plain.len() <= MAX_STREAM_LINE_BUFFER_BYTES {
                    self.json_buf.extend_from_slice(&plain);
                } else {
                    self.json_buf.clear();
                    self.json_overflowed = true;
                }
            }
            return;
        }
        let tap = &self.tap;
        let acc_slot = &mut self.acc;
        self.sse_assembler
            .feed_chunk(&plain, MAX_STREAM_LINE_BUFFER_BYTES, |ev_name, data| {
                Self::process_sse_event_inner(tap, acc_slot, ev_name, data)
            });
        if self.acc.is_none() {
            self.sse_assembler.clear();
        }
    }

    fn process_sse_event_inner(
        tap: &WireTap,
        acc_slot: &mut Option<TurnAccumulator>,
        event_name: &str,
        raw_data: &str,
    ) -> bool {
        let Some(ref mut acc) = acc_slot else {
            return true;
        };
        let payload = raw_data.trim();
        if payload.is_empty() {
            return false;
        }
        if payload == "[DONE]" {
            let done_kind = if event_name.is_empty() {
                "message"
            } else {
                event_name
            };
            acc.record_stream_frame(done_kind, true);
            return false;
        }
        if acc.observe_payload(Some(event_name), payload, tap) {
            if let Some(acc) = acc_slot.take() {
                tap.emit_turn_done(acc.into_event("completed"));
            }
            return true;
        }
        false
    }

    pub fn finish(&mut self, stream_errored: bool) {
        if self.acc.is_none() {
            return;
        }
        if self.is_json_body {
            let Some(mut acc) = self.acc.take() else {
                return;
            };
            if !self.json_overflowed && !self.json_buf.is_empty() {
                let rem = std::mem::take(&mut self.json_buf);
                acc.observe_json_document(&rem, Some(&self.tap));
            } else {
                self.json_buf.clear();
            }
            let fallback = if stream_errored {
                "failed"
            } else {
                "interrupted"
            };
            self.tap.emit_turn_done(acc.into_event(fallback));
            return;
        }

        // WhatWG EventSource §9.2.6: drop any trailing unclosed SSE event block at EOF.
        self.sse_assembler.flush_eof();
        if let Some(acc) = self.acc.take() {
            let fallback = if stream_errored {
                "failed"
            } else {
                "interrupted"
            };
            self.tap.emit_turn_done(acc.into_event(fallback));
        }
    }
}

impl Drop for HttpTurnTap {
    fn drop(&mut self) {
        self.finish(false);
    }
}
