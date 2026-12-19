//! Passive, non-blocking wire observation tap for `sub2api-codex-cli serve`.
//!
//! Emits single-line NDJSON records (`"kind": "headers"` and `"kind": "turn_done"`)
//! over a bounded `mpsc::channel(4096)` via `try_send` to a single dedicated OS
//! writer thread (`BufWriter<Stdout>`), never blocking Tokio worker threads or
//! WebSocket/SSE data paths.

use std::io::{BufWriter, Write};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::Instant;

use http::{header, HeaderMap};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use tokio::sync::mpsc;

use crate::cookies::proxy_fingerprint;
use crate::http_client::HttpRequestSpec;
use crate::reasoning_cache::{
    AnchoredReasoningItem, ReasoningAnchorExtractor, StreamDecoder, MAX_STREAM_LINE_BUFFER_BYTES,
};

pub const OBS_CTX_HEADER: &str = "x-sub2api-codex-obs-ctx";
pub const OBS_CTX_METADATA_KEY: &str = "__sub2api_obs_ctx";
pub const WIRE_TAP_QUEUE_CAPACITY: usize = 4096;

const SOFT_MAX_LINE_BYTES: usize = 250 * 1024;
const HARD_MAX_LINE_BYTES: usize = 256 * 1024;

const WS_TIMING_KIND: &str = "responsesapi.websocket_timing";
const WS_TIMING_METRICS_FIELD: &str = "timing_metrics";
const WS_OVERHEAD_FIELD: &str = "responses_duration_excl_engine_and_client_tool_time_ms";
const WS_INFERENCE_FIELD: &str = "engine_service_total_ms";
const WS_ENGINE_IAPI_TTFT_FIELD: &str = "engine_iapi_ttft_total_ms";
const WS_ENGINE_SERVICE_TTFT_FIELD: &str = "engine_service_ttft_total_ms";
const WS_ENGINE_IAPI_TBT_FIELD: &str = "engine_iapi_tbt_across_engine_calls_ms";
const WS_ENGINE_SERVICE_TBT_FIELD: &str = "engine_service_tbt_across_engine_calls_ms";

fn clean_opt_str(opt: Option<String>) -> Option<String> {
    opt.map(|s| s.trim().to_string()).filter(|s| !s.is_empty())
}

fn parse_account_id_from_scope(cookie_scope: Option<&str>) -> Option<i64> {
    let raw = cookie_scope?.trim();
    let id_str = raw.strip_prefix("account:")?.trim();
    id_str.parse::<i64>().ok().filter(|&id| id > 0)
}

fn find_spec_header<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObsCtx {
    #[serde(default)]
    pub account_id: i64,
    #[serde(default)]
    pub proxy_fp: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub logical_thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub turn_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub request_kind: Option<String>,
}

#[derive(Debug, Default, Deserialize)]
struct FrameObsOverride {
    #[serde(default)]
    thread_id: Option<String>,
    #[serde(default)]
    logical_thread_id: Option<String>,
    #[serde(default)]
    turn_id: Option<String>,
    #[serde(default)]
    request_kind: Option<String>,
}

impl ObsCtx {
    /// Extracts observation correlation metadata from `x-sub2api-codex-obs-ctx`,
    /// falling back to `spec.cookie_scope` (`"account:<id>"`) and `spec.proxy`
    /// fingerprint when the header is omitted or partial.
    pub fn from_spec(spec: &HttpRequestSpec) -> Self {
        let mut ctx = find_spec_header(&spec.headers, OBS_CTX_HEADER)
            .and_then(|raw| serde_json::from_str::<ObsCtx>(raw).ok())
            .unwrap_or_default();

        if ctx.account_id <= 0 {
            if let Some(id) = parse_account_id_from_scope(spec.cookie_scope.as_deref()) {
                ctx.account_id = id;
            }
        }
        ctx.proxy_fp = ctx.proxy_fp.trim().to_string();
        if ctx.proxy_fp.is_empty() {
            ctx.proxy_fp = proxy_fingerprint(spec.proxy.as_deref());
        }
        ctx.thread_id = clean_opt_str(ctx.thread_id)
            .or_else(|| find_spec_header(&spec.headers, "thread-id").map(ToString::to_string));
        ctx.logical_thread_id = clean_opt_str(ctx.logical_thread_id);
        ctx.turn_id = clean_opt_str(ctx.turn_id);
        ctx.request_kind = clean_opt_str(ctx.request_kind);
        ctx
    }

    /// Resolves per-frame correlation context for a WebSocket `response.create`
    /// message, overriding `(thread_id, turn_id, request_kind)` from
    /// `client_metadata["__sub2api_obs_ctx"]` when present.
    pub fn for_ws_frame(
        &self,
        client_metadata: Option<&Map<String, Value>>,
        is_first_frame: bool,
        is_prewarm: bool,
    ) -> Self {
        let cm_str = |k: &str| -> Option<String> {
            client_metadata
                .and_then(|m| m.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };
        let tm_val = client_metadata
            .and_then(|m| m.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|s| serde_json::from_str::<Value>(s).ok());
        let tm_str = |k: &str| -> Option<String> {
            tm_val
                .as_ref()
                .and_then(|v| v.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };

        if let Some(raw_override) = cm_str(OBS_CTX_METADATA_KEY) {
            if let Ok(ov) = serde_json::from_str::<FrameObsOverride>(&raw_override) {
                return Self {
                    account_id: self.account_id,
                    proxy_fp: self.proxy_fp.clone(),
                    thread_id: clean_opt_str(ov.thread_id)
                        .or_else(|| cm_str("thread_id"))
                        .or_else(|| tm_str("thread_id"))
                        .or_else(|| self.thread_id.clone()),
                    logical_thread_id: clean_opt_str(ov.logical_thread_id)
                        .or_else(|| self.logical_thread_id.clone()),
                    turn_id: clean_opt_str(ov.turn_id),
                    request_kind: clean_opt_str(ov.request_kind).or_else(|| {
                        if is_prewarm {
                            Some("prewarm".to_string())
                        } else {
                            None
                        }
                    }),
                };
            }
        }

        let thread_id = cm_str("thread_id")
            .or_else(|| tm_str("thread_id"))
            .or_else(|| self.thread_id.clone());
        let turn_id = if is_prewarm {
            None
        } else {
            cm_str("turn_id")
                .or_else(|| tm_str("turn_id"))
                .or_else(|| is_first_frame.then(|| self.turn_id.clone()).flatten())
        };
        let request_kind = if is_prewarm {
            Some("prewarm".to_string())
        } else {
            tm_str("request_kind")
                .or_else(|| is_first_frame.then(|| self.request_kind.clone()).flatten())
                .or_else(|| Some("turn".to_string()))
        };

        Self {
            account_id: self.account_id,
            proxy_fp: self.proxy_fp.clone(),
            thread_id,
            logical_thread_id: self.logical_thread_id.clone(),
            turn_id,
            request_kind,
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct HeadersEvent {
    pub kind: &'static str,
    pub transport: &'static str,
    pub url: String,
    pub status: u16,
    pub account_id: i64,
    pub proxy_fp: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub thread_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub logical_thread_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub turn_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub request_kind: Option<String>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub set_cookies: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub turn_state: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub models_etag: Option<String>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct WsTiming {
    pub overhead_ms: Option<u64>,
    pub inference_ms: Option<u64>,
    pub engine_iapi_ttft_ms: Option<u64>,
    pub engine_service_ttft_ms: Option<u64>,
    pub engine_iapi_tbt_ms: Option<f64>,
    pub engine_service_tbt_ms: Option<f64>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TurnUsage {
    pub input_tokens: i64,
    pub cached_input_tokens: i64,
    pub cache_write_input_tokens: i64,
    pub output_tokens: i64,
    pub reasoning_output_tokens: i64,
    pub total_tokens: i64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TurnTools {
    pub total: usize,
    pub shell_command: usize,
    pub file_change: usize,
    pub mcp_tool: usize,
    pub dynamic_tool: usize,
    pub subagent_tool: usize,
    pub web_search: usize,
    pub image_generation: usize,
    pub web_search_query_present: bool,
    pub image_revised_prompt_present: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct TurnDoneEvent {
    pub kind: &'static str,
    pub transport: &'static str,
    pub status: u16,
    pub account_id: i64,
    pub proxy_fp: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub thread_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub logical_thread_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub turn_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub request_kind: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub response_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub turn_state: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub models_etag: Option<String>,
    pub completed_status: String,
    pub error_code: Option<String>,
    pub http_error_status: Option<u16>,
    pub ttft_ms: Option<u64>,
    pub duration_ms: u64,
    pub connect_ms: Option<u64>,
    pub ws_timing: WsTiming,
    pub usage: TurnUsage,
    pub tools: TurnTools,
    #[serde(default)]
    pub has_pending_tool_calls: bool,
    #[serde(default)]
    pub compaction_completed: bool,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub web_search_ids: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub image_generation_ids: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub reasoning_items: Vec<AnchoredReasoningItem>,
}

/// Non-blocking wire observation sink backed by a bounded MPSC queue.
#[derive(Clone, Default)]
pub struct WireTap {
    tx: Option<mpsc::Sender<Vec<u8>>>,
    dropped: Arc<AtomicU64>,
}

impl WireTap {
    #[cfg(test)]
    pub fn noop() -> Self {
        Self::default()
    }

    /// Starts the single dedicated OS thread owning `BufWriter<Stdout>` after
    /// the bridge ready banner has been flushed.
    pub fn spawn_stdout() -> Self {
        let (tx, mut rx) = mpsc::channel::<Vec<u8>>(WIRE_TAP_QUEUE_CAPACITY);
        let _ = std::thread::Builder::new()
            .name("sub2api-codex-wire-tap".to_string())
            .spawn(move || {
                let mut writer = BufWriter::with_capacity(64 * 1024, std::io::stdout());
                while let Some(first) = rx.blocking_recv() {
                    if writer.write_all(&first).is_err() {
                        break;
                    }
                    while let Ok(more) = rx.try_recv() {
                        if writer.write_all(&more).is_err() {
                            return;
                        }
                    }
                    if writer.flush().is_err() {
                        break;
                    }
                }
                let _ = writer.flush();
            });
        Self {
            tx: Some(tx),
            dropped: Arc::new(AtomicU64::new(0)),
        }
    }

    #[cfg(test)]
    pub fn with_channel(capacity: usize) -> (Self, mpsc::Receiver<Vec<u8>>) {
        let (tx, rx) = mpsc::channel(capacity);
        (
            Self {
                tx: Some(tx),
                dropped: Arc::new(AtomicU64::new(0)),
            },
            rx,
        )
    }

    #[cfg(test)]
    pub fn dropped_count(&self) -> u64 {
        self.dropped.load(Ordering::Relaxed)
    }

    pub fn is_enabled(&self) -> bool {
        self.tx.is_some()
    }

    pub fn emit_headers(
        &self,
        transport: &'static str,
        url: &str,
        status: u16,
        ctx: &ObsCtx,
        headers: &HeaderMap,
    ) {
        let Some(ref tx) = self.tx else {
            return;
        };
        let set_cookies: Vec<String> = headers
            .get_all(header::SET_COOKIE)
            .iter()
            .filter_map(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string)
            .collect();
        let turn_state = header_trimmed(headers, "x-codex-turn-state");
        let models_etag = extract_models_etag(url, headers);

        let mut ev = HeadersEvent {
            kind: "headers",
            transport,
            url: url.to_string(),
            status,
            account_id: ctx.account_id,
            proxy_fp: ctx.proxy_fp.clone(),
            thread_id: ctx.thread_id.clone(),
            logical_thread_id: ctx.logical_thread_id.clone(),
            turn_id: ctx.turn_id.clone(),
            request_kind: ctx.request_kind.clone(),
            set_cookies,
            turn_state,
            models_etag,
        };

        if let Some(line) = encode_headers_line(&mut ev) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    pub fn emit_turn_done(&self, mut ev: TurnDoneEvent) {
        let Some(ref tx) = self.tx else {
            return;
        };
        if let Some(line) = encode_turn_done_line(&mut ev) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }
}

pub(crate) fn header_trimmed(headers: &HeaderMap, name: &str) -> Option<String> {
    headers
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

pub(crate) fn extract_models_etag(url: &str, headers: &HeaderMap) -> Option<String> {
    if let Some(etag) = header_trimmed(headers, "x-models-etag") {
        return Some(etag);
    }
    let is_models_url = url::Url::parse(url)
        .ok()
        .is_some_and(|u| u.path().trim_end_matches('/').ends_with("/codex/models"));
    if is_models_url {
        return headers
            .get(header::ETAG)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string);
    }
    None
}

fn finalize_ndjson_line(mut buf: Vec<u8>) -> Option<Vec<u8>> {
    if buf.contains(&b'\n') || buf.contains(&b'\r') {
        buf.retain(|&b| b != b'\n' && b != b'\r');
    }
    if buf.len() + 1 > HARD_MAX_LINE_BYTES {
        return None;
    }
    buf.push(b'\n');
    Some(buf)
}

fn encode_headers_line(ev: &mut HeadersEvent) -> Option<Vec<u8>> {
    let mut buf = serde_json::to_vec(ev).ok()?;
    while buf.len() > SOFT_MAX_LINE_BYTES && !ev.set_cookies.is_empty() {
        ev.set_cookies.pop();
        buf = serde_json::to_vec(ev).ok()?;
    }
    finalize_ndjson_line(buf)
}

fn encode_turn_done_line(ev: &mut TurnDoneEvent) -> Option<Vec<u8>> {
    let mut buf = serde_json::to_vec(ev).ok()?;
    if buf.len() > SOFT_MAX_LINE_BYTES && !ev.reasoning_items.is_empty() {
        while buf.len() > SOFT_MAX_LINE_BYTES && !ev.reasoning_items.is_empty() {
            ev.reasoning_items.pop();
            buf = serde_json::to_vec(ev).ok()?;
        }
    }
    finalize_ndjson_line(buf)
}

fn might_be_structural_event(payload: &str) -> bool {
    payload.contains("\"response.output_item.done\"")
        || payload.contains("\"response.completed\"")
        || payload.contains("\"response.incomplete\"")
        || payload.contains("\"response.failed\"")
        || payload.contains("\"response.done\"")
        || payload.contains("\"response.created\"")
        || payload.contains("\"response.in_progress\"")
        || payload.contains("\"response.metadata\"")
        || payload.contains("\"codex.response.metadata\"")
        || payload.contains("\"responsesapi.websocket_timing\"")
        || payload.contains("\"error\"")
}

fn f64_ms_value(value: Option<&Value>) -> Option<f64> {
    let v = value?;
    let ms = v
        .as_f64()
        .or_else(|| v.as_i64().map(|n| n as f64))
        .or_else(|| v.as_u64().map(|n| n as f64))?;
    if !ms.is_finite() || ms < 0.0 {
        return None;
    }
    Some(ms.min(u64::MAX as f64))
}

fn u64_ms_value(value: Option<&Value>) -> Option<u64> {
    f64_ms_value(value).map(|ms| ms.round() as u64)
}

fn json_header_value(headers_obj: &Map<String, Value>, target: &str) -> Option<String> {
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

fn item_records_ttft(item: &Value) -> bool {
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
        "" | "message" => item
            .get("content")
            .and_then(Value::as_array)
            .is_some_and(|parts| {
                parts.iter().any(|p| {
                    p.get("text")
                        .or_else(|| p.get("refusal"))
                        .and_then(Value::as_str)
                        .is_some_and(|s| !s.is_empty())
                })
            }),
        "reasoning" => {
            let has_summary = item
                .get("summary")
                .and_then(Value::as_array)
                .is_some_and(|arr| {
                    arr.iter().any(|e| {
                        e.get("text")
                            .and_then(Value::as_str)
                            .is_some_and(|s| !s.is_empty())
                    })
                });
            let has_content = item
                .get("content")
                .and_then(Value::as_array)
                .is_some_and(|arr| {
                    arr.iter().any(|e| {
                        e.get("text")
                            .and_then(Value::as_str)
                            .is_some_and(|s| !s.is_empty())
                    })
                });
            has_summary || has_content
        }
        _ => false,
    }
}

fn classify_tool_item(tools: &mut TurnTools, item: &Value) {
    let typ = item
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    match typ {
        "web_search_call" => {
            tools.web_search += 1;
            tools.total += 1;
            if web_search_has_query(item) {
                tools.web_search_query_present = true;
            }
        }
        "image_generation_call" => {
            tools.image_generation += 1;
            tools.total += 1;
            if item
                .get("revised_prompt")
                .and_then(Value::as_str)
                .is_some_and(|s| !s.trim().is_empty())
            {
                tools.image_revised_prompt_present = true;
            }
        }
        "local_shell_call" => {
            tools.shell_command += 1;
            tools.total += 1;
        }
        "function_call" | "custom_tool_call" => {
            let name = item
                .get("name")
                .and_then(Value::as_str)
                .unwrap_or("")
                .trim();
            let ns = item
                .get("namespace")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty());
            classify_named_tool_call(tools, ns, name);
        }
        _ => {}
    }
}

fn web_search_has_query(item: &Value) -> bool {
    if item
        .get("query")
        .and_then(Value::as_str)
        .is_some_and(|q| !q.trim().is_empty())
    {
        return true;
    }
    let Some(action) = item.get("action") else {
        return false;
    };
    if action
        .get("query")
        .and_then(Value::as_str)
        .is_some_and(|q| !q.trim().is_empty())
    {
        return true;
    }
    action
        .get("queries")
        .and_then(Value::as_array)
        .is_some_and(|arr| {
            arr.iter()
                .filter_map(Value::as_str)
                .any(|q| !q.trim().is_empty())
        })
}

fn classify_named_tool_call(tools: &mut TurnTools, namespace: Option<&str>, name: &str) {
    if matches!(name, "update_plan" | "view_image" | "sleep") {
        return;
    }
    if matches!(
        name,
        "exec_command"
            | "write_stdin"
            | "shell"
            | "shell_command"
            | "local_shell"
            | "container.exec"
            | "bash"
            | "Bash"
    ) {
        tools.shell_command += 1;
        tools.total += 1;
        return;
    }
    if matches!(
        name,
        "apply_patch"
            | "write_file"
            | "edit_file"
            | "create_file"
            | "delete_file"
            | "Write"
            | "Edit"
            | "MultiEdit"
    ) {
        tools.file_change += 1;
        tools.total += 1;
        return;
    }
    if matches!(namespace, Some("collaboration" | "multi_agent" | "agents"))
        || matches!(
            name,
            "spawn_agent"
                | "send_input"
                | "wait_agent"
                | "resume_agent"
                | "close_agent"
                | "send_message"
                | "followup_task"
                | "interrupt_agent"
                | "stop_agent"
                | "list_agents"
                | "Agent"
                | "Task"
        )
    {
        tools.subagent_tool += 1;
        tools.total += 1;
        return;
    }
    if name.starts_with("mcp__")
        || namespace
            .is_some_and(|ns| ns.starts_with("mcp__") || ns == "mcp" || ns == "mcp_resource")
        || matches!(
            name,
            "list_mcp_resources" | "list_mcp_resource_templates" | "read_mcp_resource"
        )
    {
        tools.mcp_tool += 1;
        tools.total += 1;
        return;
    }
    tools.dynamic_tool += 1;
    tools.total += 1;
}

fn extract_usage(usage_val: &Value) -> TurnUsage {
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

fn extract_error_code(err_obj: &Value) -> Option<String> {
    err_obj
        .get("code")
        .and_then(Value::as_str)
        .or_else(|| err_obj.get("type").and_then(Value::as_str))
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

struct TurnAccumulator {
    transport: &'static str,
    status: u16,
    ctx: ObsCtx,
    started_at: Instant,
    connect_ms: Option<u64>,
    ttft_ms: Option<u64>,
    response_id: Option<String>,
    turn_state: Option<String>,
    models_etag: Option<String>,
    completed_status: Option<String>,
    error_code: Option<String>,
    http_error_status: Option<u16>,
    ws_timing: WsTiming,
    usage: TurnUsage,
    tools: TurnTools,
    has_pending_tool_calls: bool,
    compaction_completed: bool,
    web_search_ids: Vec<String>,
    image_generation_ids: Vec<String>,
    saw_output_item_done: bool,
    reasoning: ReasoningAnchorExtractor,
    interrupt_requested: bool,
}

impl TurnAccumulator {
    fn new(
        transport: &'static str,
        status: u16,
        ctx: ObsCtx,
        started_at: Instant,
        connect_ms: Option<u64>,
        initial_turn_state: Option<String>,
        initial_models_etag: Option<String>,
    ) -> Self {
        let http_error_status = (!(200..300).contains(&status) && status != 101).then_some(status);
        Self {
            transport,
            status,
            ctx,
            started_at,
            connect_ms,
            ttft_ms: None,
            response_id: None,
            turn_state: if http_error_status.is_some() {
                None
            } else {
                initial_turn_state
            },
            models_etag: initial_models_etag,
            completed_status: http_error_status.map(|_| "failed".to_string()),
            error_code: None,
            http_error_status,
            ws_timing: WsTiming::default(),
            usage: TurnUsage::default(),
            tools: TurnTools::default(),
            has_pending_tool_calls: false,
            compaction_completed: false,
            web_search_ids: Vec::new(),
            image_generation_ids: Vec::new(),
            saw_output_item_done: false,
            reasoning: ReasoningAnchorExtractor::default(),
            interrupt_requested: false,
        }
    }

    fn observe_completed_item(&mut self, item: &Value) {
        if self.ttft_ms.is_none() && item_records_ttft(item) {
            self.record_ttft_if_vacant();
        }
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
            "web_search_call" if self.web_search_ids.len() < 32 => {
                if let Some(id) = item
                    .get("id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    self.web_search_ids.push(id.to_string());
                }
            }
            "image_generation_call" if self.image_generation_ids.len() < 32 => {
                if let Some(id) = item
                    .get("id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    self.image_generation_ids.push(id.to_string());
                }
            }
            _ => {}
        }
        classify_tool_item(&mut self.tools, item);
        self.reasoning.observe_output_item(item);
    }

    fn record_ttft_if_vacant(&mut self) {
        if self.ttft_ms.is_none() {
            self.ttft_ms = Some(self.started_at.elapsed().as_millis() as u64);
        }
    }

    /// Processes one SSE `data:` JSON payload or one WebSocket text message.
    /// Returns `true` when the message is a terminal turn event.
    fn observe_event_payload(&mut self, payload: &str) -> bool {
        if self.ttft_ms.is_some() && !might_be_structural_event(payload) {
            return false;
        }
        let Ok(ev) = serde_json::from_str::<Value>(payload) else {
            return false;
        };
        let kind = ev.get("type").and_then(Value::as_str).unwrap_or("");

        match kind {
            "response.output_text.delta"
            | "response.reasoning_summary_text.delta"
            | "response.reasoning_summary_text.done"
            | "response.reasoning_text.delta" => {
                self.record_ttft_if_vacant();
                false
            }
            "response.output_item.added" => {
                if self.ttft_ms.is_none() {
                    if let Some(item) = ev.get("item") {
                        if item_records_ttft(item) {
                            self.record_ttft_if_vacant();
                        }
                    }
                }
                false
            }
            "response.output_item.done" => {
                if let Some(item) = ev.get("item") {
                    self.saw_output_item_done = true;
                    self.observe_completed_item(item);
                }
                false
            }
            "response.metadata" | "codex.response.metadata" => {
                if let Some(headers) = ev.get("headers").and_then(Value::as_object) {
                    if self.turn_state.is_none() {
                        if let Some(ts) = json_header_value(headers, "x-codex-turn-state") {
                            self.turn_state = Some(ts);
                        }
                    }
                    if let Some(etag) = json_header_value(headers, "x-models-etag") {
                        self.models_etag = Some(etag);
                    }
                }
                false
            }
            WS_TIMING_KIND => {
                self.record_ws_timing(&ev);
                false
            }
            "response.created" | "response.in_progress" => {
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
                    self.apply_response_object(resp);
                }
                self.completed_status = Some("completed".to_string());
                true
            }
            "response.incomplete" => {
                let mut reason = None;
                if let Some(resp) = ev.get("response") {
                    self.apply_response_object(resp);
                    reason = resp
                        .get("incomplete_details")
                        .and_then(|d| d.get("reason"))
                        .and_then(Value::as_str)
                        .map(str::trim)
                        .filter(|s| !s.is_empty())
                        .map(ToString::to_string);
                }
                if reason.as_deref() == Some("interrupted") {
                    self.completed_status = Some("interrupted".to_string());
                } else {
                    self.completed_status = Some("incomplete".to_string());
                    if self.error_code.is_none() {
                        self.error_code = reason;
                    }
                }
                true
            }
            "response.failed" => {
                if let Some(resp) = ev.get("response") {
                    self.apply_response_object(resp);
                    if let Some(err) = resp.get("error") {
                        self.error_code = extract_error_code(err).or(self.error_code.take());
                    }
                }
                self.turn_state = None;
                self.completed_status = Some("failed".to_string());
                true
            }
            "error" => {
                if let Some(st) = ev
                    .get("status")
                    .or_else(|| ev.get("error").and_then(|e| e.get("status")))
                    .and_then(Value::as_u64)
                    .and_then(|n| u16::try_from(n).ok())
                {
                    self.http_error_status = Some(st);
                }
                self.error_code = ev
                    .get("error")
                    .and_then(extract_error_code)
                    .or_else(|| extract_error_code(&ev));
                self.turn_state = None;
                self.completed_status = Some("failed".to_string());
                true
            }
            _ => false,
        }
    }

    fn apply_response_object(&mut self, resp: &Value) {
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
        }
        if !self.saw_output_item_done {
            if let Some(arr) = resp.get("output").and_then(Value::as_array) {
                for item in arr {
                    self.observe_completed_item(item);
                }
                self.saw_output_item_done = true;
            }
        }
    }

    fn record_ws_timing(&mut self, ev: &Value) {
        let tm = ev.get(WS_TIMING_METRICS_FIELD).unwrap_or(ev);
        if let Some(v) = u64_ms_value(tm.get(WS_OVERHEAD_FIELD).or_else(|| tm.get("overhead_ms"))) {
            self.ws_timing.overhead_ms = Some(v);
        }
        if let Some(v) = u64_ms_value(
            tm.get(WS_INFERENCE_FIELD)
                .or_else(|| tm.get("inference_ms")),
        ) {
            self.ws_timing.inference_ms = Some(v);
        }
        if let Some(v) = u64_ms_value(
            tm.get(WS_ENGINE_IAPI_TTFT_FIELD)
                .or_else(|| tm.get("engine_iapi_ttft_ms")),
        ) {
            self.ws_timing.engine_iapi_ttft_ms = Some(v);
        }
        if let Some(v) = u64_ms_value(
            tm.get(WS_ENGINE_SERVICE_TTFT_FIELD)
                .or_else(|| tm.get("engine_service_ttft_ms")),
        ) {
            self.ws_timing.engine_service_ttft_ms = Some(v);
        }
        if let Some(v) = f64_ms_value(
            tm.get(WS_ENGINE_IAPI_TBT_FIELD)
                .or_else(|| tm.get("engine_iapi_tbt_ms")),
        ) {
            self.ws_timing.engine_iapi_tbt_ms = Some(v);
        }
        if let Some(v) = f64_ms_value(
            tm.get(WS_ENGINE_SERVICE_TBT_FIELD)
                .or_else(|| tm.get("engine_service_tbt_ms")),
        ) {
            self.ws_timing.engine_service_tbt_ms = Some(v);
        }
    }

    fn observe_json_document(&mut self, raw: &[u8]) {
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
        self.apply_response_object(&doc);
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
                    .and_then(Value::as_str);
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

    fn into_event(self, default_incomplete_status: &'static str) -> TurnDoneEvent {
        let duration_ms = self.started_at.elapsed().as_millis() as u64;
        let completed_status = self.completed_status.unwrap_or_else(|| {
            if self.interrupt_requested {
                "interrupted".to_string()
            } else {
                default_incomplete_status.to_string()
            }
        });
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
            turn_state: self.turn_state,
            models_etag: self.models_etag,
            completed_status,
            error_code: self.error_code,
            http_error_status: self.http_error_status,
            ttft_ms: self.ttft_ms,
            duration_ms,
            connect_ms: self.connect_ms,
            ws_timing: self.ws_timing,
            usage: self.usage,
            tools: self.tools,
            has_pending_tool_calls: self.has_pending_tool_calls,
            compaction_completed: self.compaction_completed,
            web_search_ids: self.web_search_ids,
            image_generation_ids: self.image_generation_ids,
            reasoning_items: self.reasoning.into_items(),
        }
    }
}

/// Streaming HTTP `/backend-api/codex/responses` observer supporting plaintext,
/// `gzip`, and `zstd` SSE or JSON responses. Emits `"kind": "turn_done"` once
/// when finished or dropped.
pub struct HttpTurnTap {
    tap: WireTap,
    is_json_body: bool,
    decoder: StreamDecoder,
    line_buf: Vec<u8>,
    buf_overflowed: bool,
    acc: Option<TurnAccumulator>,
}

impl HttpTurnTap {
    pub fn new(
        tap: WireTap,
        status: u16,
        ctx: ObsCtx,
        started_at: Instant,
        connect_ms: u64,
        resp_headers: &HeaderMap,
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
        let turn_state = header_trimmed(resp_headers, "x-codex-turn-state");
        let models_etag = header_trimmed(resp_headers, "x-models-etag");

        Some(Self {
            tap,
            is_json_body,
            decoder: StreamDecoder::new(ce),
            line_buf: Vec::new(),
            buf_overflowed: false,
            acc: Some(TurnAccumulator::new(
                "http",
                status,
                ctx,
                started_at,
                Some(connect_ms),
                turn_state,
                models_etag,
            )),
        })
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
        if self.line_buf.len() + plain.len() > MAX_STREAM_LINE_BUFFER_BYTES {
            self.line_buf.clear();
            return;
        }
        self.line_buf.extend_from_slice(&plain);
        while let Some(nl) = self.line_buf.iter().position(|&b| b == b'\n') {
            let line: Vec<u8> = self.line_buf.drain(..=nl).collect();
            self.process_sse_line(&line);
        }
    }

    fn process_sse_line(&mut self, raw_line: &[u8]) {
        let Some(ref mut acc) = self.acc else {
            return;
        };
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
        let _ = acc.observe_event_payload(payload);
    }

    pub fn finish(&mut self, stream_errored: bool) {
        let Some(mut acc) = self.acc.take() else {
            return;
        };
        if !self.line_buf.is_empty() {
            let rem = std::mem::take(&mut self.line_buf);
            if self.is_json_body {
                acc.observe_json_document(&rem);
            } else if let Ok(s) = std::str::from_utf8(&rem) {
                if let Some(rest) = s.trim().strip_prefix("data:") {
                    let payload = rest.trim();
                    if !payload.is_empty() && payload != "[DONE]" {
                        let _ = acc.observe_event_payload(payload);
                    }
                }
            }
        }
        let fallback = if stream_errored {
            "failed"
        } else {
            "interrupted"
        };
        self.tap.emit_turn_done(acc.into_event(fallback));
    }
}

impl Drop for HttpTurnTap {
    fn drop(&mut self) {
        self.finish(false);
    }
}

/// Per-turn WebSocket observer created on each outbound `response.create` frame.
pub struct WsTurnTap {
    tap: WireTap,
    acc: Option<TurnAccumulator>,
}

impl WsTurnTap {
    pub fn new(
        tap: WireTap,
        ctx: ObsCtx,
        connect_ms: Option<u64>,
        initial_turn_state: Option<String>,
        initial_models_etag: Option<String>,
    ) -> Option<Self> {
        if !tap.is_enabled() {
            return None;
        }
        Some(Self {
            tap,
            acc: Some(TurnAccumulator::new(
                "ws",
                101,
                ctx,
                Instant::now(),
                connect_ms,
                initial_turn_state,
                initial_models_etag,
            )),
        })
    }

    pub fn mark_interrupt_requested(&mut self, response_id: &str) {
        if let Some(ref mut acc) = self.acc {
            if acc.response_id.as_deref() == Some(response_id) || acc.response_id.is_none() {
                acc.interrupt_requested = true;
            }
        }
    }

    /// Observes one upstream WebSocket JSON text message. Returns `true` and
    /// immediately emits `"kind": "turn_done"` if this message terminated the turn.
    pub fn observe_message(&mut self, text: &str) -> bool {
        let is_terminal = match self.acc {
            Some(ref mut acc) => acc.observe_event_payload(text),
            None => return true,
        };
        if is_terminal {
            if let Some(acc) = self.acc.take() {
                self.tap.emit_turn_done(acc.into_event("completed"));
            }
            return true;
        }
        false
    }

    pub fn finish_aborted(&mut self, upstream_gone: bool) {
        if let Some(acc) = self.acc.take() {
            let fallback = if upstream_gone && !acc.interrupt_requested {
                "failed"
            } else {
                "interrupted"
            };
            self.tap.emit_turn_done(acc.into_event(fallback));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::write::GzEncoder;
    use flate2::Compression;
    use http::HeaderValue;
    use serde_json::json;

    #[test]
    fn obs_ctx_parses_header_and_falls_back_to_cookie_scope_and_proxy_fp() {
        let spec_with_hdr = HttpRequestSpec {
            method: "POST".into(),
            url: "https://chatgpt.com/backend-api/codex/responses".into(),
            headers: vec![(
                "X-Sub2api-Codex-Obs-Ctx".into(),
                r#"{"account_id":42,"proxy_fp":"0123456789abcdef","thread_id":"thr-1","turn_id":"turn-1","request_kind":"turn"}"#.into(),
            )],
            ..Default::default()
        };
        let ctx = ObsCtx::from_spec(&spec_with_hdr);
        assert_eq!(ctx.account_id, 42);
        assert_eq!(ctx.proxy_fp, "0123456789abcdef");
        assert_eq!(ctx.thread_id.as_deref(), Some("thr-1"));
        assert_eq!(ctx.turn_id.as_deref(), Some("turn-1"));
        assert_eq!(ctx.request_kind.as_deref(), Some("turn"));

        // Fallback when header is omitted: extract account_id from "account:<id>" and proxy_fp via SHA-256.
        let spec_fallback = HttpRequestSpec {
            method: "GET".into(),
            url: "https://chatgpt.com/backend-api/wham/usage".into(),
            headers: vec![("thread-id".into(), "thr-fallback".into())],
            proxy: Some("socks5://127.0.0.1:1080".into()),
            cookie_scope: Some("account:77".into()),
            ..Default::default()
        };
        let fb = ObsCtx::from_spec(&spec_fallback);
        assert_eq!(fb.account_id, 77);
        assert_eq!(
            fb.proxy_fp,
            proxy_fingerprint(Some("socks5://127.0.0.1:1080"))
        );
        assert_eq!(fb.proxy_fp.len(), 16);
        assert_eq!(fb.thread_id.as_deref(), Some("thr-fallback"));

        let spec_direct = HttpRequestSpec {
            cookie_scope: Some("account:9".into()),
            ..Default::default()
        };
        let direct = ObsCtx::from_spec(&spec_direct);
        assert_eq!(direct.account_id, 9);
        assert_eq!(direct.proxy_fp, "direct");
    }

    #[test]
    fn headers_event_collects_all_set_cookies_turn_state_and_models_etag() {
        let (tap, mut rx) = WireTap::with_channel(16);
        let mut hm = HeaderMap::new();
        hm.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=bm1; Path=/; HttpOnly"),
        );
        hm.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__oailb=lb1; Path=/"),
        );
        hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-abc"));
        hm.insert("x-models-etag", HeaderValue::from_static("\"etag-v1\""));

        let ctx = ObsCtx {
            account_id: 42,
            proxy_fp: "direct".into(),
            thread_id: Some("th-1".into()),
            logical_thread_id: Some("lth-1".into()),
            turn_id: Some("tu-1".into()),
            request_kind: Some("turn".into()),
        };
        tap.emit_headers(
            "http",
            "https://chatgpt.com/backend-api/codex/responses",
            200,
            &ctx,
            &hm,
        );

        let raw = rx.try_recv().expect("headers line emitted");
        assert_eq!(*raw.last().unwrap(), b'\n');
        assert_eq!(raw.iter().filter(|&&b| b == b'\n').count(), 1);
        let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
        assert_eq!(val["kind"], "headers");
        assert_eq!(val["transport"], "http");
        assert_eq!(val["status"], 200);
        assert_eq!(val["account_id"], 42);
        assert_eq!(val["proxy_fp"], "direct");
        assert_eq!(val["thread_id"], "th-1");
        assert_eq!(val["turn_id"], "tu-1");
        assert_eq!(val["request_kind"], "turn");
        assert_eq!(
            val["set_cookies"],
            json!(["__cf_bm=bm1; Path=/; HttpOnly", "__oailb=lb1; Path=/"])
        );
        assert_eq!(val["turn_state"], "ts-abc");
        assert_eq!(val["models_etag"], "\"etag-v1\"");
    }

    #[test]
    fn http_turn_tap_decodes_zstd_and_gzip_sse_extracting_usage_tools_and_reasoning() {
        let fernet = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
        let sse = format!(
            "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_z1\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet}\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_sh1\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_2\",\"type\":\"custom_tool_call\",\"call_id\":\"call_patch1\",\"name\":\"apply_patch\",\"input\":\"***\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_3\",\"type\":\"function_call\",\"call_id\":\"call_mcp1\",\"name\":\"mcp__github__get_issue\",\"arguments\":\"{{}}\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_4\",\"type\":\"function_call\",\"call_id\":\"call_sub1\",\"namespace\":\"collaboration\",\"name\":\"spawn_agent\",\"arguments\":\"{{}}\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_5\",\"type\":\"function_call\",\"call_id\":\"call_dyn1\",\"name\":\"custom_lookup\",\"arguments\":\"{{}}\"}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ws_1\",\"type\":\"web_search_call\",\"status\":\"completed\",\"action\":{{\"type\":\"search\",\"query\":\"rustlang\"}}}}}}\n\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ig_1\",\"type\":\"image_generation_call\",\"status\":\"completed\",\"revised_prompt\":\"A rust crab\",\"result\":\"b64\"}}}}\n\n\
             data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_z1\",\"usage\":{{\"input_tokens\":120,\"input_tokens_details\":{{\"cached_tokens\":64,\"cache_write_tokens\":16}},\"output_tokens\":45,\"output_tokens_details\":{{\"reasoning_tokens\":12}},\"total_tokens\":165}}}}}}\n\n"
        );

        for enc_kind in ["identity", "zstd", "gzip"] {
            let (tap, mut rx) = WireTap::with_channel(8);
            let mut hm = HeaderMap::new();
            hm.insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("text/event-stream"),
            );
            hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-sse"));
            let payload = match enc_kind {
                "zstd" => {
                    hm.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                    zstd::stream::encode_all(std::io::Cursor::new(sse.as_bytes()), 3).unwrap()
                }
                "gzip" => {
                    hm.insert(header::CONTENT_ENCODING, HeaderValue::from_static("gzip"));
                    let mut gz = GzEncoder::new(Vec::new(), Compression::default());
                    gz.write_all(sse.as_bytes()).unwrap();
                    gz.finish().unwrap()
                }
                _ => sse.as_bytes().to_vec(),
            };

            let ctx = ObsCtx {
                account_id: 42,
                proxy_fp: "direct".into(),
                thread_id: Some("thr-sse".into()),
                logical_thread_id: Some("lthr-sse".into()),
                turn_id: Some("turn-sse".into()),
                request_kind: Some("turn".into()),
            };
            let mut turn_tap =
                HttpTurnTap::new(tap, 200, ctx, Instant::now(), 18, &hm).expect("tap enabled");
            for chunk in payload.chunks(37) {
                turn_tap.observe_chunk(chunk);
            }
            drop(turn_tap);

            let raw = rx.try_recv().expect("turn_done emitted");
            let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
            assert_eq!(val["kind"], "turn_done", "{enc_kind}");
            assert_eq!(val["transport"], "http", "{enc_kind}");
            assert_eq!(val["status"], 200);
            assert_eq!(val["response_id"], "resp_z1");
            assert_eq!(val["turn_state"], "ts-sse");
            assert_eq!(val["completed_status"], "completed");
            assert!(val["error_code"].is_null());
            assert!(val["http_error_status"].is_null());
            assert!(val["ttft_ms"].as_u64().is_some());
            assert_eq!(val["connect_ms"], 18);
            assert_eq!(val["usage"]["input_tokens"], 120);
            assert_eq!(val["usage"]["cached_input_tokens"], 64);
            assert_eq!(val["usage"]["cache_write_input_tokens"], 16);
            assert_eq!(val["usage"]["output_tokens"], 45);
            assert_eq!(val["usage"]["reasoning_output_tokens"], 12);
            assert_eq!(val["usage"]["total_tokens"], 165);
            assert_eq!(val["tools"]["total"], 7);
            assert_eq!(val["tools"]["shell_command"], 1);
            assert_eq!(val["tools"]["file_change"], 1);
            assert_eq!(val["tools"]["mcp_tool"], 1);
            assert_eq!(val["tools"]["subagent_tool"], 1);
            assert_eq!(val["tools"]["dynamic_tool"], 1);
            assert_eq!(val["tools"]["web_search"], 1);
            assert_eq!(val["tools"]["image_generation"], 1);
            assert_eq!(val["tools"]["web_search_query_present"], true);
            assert_eq!(val["tools"]["image_revised_prompt_present"], true);
            assert_eq!(val["has_pending_tool_calls"], true);
            assert_eq!(val["web_search_ids"], json!(["ws_1"]));
            assert_eq!(val["image_generation_ids"], json!(["ig_1"]));
            assert_eq!(val["logical_thread_id"], "lthr-sse");
            assert_eq!(val["reasoning_items"].as_array().unwrap().len(), 1);
            assert_eq!(val["reasoning_items"][0]["anchor_kind"], "call_id");
            assert_eq!(val["reasoning_items"][0]["anchor"], "call_sh1");
            let rs_inner: Value =
                serde_json::from_str(val["reasoning_items"][0]["raw_json"].as_str().unwrap())
                    .unwrap();
            assert!(rs_inner.get("id").is_none());
            assert_eq!(rs_inner["encrypted_content"], fernet);
        }
    }

    #[test]
    fn ws_turn_tap_extracts_websocket_timing_and_trims_oversize_reasoning_items() {
        let (tap, mut rx) = WireTap::with_channel(4);
        let ctx = ObsCtx {
            account_id: 99,
            proxy_fp: "abcdef0123456789".into(),
            thread_id: Some("thr-ws".into()),
            logical_thread_id: None,
            turn_id: Some("turn-ws".into()),
            request_kind: Some("turn".into()),
        };
        let mut ws_tap =
            WsTurnTap::new(tap.clone(), ctx, Some(33), None, Some("\"etag-ws\"".into())).unwrap();

        assert!(
            !ws_tap.observe_message(r#"{"type":"response.created","response":{"id":"resp_ws_1"}}"#)
        );
        assert!(!ws_tap.observe_message(
            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-ws-1"}}"#
        ));
        assert!(!ws_tap.observe_message(r#"{"type":"response.output_text.delta","delta":"hi"}"#));
        assert!(!ws_tap.observe_message(
            r#"{"type":"responsesapi.websocket_timing","timing_metrics":{"responses_duration_excl_engine_and_client_tool_time_ms":120.4,"engine_service_total_ms":450.2,"engine_iapi_ttft_total_ms":310.0,"engine_service_ttft_total_ms":340.0,"engine_iapi_tbt_across_engine_calls_ms":2.5,"engine_service_tbt_across_engine_calls_ms":5.25}}"#
        ));

        // Feed large reasoning items exceeding 250 KiB total to verify auto-trimming <= 256 KiB.
        let huge_fernet = format!("gAAAA{}", "A".repeat(40_000));
        for idx in 0..8 {
            let rs_ev = json!({
                "type": "response.output_item.done",
                "item": {
                    "id": format!("rs_{idx}"),
                    "type": "reasoning",
                    "summary": [],
                    "encrypted_content": huge_fernet,
                }
            });
            let fc_ev = json!({
                "type": "response.output_item.done",
                "item": {
                    "id": format!("fc_{idx}"),
                    "type": "function_call",
                    "call_id": format!("call_{idx}"),
                    "name": "exec_command",
                    "arguments": "{}",
                }
            });
            assert!(!ws_tap.observe_message(&rs_ev.to_string()));
            assert!(!ws_tap.observe_message(&fc_ev.to_string()));
        }

        assert!(ws_tap.observe_message(
            r#"{"type":"response.completed","response":{"id":"resp_ws_1","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}"#
        ));

        let raw = rx.try_recv().expect("ws turn_done emitted");
        assert!(
            raw.len() <= HARD_MAX_LINE_BYTES,
            "NDJSON line {} exceeded 256 KiB",
            raw.len()
        );
        assert_eq!(*raw.last().unwrap(), b'\n');
        let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
        assert_eq!(val["transport"], "ws");
        assert_eq!(val["response_id"], "resp_ws_1");
        assert_eq!(val["turn_state"], "ts-ws-1");
        assert_eq!(val["models_etag"], "\"etag-ws\"");
        assert_eq!(val["connect_ms"], 33);
        assert_eq!(val["ws_timing"]["overhead_ms"], 120);
        assert_eq!(val["ws_timing"]["inference_ms"], 450);
        assert_eq!(val["ws_timing"]["engine_iapi_ttft_ms"], 310);
        assert_eq!(val["ws_timing"]["engine_service_ttft_ms"], 340);
        assert_eq!(val["ws_timing"]["engine_iapi_tbt_ms"], 2.5);
        assert_eq!(val["ws_timing"]["engine_service_tbt_ms"], 5.25);
        let kept = val["reasoning_items"].as_array().map_or(0, Vec::len);
        assert!(kept < 8 && kept > 0, "expected partial trim, kept {kept}");

        // Full queue never blocks and increments dropped counter.
        let (small_tap, _small_rx) = WireTap::with_channel(1);
        let hm = HeaderMap::new();
        let c = ObsCtx::default();
        small_tap.emit_headers("http", "https://chatgpt.com/x", 200, &c, &hm);
        small_tap.emit_headers("http", "https://chatgpt.com/x", 200, &c, &hm);
        assert_eq!(small_tap.dropped_count(), 1);
    }
}
