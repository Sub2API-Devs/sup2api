//! NDJSON observation event payloads emitted on stdout by `sub2api-codex-cli serve`.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use super::obs_ctx::ObsCtx;
use crate::stream_decode::AnchoredReasoningItem;

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct ObservedRateLimits {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub primary_used_percent: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub primary_window_minutes: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub primary_reset_at: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub secondary_used_percent: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub secondary_window_minutes: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub secondary_reset_at: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credits_has_credits: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credits_unlimited: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credits_balance: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reached_type: Option<String>,
}

fn overwrite_if_some<T>(dst: &mut Option<T>, src: Option<T>) {
    if src.is_some() {
        *dst = src;
    }
}

impl ObservedRateLimits {
    pub fn is_empty(&self) -> bool {
        self.primary_used_percent.is_none()
            && self.primary_window_minutes.is_none()
            && self.primary_reset_at.is_none()
            && self.secondary_used_percent.is_none()
            && self.secondary_window_minutes.is_none()
            && self.secondary_reset_at.is_none()
            && self.credits_has_credits.is_none()
            && self.credits_unlimited.is_none()
            && self.credits_balance.is_none()
            && self.reached_type.is_none()
    }

    pub(crate) fn into_option(self) -> Option<Self> {
        (!self.is_empty()).then_some(self)
    }

    pub(crate) fn merge_from(&mut self, other: Self) {
        overwrite_if_some(&mut self.primary_used_percent, other.primary_used_percent);
        overwrite_if_some(
            &mut self.primary_window_minutes,
            other.primary_window_minutes,
        );
        overwrite_if_some(&mut self.primary_reset_at, other.primary_reset_at);
        overwrite_if_some(
            &mut self.secondary_used_percent,
            other.secondary_used_percent,
        );
        overwrite_if_some(
            &mut self.secondary_window_minutes,
            other.secondary_window_minutes,
        );
        overwrite_if_some(&mut self.secondary_reset_at, other.secondary_reset_at);
        overwrite_if_some(&mut self.credits_has_credits, other.credits_has_credits);
        overwrite_if_some(&mut self.credits_unlimited, other.credits_unlimited);
        overwrite_if_some(&mut self.credits_balance, other.credits_balance);
        overwrite_if_some(&mut self.reached_type, other.reached_type);
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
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
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ws_conn_id: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub ws_pending_key: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rate_limits: Option<ObservedRateLimits>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct WsClosedEvent {
    pub kind: &'static str,
    pub account_id: i64,
    pub ws_conn_id: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObservedEncBinding {
    pub h: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct EncItemsEvent {
    pub kind: &'static str,
    pub account_id: i64,
    pub enc_items: Vec<ObservedEncBinding>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct TurnStartedEvent {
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
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ws_conn_id: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObservedToolCall {
    pub kind: String,
    pub call_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub receiver_thread_count: Option<u32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target_agent: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObservedWebSearchCall {
    pub id: String,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub action: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub query_count: Option<u64>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObservedImageGenCall {
    pub call_id: String,
    pub status: String,
    #[serde(default)]
    pub revised_prompt_present: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct StreamKindDurationWire {
    pub count: u64,
    pub sum_ms: f64,
    pub min_ms: f64,
    pub max_ms: f64,
    pub buckets: Vec<u64>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct StreamEventsSummary {
    #[serde(default)]
    pub counts: BTreeMap<String, u64>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub failed_counts: BTreeMap<String, u64>,
    pub duration_count: u64,
    pub duration_sum_ms: f64,
    pub duration_min_ms: f64,
    pub duration_max_ms: f64,
    pub duration_buckets: Vec<u64>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub kind_durations: BTreeMap<String, StreamKindDurationWire>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub failed_kind_durations: BTreeMap<String, StreamKindDurationWire>,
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

fn is_zero_u32(v: &u32) -> bool {
    *v == 0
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
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub incomplete_reason: Option<String>,
    pub error_code: Option<String>,
    pub http_error_status: Option<u16>,
    pub ttft_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ttfm_ms: Option<u64>,
    pub duration_ms: u64,
    pub connect_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ws_conn_id: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub ws_pending_key: String,
    pub ws_timing: WsTiming,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub usage: Option<TurnUsage>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub tools: Option<TurnTools>,
    #[serde(default)]
    pub has_pending_tool_calls: bool,
    #[serde(default)]
    pub compaction_completed: bool,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub observed_tools: Vec<ObservedToolCall>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub web_search_calls: Vec<ObservedWebSearchCall>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub image_gen_calls: Vec<ObservedImageGenCall>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub web_search_ids: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub image_generation_ids: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub stream_events: Option<StreamEventsSummary>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub reasoning_items: Vec<AnchoredReasoningItem>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rate_limits: Option<ObservedRateLimits>,
    #[serde(default, skip_serializing_if = "is_zero_u32")]
    pub retry_count: u32,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub rectified_enc_hashes: Vec<String>,
}

impl TurnDoneEvent {
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn failed_transport(
        transport: &'static str,
        status: u16,
        obs: &ObsCtx,
        connect_ms: Option<u64>,
        error_code: Option<String>,
        http_error_status: Option<u16>,
        models_etag: Option<String>,
        ws_pending_key: String,
    ) -> Self {
        Self {
            kind: "turn_done",
            transport,
            status,
            account_id: obs.account_id,
            proxy_fp: obs.proxy_fp.clone(),
            thread_id: obs.thread_id.clone(),
            logical_thread_id: obs.logical_thread_id.clone(),
            turn_id: obs.turn_id.clone(),
            request_kind: obs.request_kind.clone(),
            response_id: None,
            turn_state: None,
            models_etag,
            completed_status: "failed".to_string(),
            incomplete_reason: None,
            error_code,
            http_error_status,
            ttft_ms: None,
            ttfm_ms: None,
            duration_ms: connect_ms.unwrap_or(0),
            connect_ms,
            ws_conn_id: None,
            ws_pending_key,
            ws_timing: WsTiming::default(),
            usage: None,
            tools: None,
            has_pending_tool_calls: false,
            compaction_completed: false,
            observed_tools: Vec::new(),
            web_search_calls: Vec::new(),
            image_gen_calls: Vec::new(),
            web_search_ids: Vec::new(),
            image_generation_ids: Vec::new(),
            stream_events: None,
            reasoning_items: Vec::new(),
            rate_limits: None,
            retry_count: 0,
            rectified_enc_hashes: Vec::new(),
        }
    }
}
