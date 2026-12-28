//! Per-turn streaming state accumulator (`TurnAccumulator`).

use std::time::Instant;

use serde::de::IgnoredAny;
use serde_json::Value;

use super::events::{
    EncItemsEvent, ObservedEncBinding, ObservedImageGenCall, ObservedRateLimits, ObservedToolCall,
    ObservedWebSearchCall, TurnStartedEvent, TurnTools, TurnUsage, WsTiming,
};
use super::obs_ctx::ObsCtx;
pub(crate) use super::stream_recorder::extract_error_code;
use super::stream_recorder::{
    extract_rate_limits_from_json_headers, is_structural_event_kind, item_is_assistant_message,
    item_records_ttft, json_header_value, parse_rate_limits_event, parse_ws_timing,
    StreamEventsRecorder, RATE_LIMITS_KIND, WS_TIMING_KIND,
};
use super::tool_classify::classify_tool_item;
use super::WireTap;
use crate::json_scan::extract_event_type_fast;
use crate::stream_decode::ReasoningAnchorExtractor;

pub(crate) struct TurnAccumulator {
    pub(super) transport: &'static str,
    pub(super) status: u16,
    pub(super) ctx: ObsCtx,
    pub(super) ws_conn_id: Option<String>,
    pub(super) started_at: Instant,
    pub(super) attempt_started_at: Instant,
    last_frame_at: Instant,
    pub(super) connect_ms: Option<u64>,
    pub(super) ttft_ms: Option<u64>,
    pub(super) ttfm_ms: Option<u64>,
    pub(crate) response_id: Option<String>,
    pub(super) turn_state: Option<String>,
    pub(super) models_etag: Option<String>,
    emitted_turn_started: bool,
    emitted_turn_started_response_id: bool,
    emitted_turn_started_turn_state: bool,
    pub(super) completed_status: Option<String>,
    pub(super) incomplete_reason: Option<String>,
    pub(super) error_code: Option<String>,
    pub(super) http_error_status: Option<u16>,
    pub(super) ws_timing: WsTiming,
    pub(super) usage: TurnUsage,
    pub(super) saw_usage: bool,
    pub(super) tools: TurnTools,
    pub(super) observed_tools: Vec<ObservedToolCall>,
    pub(super) web_search_calls: Vec<ObservedWebSearchCall>,
    pub(super) image_gen_calls: Vec<ObservedImageGenCall>,
    pub(super) has_pending_tool_calls: bool,
    pub(super) compaction_completed: bool,
    pub(super) web_search_ids: Vec<String>,
    pub(super) image_generation_ids: Vec<String>,
    pub(super) saw_output_item_done: bool,
    pub(super) stream_events: StreamEventsRecorder,
    pub(super) reasoning: ReasoningAnchorExtractor,
    pub(super) rate_limits: ObservedRateLimits,
    pub(super) retry_count: u32,
    pub(super) rectified_enc_hashes: Vec<String>,
    pub(crate) interrupt_requested: bool,
}

impl TurnAccumulator {
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn new(
        transport: &'static str,
        status: u16,
        ctx: ObsCtx,
        started_at: Instant,
        first_frame_baseline: Instant,
        connect_ms: Option<u64>,
        initial_turn_state: Option<String>,
        initial_models_etag: Option<String>,
    ) -> Self {
        let http_error_status = (!(200..300).contains(&status) && status != 101).then_some(status);
        Self {
            transport,
            status,
            ctx,
            ws_conn_id: None,
            started_at,
            attempt_started_at: started_at,
            last_frame_at: first_frame_baseline,
            connect_ms,
            ttft_ms: None,
            ttfm_ms: None,
            response_id: None,
            turn_state: if http_error_status.is_some() {
                None
            } else {
                initial_turn_state
            },
            models_etag: initial_models_etag,
            emitted_turn_started: false,
            emitted_turn_started_response_id: false,
            emitted_turn_started_turn_state: false,
            completed_status: http_error_status.map(|_| "failed".to_string()),
            incomplete_reason: None,
            error_code: None,
            http_error_status,
            ws_timing: WsTiming::default(),
            usage: TurnUsage::default(),
            saw_usage: false,
            tools: TurnTools::default(),
            observed_tools: Vec::new(),
            web_search_calls: Vec::new(),
            image_gen_calls: Vec::new(),
            has_pending_tool_calls: false,
            compaction_completed: false,
            web_search_ids: Vec::new(),
            image_generation_ids: Vec::new(),
            saw_output_item_done: false,
            stream_events: StreamEventsRecorder::default(),
            reasoning: ReasoningAnchorExtractor::default(),
            rate_limits: ObservedRateLimits::default(),
            retry_count: 0,
            rectified_enc_hashes: Vec::new(),
            interrupt_requested: false,
        }
    }

    pub(crate) fn with_rectify_observation(
        mut self,
        attempt_started_at: Instant,
        retry_count: u32,
        rectified_enc_hashes: Vec<String>,
    ) -> Self {
        self.attempt_started_at = attempt_started_at;
        self.retry_count = retry_count;
        self.rectified_enc_hashes = rectified_enc_hashes;
        self
    }

    fn maybe_emit_turn_started(&mut self, tap: &WireTap) {
        if self.http_error_status.is_some()
            || self.ctx.account_id <= 0
            || (self.ctx.thread_id.is_none() && self.ctx.turn_id.is_none())
            || (self.response_id.is_none() && self.turn_state.is_none())
        {
            return;
        }
        let has_new_response_id =
            !self.emitted_turn_started_response_id && self.response_id.is_some();
        let has_new_turn_state = !self.emitted_turn_started_turn_state && self.turn_state.is_some();
        if self.emitted_turn_started && !has_new_response_id && !has_new_turn_state {
            return;
        }
        self.emitted_turn_started = true;
        if self.response_id.is_some() {
            self.emitted_turn_started_response_id = true;
        }
        if self.turn_state.is_some() {
            self.emitted_turn_started_turn_state = true;
        }
        tap.emit_turn_started(TurnStartedEvent {
            kind: "turn_started",
            transport: self.transport,
            status: self.status,
            account_id: self.ctx.account_id,
            proxy_fp: self.ctx.proxy_fp.clone(),
            thread_id: self.ctx.thread_id.clone(),
            logical_thread_id: self.ctx.logical_thread_id.clone(),
            turn_id: self.ctx.turn_id.clone(),
            request_kind: self.ctx.request_kind.clone(),
            response_id: self.response_id.clone(),
            turn_state: self.turn_state.clone(),
            models_etag: self.models_etag.clone(),
            ws_conn_id: self.ws_conn_id.clone(),
        });
    }

    pub(super) fn observe_completed_item(&mut self, item: &Value, tap: Option<&WireTap>) {
        let records_ttft = self.ttft_ms.is_none() && item_records_ttft(item);
        let records_ttfm = self.ttfm_ms.is_none() && item_is_assistant_message(item);
        self.record_milestones_if_vacant(records_ttft, records_ttfm);
        let typ = item
            .get("type")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim();
        match typ {
            "function_call" | "custom_tool_call" | "local_shell_call" | "mcp_tool_call"
            | "tool_search_call" => {
                self.has_pending_tool_calls = true;
            }
            "compaction" | "compaction_summary" | "context_compaction" => {
                self.compaction_completed = true;
            }
            _ => {}
        }
        classify_tool_item(
            &mut self.tools,
            &mut self.observed_tools,
            &mut self.web_search_calls,
            &mut self.image_gen_calls,
            &mut self.web_search_ids,
            &mut self.image_generation_ids,
            item,
        );
        let (_, new_bindings) = self.reasoning.observe_output_item_with_bindings(item);
        if self.ctx.account_id > 0 && !new_bindings.is_empty() {
            if let Some(tap) = tap {
                let enc_items = new_bindings
                    .into_iter()
                    .map(|(h, id)| ObservedEncBinding { h, id })
                    .collect();
                tap.emit_enc_items(EncItemsEvent {
                    kind: "enc_items",
                    account_id: self.ctx.account_id,
                    enc_items,
                });
            }
        }
    }

    fn record_milestones_if_vacant(&mut self, record_ttft: bool, record_ttfm: bool) {
        let want_ttft = record_ttft && self.ttft_ms.is_none();
        let want_ttfm = record_ttfm && self.ttfm_ms.is_none();
        if !want_ttft && !want_ttfm {
            return;
        }
        let elapsed = self.attempt_started_at.elapsed().as_millis() as u64;
        if want_ttft {
            self.ttft_ms = Some(elapsed);
        }
        if want_ttfm {
            self.ttfm_ms = Some(elapsed);
        }
    }

    pub(crate) fn record_stream_frame(&mut self, kind: &str, success: bool) {
        let now = Instant::now();
        let elapsed_ms = now
            .saturating_duration_since(self.last_frame_at)
            .as_secs_f64()
            * 1000.0;
        self.last_frame_at = now;
        self.stream_events.record(kind, success, elapsed_ms);
    }

    fn observe_fast_non_structural(
        &mut self,
        dispatch_kind: &str,
        metric_kind: &str,
        payload: &str,
    ) {
        if serde_json::from_str::<IgnoredAny>(payload).is_err() {
            self.record_stream_frame(metric_kind, false);
            return;
        }
        self.record_stream_frame(metric_kind, metric_kind != "response.failed");
        match dispatch_kind {
            "response.output_text.delta" => self.record_milestones_if_vacant(true, true),
            "response.reasoning_summary_text.delta"
            | "response.reasoning_summary_text.done"
            | "response.reasoning_text.delta" => self.record_milestones_if_vacant(true, false),
            _ => {}
        }
    }

    fn observe_response_metadata(&mut self, ev: &Value, tap: &WireTap) {
        if let Some(headers) = ev.get("headers").and_then(Value::as_object) {
            if self.turn_state.is_none() {
                self.turn_state = json_header_value(headers, "x-codex-turn-state");
            }
            if let Some(etag) = json_header_value(headers, "x-models-etag") {
                self.models_etag = Some(etag);
            }
            if let Some(rl) = extract_rate_limits_from_json_headers(headers) {
                self.rate_limits.merge_from(rl);
            }
        }
        self.maybe_emit_turn_started(tap);
    }

    fn observe_response_created(&mut self, ev: &Value, tap: &WireTap) {
        if let Some(resp) = ev.get("response") {
            if let Some(id) = resp
                .get("id")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                self.response_id = Some(id.to_string());
            }
            if self.turn_state.is_none() {
                if let Some(headers) = resp.get("headers").and_then(Value::as_object) {
                    self.turn_state = json_header_value(headers, "x-codex-turn-state");
                }
            }
        }
        self.maybe_emit_turn_started(tap);
    }

    fn observe_response_incomplete(&mut self, ev: &Value, tap: &WireTap) {
        let mut reason = None;
        if let Some(resp) = ev.get("response") {
            self.apply_response_object(resp, Some(tap));
            reason = resp
                .get("incomplete_details")
                .and_then(|d| d.get("reason"))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string);
        }
        self.incomplete_reason = reason.clone();
        if reason.as_deref() == Some("interrupted") {
            self.completed_status = Some("interrupted".to_string());
            return;
        }
        self.completed_status = Some("incomplete".to_string());
        if self.error_code.is_none() {
            self.error_code = reason;
        }
    }

    fn observe_structural_event(&mut self, kind: &str, ev: &Value, tap: &WireTap) -> bool {
        match kind {
            "response.output_item.added" => {
                if let Some(item) = ev.get("item") {
                    let records_ttft = self.ttft_ms.is_none() && item_records_ttft(item);
                    let records_ttfm = self.ttfm_ms.is_none() && item_is_assistant_message(item);
                    self.record_milestones_if_vacant(records_ttft, records_ttfm);
                }
                false
            }
            "response.output_item.done" => {
                if let Some(item) = ev.get("item") {
                    self.saw_output_item_done = true;
                    self.observe_completed_item(item, Some(tap));
                }
                false
            }
            "response.metadata" | "codex.response.metadata" => {
                self.observe_response_metadata(ev, tap);
                false
            }
            WS_TIMING_KIND => {
                parse_ws_timing(ev, &mut self.ws_timing);
                false
            }
            RATE_LIMITS_KIND => {
                parse_rate_limits_event(ev, &mut self.rate_limits);
                false
            }
            "response.created" => {
                self.observe_response_created(ev, tap);
                false
            }
            "response.in_progress" => {
                if let Some(id) = ev
                    .get("response")
                    .and_then(|r| r.get("id"))
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    self.response_id = Some(id.to_string());
                }
                false
            }
            "response.completed" | "response.done" => {
                if let Some(resp) = ev.get("response") {
                    self.apply_response_object(resp, Some(tap));
                }
                if (200..300).contains(&self.status) || self.status == 101 {
                    self.error_code = None;
                    self.http_error_status = None;
                }
                self.completed_status = Some("completed".to_string());
                true
            }
            "response.incomplete" => {
                self.observe_response_incomplete(ev, tap);
                true
            }
            "response.failed" => {
                if self.http_error_status.is_none() {
                    self.http_error_status = Self::extract_error_status_u16(ev);
                }
                if let Some(resp) = ev.get("response") {
                    self.apply_response_object(resp, Some(tap));
                    if let Some(err) = resp.get("error") {
                        self.error_code = extract_error_code(err).or(self.error_code.take());
                    }
                }
                self.turn_state = None;
                self.completed_status = Some("failed".to_string());
                true
            }
            "error" => {
                self.observe_error_event(ev);
                false
            }
            _ => false,
        }
    }

    pub(crate) fn observe_payload(
        &mut self,
        sse_event: Option<&str>,
        payload: &str,
        tap: &WireTap,
    ) -> bool {
        let preferred_sse_kind = sse_event
            .map(str::trim)
            .filter(|e| !e.is_empty() && *e != "message");
        let fast_kind = extract_event_type_fast(payload);
        let fallback_untyped_kind = if sse_event.is_some() {
            "message"
        } else {
            "unknown"
        };
        let metric_kind = preferred_sse_kind
            .or(fast_kind.as_deref())
            .unwrap_or(fallback_untyped_kind);
        let dispatch_kind = fast_kind.as_deref().or(preferred_sse_kind).unwrap_or("");

        if dispatch_kind.is_empty() || !is_structural_event_kind(dispatch_kind) {
            self.observe_fast_non_structural(dispatch_kind, metric_kind, payload);
            return false;
        }

        if dispatch_kind == "response.output_item.added"
            && self.ttft_ms.is_some()
            && self.ttfm_ms.is_some()
        {
            let ok = serde_json::from_str::<IgnoredAny>(payload).is_ok();
            self.record_stream_frame(metric_kind, ok && metric_kind != "response.failed");
            return false;
        }

        let Ok(ev) = serde_json::from_str::<Value>(payload) else {
            self.record_stream_frame(metric_kind, false);
            return false;
        };
        let kind = ev
            .get("type")
            .and_then(Value::as_str)
            .or(preferred_sse_kind)
            .unwrap_or("");
        let is_failed_event = kind == "response.failed" || metric_kind == "response.failed";
        self.record_stream_frame(metric_kind, !is_failed_event);
        self.observe_structural_event(kind, &ev, tap)
    }
}
