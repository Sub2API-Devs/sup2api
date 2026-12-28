//! Non-streaming JSON document inspection, error event handling, and final
//! `TurnDoneEvent` assembly for `TurnAccumulator`.

use serde_json::Value;

use super::accumulator::TurnAccumulator;
use super::events::TurnDoneEvent;
use super::stream_recorder::{extract_error_code, extract_usage};
use super::WireTap;

fn status_field_u16(obj: &Value, key: &str) -> Option<u16> {
    obj.get(key)
        .and_then(Value::as_u64)
        .and_then(|n| u16::try_from(n).ok())
        .filter(|&st| st >= 400)
}

fn status_or_status_code_u16(obj: &Value) -> Option<u16> {
    status_field_u16(obj, "status").or_else(|| status_field_u16(obj, "status_code"))
}

impl TurnAccumulator {
    pub(super) fn extract_error_status_u16(ev: &Value) -> Option<u16> {
        status_or_status_code_u16(ev)
            .or_else(|| ev.get("error").and_then(status_or_status_code_u16))
            .or_else(|| {
                ev.get("response")
                    .and_then(|r| r.get("error"))
                    .and_then(status_or_status_code_u16)
            })
    }

    pub(super) fn observe_error_event(&mut self, ev: &Value) {
        let err_status = Self::extract_error_status_u16(ev);
        if let Some(st) = err_status {
            self.http_error_status = Some(st);
        }
        let err_obj = ev
            .get("error")
            .or_else(|| ev.get("response").and_then(|r| r.get("error")));
        let non_empty_code = err_obj
            .and_then(|e| e.get("code"))
            .or_else(|| ev.get("code"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty());
        let non_empty_message = err_obj
            .and_then(|e| e.get("message"))
            .or_else(|| ev.get("message"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty());
        if let Some(code_or_type) = err_obj
            .and_then(extract_error_code)
            .or_else(|| non_empty_code.map(ToString::to_string))
        {
            self.error_code = Some(code_or_type);
        }
        if non_empty_code.is_some() || non_empty_message.is_some() || err_status.is_some() {
            self.completed_status = Some("failed".to_string());
        }
    }

    pub(super) fn apply_response_object(&mut self, resp: &Value, tap: Option<&WireTap>) {
        if let Some(id) = resp
            .get("id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            self.response_id = Some(id.to_string());
        }
        if let Some(usage) = resp.get("usage").filter(|u| u.is_object()) {
            self.usage = extract_usage(usage);
            self.saw_usage = true;
        }
        if !self.saw_output_item_done {
            if let Some(arr) = resp.get("output").and_then(Value::as_array) {
                for item in arr {
                    self.observe_completed_item(item, tap);
                }
                self.saw_output_item_done = true;
            }
        }
    }

    pub(crate) fn observe_json_document(&mut self, raw: &[u8], tap: Option<&WireTap>) {
        let Ok(doc) = serde_json::from_slice::<Value>(raw) else {
            return;
        };
        if let Some(err) = doc.get("error").filter(|e| !e.is_null()) {
            self.error_code = extract_error_code(err);
            self.turn_state = None;
            self.completed_status = Some("failed".to_string());
            return;
        }
        if self.http_error_status.is_some() {
            self.error_code = extract_error_code(&doc);
            self.turn_state = None;
            self.completed_status = Some("failed".to_string());
            return;
        }
        self.apply_response_object(&doc, tap);
        let status_str = doc
            .get("status")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty());
        self.completed_status = Some(match status_str {
            Some("failed") => {
                self.turn_state = None;
                "failed".to_string()
            }
            Some("incomplete") => {
                let reason = doc
                    .get("incomplete_details")
                    .and_then(|d| d.get("reason"))
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty());
                self.incomplete_reason = reason.map(ToString::to_string);
                if reason == Some("interrupted") {
                    "interrupted".to_string()
                } else {
                    if self.error_code.is_none() {
                        self.error_code = reason.map(ToString::to_string);
                    }
                    "incomplete".to_string()
                }
            }
            Some("cancelled" | "interrupted") => "interrupted".to_string(),
            _ => "completed".to_string(),
        });
    }

    pub(crate) fn into_event(self, default_incomplete_status: &'static str) -> TurnDoneEvent {
        let duration_ms = self.started_at.elapsed().as_millis() as u64;
        let completed_status = self.completed_status.unwrap_or_else(|| {
            if self.interrupt_requested {
                "interrupted".to_string()
            } else {
                default_incomplete_status.to_string()
            }
        });
        let turn_state = if completed_status == "failed" {
            None
        } else {
            self.turn_state
        };
        TurnDoneEvent {
            kind: "turn_done",
            transport: self.transport,
            status: self.status,
            account_id: self.ctx.account_id,
            proxy_fp: self.ctx.proxy_fp,
            thread_id: self.ctx.thread_id,
            logical_thread_id: self.ctx.logical_thread_id,
            turn_id: self.ctx.turn_id,
            request_kind: self.ctx.request_kind,
            response_id: self.response_id,
            turn_state,
            models_etag: self.models_etag,
            completed_status,
            incomplete_reason: self.incomplete_reason,
            error_code: self.error_code,
            http_error_status: self.http_error_status,
            ttft_ms: self.ttft_ms,
            ttfm_ms: self.ttfm_ms,
            duration_ms,
            connect_ms: self.connect_ms,
            ws_conn_id: self.ws_conn_id,
            ws_pending_key: String::new(),
            ws_timing: self.ws_timing,
            usage: self.saw_usage.then_some(self.usage),
            tools: Some(self.tools),
            has_pending_tool_calls: self.has_pending_tool_calls,
            compaction_completed: self.compaction_completed,
            observed_tools: self.observed_tools,
            web_search_calls: self.web_search_calls,
            image_gen_calls: self.image_gen_calls,
            web_search_ids: self.web_search_ids,
            image_generation_ids: self.image_generation_ids,
            stream_events: self.stream_events.into_summary(),
            reasoning_items: self.reasoning.into_items(),
            rate_limits: self.rate_limits.into_option(),
            retry_count: self.retry_count,
            rectified_enc_hashes: self.rectified_enc_hashes,
        }
    }
}
