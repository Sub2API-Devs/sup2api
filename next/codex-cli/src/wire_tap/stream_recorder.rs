//! `codex.sse_event` / `codex.websocket.event` histogram recorder and JSON payload
//! extractors aligned with `codex-rs/otel/src/events/session_telemetry.rs:1084-1171`.

use std::borrow::Cow;
use std::collections::BTreeMap;

use serde_json::{Map, Value};

use super::events::{
    ObservedRateLimits, StreamEventsSummary, StreamKindDurationWire, TurnUsage, WsTiming,
};
use super::MILLISECOND_DURATION_BOUNDARIES;

const MAX_STREAM_EVENT_KINDS: usize = 64;
pub(crate) const WS_TIMING_KIND: &str = "responsesapi.websocket_timing";
pub(crate) const RATE_LIMITS_KIND: &str = "codex.rate_limits";
const MILLIS_TIMESTAMP_THRESHOLD: i64 = 100_000_000_000;
const MILLIS_TIMESTAMP_THRESHOLD_F64: f64 = 100_000_000_000.0;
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
            | RATE_LIMITS_KIND
            | "error"
    )
}

struct DurationHistogram {
    count: u64,
    sum_ms: f64,
    min_ms: f64,
    max_ms: f64,
    buckets: [u64; 35],
}

impl Default for DurationHistogram {
    fn default() -> Self {
        Self {
            count: 0,
            sum_ms: 0.0,
            min_ms: 0.0,
            max_ms: 0.0,
            buckets: [0u64; 35],
        }
    }
}

impl DurationHistogram {
    fn observe(&mut self, ms: f64, bucket: usize) {
        if self.count == 0 {
            self.min_ms = ms;
            self.max_ms = ms;
        } else {
            if ms < self.min_ms {
                self.min_ms = ms;
            }
            if ms > self.max_ms {
                self.max_ms = ms;
            }
        }
        self.count += 1;
        self.sum_ms += ms;
        self.buckets[bucket] += 1;
    }

    fn into_wire(self) -> StreamKindDurationWire {
        StreamKindDurationWire {
            count: self.count,
            sum_ms: self.sum_ms,
            min_ms: self.min_ms,
            max_ms: self.max_ms,
            buckets: self.buckets.to_vec(),
        }
    }
}

#[derive(Default)]
pub(crate) struct StreamEventsRecorder {
    total: DurationHistogram,
    kinds: BTreeMap<String, DurationHistogram>,
    failed_kinds: BTreeMap<String, DurationHistogram>,
}

impl StreamEventsRecorder {
    pub(crate) fn record(&mut self, kind: &str, success: bool, elapsed_ms: f64) {
        let ms = if elapsed_ms.is_finite() && elapsed_ms >= 0.0 {
            elapsed_ms
        } else {
            0.0
        };
        let bucket = MILLISECOND_DURATION_BOUNDARIES.partition_point(|&b| b < ms);
        self.total.observe(ms, bucket);

        let map = if success {
            &mut self.kinds
        } else {
            &mut self.failed_kinds
        };
        if let Some(hist) = map.get_mut(kind) {
            hist.observe(ms, bucket);
        } else if map.len() < MAX_STREAM_EVENT_KINDS {
            let mut hist = DurationHistogram::default();
            hist.observe(ms, bucket);
            map.insert(kind.to_string(), hist);
        } else {
            map.entry("other".to_string())
                .or_default()
                .observe(ms, bucket);
        }
    }

    pub(crate) fn into_summary(self) -> Option<StreamEventsSummary> {
        if self.total.count == 0 {
            return None;
        }
        let mut counts = BTreeMap::new();
        let mut kind_durations = BTreeMap::new();
        for (k, hist) in self.kinds {
            counts.insert(k.clone(), hist.count);
            kind_durations.insert(k, hist.into_wire());
        }
        let mut failed_counts = BTreeMap::new();
        let mut failed_kind_durations = BTreeMap::new();
        for (k, hist) in self.failed_kinds {
            failed_counts.insert(k.clone(), hist.count);
            failed_kind_durations.insert(k, hist.into_wire());
        }
        Some(StreamEventsSummary {
            counts,
            failed_counts,
            duration_count: self.total.count,
            duration_sum_ms: self.total.sum_ms,
            duration_min_ms: self.total.min_ms,
            duration_max_ms: self.total.max_ms,
            duration_buckets: self.total.buckets.to_vec(),
            kind_durations,
            failed_kind_durations,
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

fn normalize_non_negative_f64(v: f64) -> Option<f64> {
    if !v.is_finite() || v < 0.0 {
        return None;
    }
    Some(if v == 0.0 { 0.0 } else { v })
}

fn parse_non_negative_f64_str(raw: &str) -> Option<f64> {
    raw.trim()
        .parse::<f64>()
        .ok()
        .and_then(normalize_non_negative_f64)
}

fn parse_positive_i64_str(raw: &str) -> Option<i64> {
    raw.trim().parse::<i64>().ok().filter(|&v| v > 0)
}

fn normalize_reset_unix_i64(v: i64) -> Option<i64> {
    if v <= 0 {
        return None;
    }
    let secs = if v > MILLIS_TIMESTAMP_THRESHOLD {
        v / 1000
    } else {
        v
    };
    (secs > 0).then_some(secs)
}

fn normalize_reset_unix_f64(v: f64) -> Option<i64> {
    if !v.is_finite() || v <= 0.0 {
        return None;
    }
    let secs = if v > MILLIS_TIMESTAMP_THRESHOLD_F64 {
        v / 1000.0
    } else {
        v
    };
    if secs >= (i64::MAX as f64) {
        return None;
    }
    let truncated = secs as i64;
    (truncated > 0).then_some(truncated)
}

fn parse_reset_at_str(raw: &str) -> Option<i64> {
    let s = raw.trim();
    if s.is_empty() {
        return None;
    }
    if let Ok(n) = s.parse::<i64>() {
        return normalize_reset_unix_i64(n);
    }
    s.parse::<f64>().ok().and_then(normalize_reset_unix_f64)
}

fn parse_bool_str(raw: &str) -> Option<bool> {
    let s = raw.trim();
    if s.eq_ignore_ascii_case("true") || s == "1" {
        Some(true)
    } else if s.eq_ignore_ascii_case("false") || s == "0" {
        Some(false)
    } else {
        None
    }
}

fn parse_non_empty_str(raw: &str) -> Option<String> {
    let s = raw.trim();
    (!s.is_empty()).then(|| s.to_string())
}

pub(crate) fn extract_rate_limits_by_header<'a, F>(get: F) -> Option<ObservedRateLimits>
where
    F: Fn(&str) -> Option<Cow<'a, str>>,
{
    ObservedRateLimits {
        primary_used_percent: get("x-codex-primary-used-percent")
            .and_then(|v| parse_non_negative_f64_str(&v)),
        primary_window_minutes: get("x-codex-primary-window-minutes")
            .and_then(|v| parse_positive_i64_str(&v)),
        primary_reset_at: get("x-codex-primary-reset-at").and_then(|v| parse_reset_at_str(&v)),
        secondary_used_percent: get("x-codex-secondary-used-percent")
            .and_then(|v| parse_non_negative_f64_str(&v)),
        secondary_window_minutes: get("x-codex-secondary-window-minutes")
            .and_then(|v| parse_positive_i64_str(&v)),
        secondary_reset_at: get("x-codex-secondary-reset-at").and_then(|v| parse_reset_at_str(&v)),
        credits_has_credits: get("x-codex-credits-has-credits").and_then(|v| parse_bool_str(&v)),
        credits_unlimited: get("x-codex-credits-unlimited").and_then(|v| parse_bool_str(&v)),
        credits_balance: get("x-codex-credits-balance").and_then(|v| parse_non_empty_str(&v)),
        reached_type: get("x-codex-rate-limit-reached-type").and_then(|v| parse_non_empty_str(&v)),
    }
    .into_option()
}

fn json_header_cow<'a>(headers_obj: &'a Map<String, Value>, target: &str) -> Option<Cow<'a, str>> {
    let val = headers_obj
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case(target))
        .map(|(_, v)| v)?;
    let item = match val {
        Value::Array(arr) => arr.first()?,
        other => other,
    };
    match item {
        Value::String(s) => Some(Cow::Borrowed(s.as_str())),
        Value::Number(n) => Some(Cow::Owned(n.to_string())),
        Value::Bool(b) => Some(Cow::Borrowed(if *b { "true" } else { "false" })),
        _ => None,
    }
}

pub(crate) fn extract_rate_limits_from_json_headers(
    headers_obj: &Map<String, Value>,
) -> Option<ObservedRateLimits> {
    if headers_obj.is_empty() {
        return None;
    }
    extract_rate_limits_by_header(|target| json_header_cow(headers_obj, target))
}

fn json_positive_i64(val: Option<&Value>) -> Option<i64> {
    let v = val?;
    if let Some(n) = v.as_i64() {
        return (n > 0).then_some(n);
    }
    let f = v.as_f64()?;
    if f.is_finite() && f > 0.0 && f.fract() == 0.0 && f < (i64::MAX as f64) {
        Some(f as i64)
    } else {
        None
    }
}

fn json_window_minutes(win: &Value) -> Option<i64> {
    if let Some(mins) = json_positive_i64(win.get("window_minutes")) {
        return Some(mins);
    }
    let secs = win.get("limit_window_seconds").and_then(Value::as_f64)?;
    if !secs.is_finite() || secs < 60.0 {
        return None;
    }
    let mins = (secs / 60.0).round();
    if mins >= (i64::MAX as f64) {
        return None;
    }
    let n = mins as i64;
    (n > 0).then_some(n)
}

fn json_reset_at(val: Option<&Value>) -> Option<i64> {
    let v = val?;
    if let Some(n) = v.as_i64() {
        return normalize_reset_unix_i64(n);
    }
    if let Some(u) = v.as_u64() {
        return i64::try_from(u).ok().and_then(normalize_reset_unix_i64);
    }
    v.as_f64().and_then(normalize_reset_unix_f64)
}

fn parse_rate_limit_window(win: &Value) -> (Option<f64>, Option<i64>, Option<i64>) {
    let used_percent = win
        .get("used_percent")
        .and_then(Value::as_f64)
        .and_then(normalize_non_negative_f64);
    let window_minutes = json_window_minutes(win);
    let reset_at = json_reset_at(win.get("reset_at").or_else(|| win.get("resets_at")));
    (used_percent, window_minutes, reset_at)
}

fn json_credits_balance(val: Option<&Value>) -> Option<String> {
    match val? {
        Value::String(s) => parse_non_empty_str(s),
        Value::Number(n) => Some(n.to_string()),
        _ => None,
    }
}

fn json_reached_type(val: Option<&Value>) -> Option<String> {
    match val? {
        Value::String(s) => parse_non_empty_str(s),
        Value::Object(obj) => obj
            .get("type")
            .and_then(Value::as_str)
            .and_then(parse_non_empty_str),
        _ => None,
    }
}

pub(crate) fn parse_rate_limits_event(ev: &Value, dst: &mut ObservedRateLimits) {
    let rl = ev
        .get("rate_limits")
        .filter(|v| v.is_object())
        .unwrap_or(ev);
    let primary = rl
        .get("primary")
        .filter(|v| v.is_object())
        .or_else(|| rl.get("primary_window").filter(|v| v.is_object()));
    let secondary = rl
        .get("secondary")
        .filter(|v| v.is_object())
        .or_else(|| rl.get("secondary_window").filter(|v| v.is_object()));
    let (primary_used_percent, primary_window_minutes, primary_reset_at) =
        primary.map_or((None, None, None), parse_rate_limit_window);
    let (secondary_used_percent, secondary_window_minutes, secondary_reset_at) =
        secondary.map_or((None, None, None), parse_rate_limit_window);

    let credits = rl.get("credits").filter(|v| v.is_object());
    let credits_has_credits = credits
        .and_then(|c| c.get("has_credits"))
        .and_then(Value::as_bool);
    let credits_unlimited = credits
        .and_then(|c| c.get("unlimited"))
        .and_then(Value::as_bool);
    let credits_balance = credits.and_then(|c| json_credits_balance(c.get("balance")));
    let reached_type = json_reached_type(rl.get("rate_limit_reached_type"))
        .or_else(|| json_reached_type(ev.get("rate_limit_reached_type")));

    dst.merge_from(ObservedRateLimits {
        primary_used_percent,
        primary_window_minutes,
        primary_reset_at,
        secondary_used_percent,
        secondary_window_minutes,
        secondary_reset_at,
        credits_has_credits,
        credits_unlimited,
        credits_balance,
        reached_type,
    });
}
