//! `codex.sse_event` / `codex.websocket.event` histogram recorder and JSON payload
//! extractors aligned with `codex-rs/otel/src/events/session_telemetry.rs:1084-1171`.

use std::collections::BTreeMap;

use serde_json::{Map, Value};

use super::events::{StreamEventsSummary, TurnUsage, WsTiming};
use super::MILLISECOND_DURATION_BOUNDARIES;

const MAX_STREAM_EVENT_KINDS: usize = 64;
pub(crate) const WS_TIMING_KIND: &str = "responsesapi.websocket_timing";
const WS_TIMING_METRICS_FIELD: &str = "timing_metrics";
const WS_OVERHEAD_FIELD: &str = "responses_duration_excl_engine_and_client_tool_time_ms";
const WS_INFERENCE_FIELD: &str = "engine_service_total_ms";
const WS_ENGINE_IAPI_TTFT_FIELD: &str = "engine_iapi_ttft_total_ms";
const WS_ENGINE_SERVICE_TTFT_FIELD: &str = "engine_service_ttft_total_ms";
const WS_ENGINE_IAPI_TBT_FIELD: &str = "engine_iapi_tbt_across_engine_calls_ms";
const WS_ENGINE_SERVICE_TBT_FIELD: &str = "engine_service_tbt_across_engine_calls_ms";

pub(crate) fn is_structural_event_kind(kind: &str) -> bool {
    matches!(
        kind,
        "response.output_item.added"
            | "response.output_item.done"
            | "response.completed"
            | "response.incomplete"
            | "response.failed"
            | "response.done"
            | "response.created"
            | "response.in_progress"
            | "response.metadata"
            | "codex.response.metadata"
            | WS_TIMING_KIND
            | "error"
    )
}

pub(crate) struct StreamEventsRecorder {
    counts: BTreeMap<String, u64>,
    failed_counts: BTreeMap<String, u64>,
    duration_count: u64,
    duration_sum_ms: f64,
    duration_min_ms: f64,
    duration_max_ms: f64,
    duration_buckets: [u64; 35],
}

impl Default for StreamEventsRecorder {
    fn default() -> Self {
        Self {
            counts: BTreeMap::new(),
            failed_counts: BTreeMap::new(),
            duration_count: 0,
            duration_sum_ms: 0.0,
            duration_min_ms: 0.0,
            duration_max_ms: 0.0,
            duration_buckets: [0u64; 35],
        }
    }
}

impl StreamEventsRecorder {
    pub(crate) fn record(&mut self, kind: &str, success: bool, elapsed_ms: f64) {
        let ms = if elapsed_ms.is_finite() && elapsed_ms >= 0.0 {
            elapsed_ms
        } else {
            0.0
        };
        let map = if success {
            &mut self.counts
        } else {
            &mut self.failed_counts
        };
        if let Some(c) = map.get_mut(kind) {
            *c += 1;
        } else if map.len() < MAX_STREAM_EVENT_KINDS {
            map.insert(kind.to_string(), 1);
        } else {
            *map.entry("other".to_string()).or_insert(0) += 1;
        }

        if self.duration_count == 0 {
            self.duration_min_ms = ms;
            self.duration_max_ms = ms;
        } else {
            if ms < self.duration_min_ms {
                self.duration_min_ms = ms;
            }
            if ms > self.duration_max_ms {
                self.duration_max_ms = ms;
            }
        }
        self.duration_count += 1;
        self.duration_sum_ms += ms;
        let bucket = MILLISECOND_DURATION_BOUNDARIES.partition_point(|&b| b < ms);
        self.duration_buckets[bucket] += 1;
    }

    pub(crate) fn into_summary(self) -> Option<StreamEventsSummary> {
        if self.duration_count == 0 {
            return None;
        }
        Some(StreamEventsSummary {
            counts: self.counts,
            failed_counts: self.failed_counts,
            duration_count: self.duration_count,
            duration_sum_ms: self.duration_sum_ms,
            duration_min_ms: self.duration_min_ms,
            duration_max_ms: self.duration_max_ms,
            duration_buckets: self.duration_buckets.to_vec(),
        })
    }
}

fn f64_ms_value(value: Option<&Value>) -> Option<f64> {
    let v = value?;
    let ms = v
        .as_f64()
        .or_else(|| v.as_i64().map(|n| n as f64))
        .or_else(|| v.as_u64().map(|n| n as f64))?;
    (ms.is_finite() && ms >= 0.0).then_some(ms.min(u64::MAX as f64))
}

fn u64_ms_value(value: Option<&Value>) -> Option<u64> {
    f64_ms_value(value).map(|ms| ms.round() as u64)
}

pub(crate) fn parse_ws_timing(ev: &Value, dst: &mut WsTiming) {
    let tm = ev.get(WS_TIMING_METRICS_FIELD).unwrap_or(ev);
    if let Some(v) = u64_ms_value(tm.get(WS_OVERHEAD_FIELD).or_else(|| tm.get("overhead_ms"))) {
        dst.overhead_ms = Some(v);
    }
    if let Some(v) = u64_ms_value(
        tm.get(WS_INFERENCE_FIELD)
            .or_else(|| tm.get("inference_ms")),
    ) {
        dst.inference_ms = Some(v);
    }
    if let Some(v) = u64_ms_value(
        tm.get(WS_ENGINE_IAPI_TTFT_FIELD)
            .or_else(|| tm.get("engine_iapi_ttft_ms")),
    ) {
        dst.engine_iapi_ttft_ms = Some(v);
    }
    if let Some(v) = u64_ms_value(
        tm.get(WS_ENGINE_SERVICE_TTFT_FIELD)
            .or_else(|| tm.get("engine_service_ttft_ms")),
    ) {
        dst.engine_service_ttft_ms = Some(v);
    }
    if let Some(v) = f64_ms_value(
        tm.get(WS_ENGINE_IAPI_TBT_FIELD)
            .or_else(|| tm.get("engine_iapi_tbt_ms")),
    ) {
        dst.engine_iapi_tbt_ms = Some(v);
    }
    if let Some(v) = f64_ms_value(
        tm.get(WS_ENGINE_SERVICE_TBT_FIELD)
            .or_else(|| tm.get("engine_service_tbt_ms")),
    ) {
        dst.engine_service_tbt_ms = Some(v);
    }
}

pub(crate) fn json_header_value(headers_obj: &Map<String, Value>, target: &str) -> Option<String> {
    for (k, v) in headers_obj {
        if k.eq_ignore_ascii_case(target) {
            let raw = match v {
                Value::String(s) => Some(s.as_str()),
                Value::Array(arr) => arr.first().and_then(Value::as_str),
                _ => None,
            };
            return raw
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string);
        }
    }
    None
}

fn item_has_non_empty_text(arr: Option<&Value>, allow_refusal: bool) -> bool {
    arr.and_then(Value::as_array).is_some_and(|parts| {
        parts.iter().any(|p| {
            let val = if allow_refusal {
                p.get("text").or_else(|| p.get("refusal"))
            } else {
                p.get("text")
            };
            val.and_then(Value::as_str).is_some_and(|s| !s.is_empty())
        })
    })
}

pub(crate) fn item_records_ttft(item: &Value) -> bool {
    let typ = item
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    match typ {
        "local_shell_call"
        | "function_call"
        | "custom_tool_call"
        | "tool_search_call"
        | "web_search_call"
        | "image_generation_call"
        | "compaction"
        | "compaction_summary"
        | "context_compaction" => true,
        "" | "message" => item_has_non_empty_text(item.get("content"), true),
        "reasoning" => {
            item_has_non_empty_text(item.get("summary"), false)
                || item_has_non_empty_text(item.get("content"), false)
        }
        _ => false,
    }
}

pub(crate) fn item_is_assistant_message(item: &Value) -> bool {
    let typ = item
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    typ == "message"
        && matches!(
            item.get("role").and_then(Value::as_str).map(str::trim),
            None | Some("" | "assistant")
        )
}

pub(crate) fn extract_usage(usage_val: &Value) -> TurnUsage {
    let input_tokens = usage_val
        .get("input_tokens")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    let cached_input_tokens = usage_val
        .get("input_tokens_details")
        .and_then(|d| d.get("cached_tokens"))
        .and_then(Value::as_i64)
        .or_else(|| usage_val.get("cached_input_tokens").and_then(Value::as_i64))
        .unwrap_or(0);
    let cache_write_input_tokens = usage_val
        .get("input_tokens_details")
        .and_then(|d| d.get("cache_write_tokens"))
        .and_then(Value::as_i64)
        .or_else(|| {
            usage_val
                .get("cache_write_input_tokens")
                .and_then(Value::as_i64)
        })
        .unwrap_or(0);
    let output_tokens = usage_val
        .get("output_tokens")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    let reasoning_output_tokens = usage_val
        .get("output_tokens_details")
        .and_then(|d| d.get("reasoning_tokens"))
        .and_then(Value::as_i64)
        .or_else(|| {
            usage_val
                .get("reasoning_output_tokens")
                .and_then(Value::as_i64)
        })
        .unwrap_or(0);
    let total_tokens = usage_val
        .get("total_tokens")
        .and_then(Value::as_i64)
        .unwrap_or(input_tokens + output_tokens);

    TurnUsage {
        input_tokens,
        cached_input_tokens,
        cache_write_input_tokens,
        output_tokens,
        reasoning_output_tokens,
        total_tokens,
    }
}

pub(crate) fn extract_error_code(err_obj: &Value) -> Option<String> {
    err_obj
        .get("code")
        .and_then(Value::as_str)
        .or_else(|| err_obj.get("type").and_then(Value::as_str))
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}
