//! Official `codex-rs` `0.180.0` HTTP `/backend-api/codex/responses` request
//! normalization, per-account salted UUIDv7 lineage, and header construction.

mod client_metadata;
mod identity;
mod request;
mod sanitize;
mod turn_flags;
mod turn_metadata;

#[cfg(test)]
mod tests;

use std::time::{SystemTime, UNIX_EPOCH};

use serde_json::{Map, Value};

pub use identity::thread_content_uuid_v5;
pub use request::{build_codex_responses_request, chat_completions_to_responses_body};

use super::auth::{StoredAccount, DEFAULT_CHATGPT_BASE};
use super::env_info::{sandbox_for_user_agent, CODEX_VERSION};

pub const OFFICIAL_BETA_FEATURES: &str = "remote_compaction_v2";
pub const OFFICIAL_EXCLUDE: &str = "tools,usage.attribution";
pub const OFFICIAL_EXCLUDE_STREAM_FIELDS: &str =
    "delta.sequence_number,reasoning.added.encrypted_content";
pub const DEFAULT_TEST_MODEL: &str = "gpt-6.3-astra";
pub const DEFAULT_RESPONSES_MODEL: &str = "gpt-6-sol";

pub(super) const MAX_TURN_METADATA_BYTES: usize = 8096;
pub(super) const BODY_HASH_SAMPLE_BYTES: usize = 4096;
pub(super) const MIN_PLAUSIBLE_UUIDV7_MS: i64 = 946_684_800_000; // 2000-01-01T00:00:00Z
pub(super) const MAX_FUTURE_UUIDV7_SKEW_MS: i64 = 5 * 60_000; // 5 minutes clock skew upper bound
pub(super) const FALLBACK_EPOCH_2026_MS: i64 = 1_767_225_600_000; // 2026-01-01T00:00:00Z
pub(super) const FALLBACK_SPAN_MS: i64 = 60 * 86_400_000; // 60 days in ms

/// RFC 9562 `NameSpace_OID` (`6ba7b812-9dad-11d1-80b4-00c04fd430c8`).
pub(super) const UUID_NAMESPACE_OID: [u8; 16] = [
    0x6b, 0xa7, 0xb8, 0x12, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
];

pub(super) const UNSUPPORTED_FIELDS: &[&str] = &[
    "max_output_tokens",
    "max_completion_tokens",
    "temperature",
    "top_p",
    "frequency_penalty",
    "presence_penalty",
    "user",
    "metadata",
    "safety_identifier",
    "truncation",
    "prompt_cache_retention",
    "stop_sequences",
    "chat_template_kwargs",
    "max_tool_calls",
    "background",
    "modalities",
    "audio",
    "prediction",
    "logprobs",
    "top_logprobs",
    "n",
    "response_format",
    "seed",
    "web_search_options",
    "conversation",
    "conversation_id",
    "moderation",
    "context_management",
    "previous_response_id",
    "generate",
    "access_programs",
    "request_country",
];

pub(super) const ALLOWED_HTTP_RESPONSES_FIELDS: &[&str] = &[
    "model",
    "stream",
    "service_tier",
    "input",
    "tools",
    "tool_choice",
    "parallel_tool_calls",
    "reasoning",
    "store",
    "stream_options",
    "include",
    "prompt_cache_key",
    "prompt_cache_options",
    "text",
    "client_metadata",
];

pub(super) const OFFICIAL_SANDBOX_TAGS: &[&str] = &[
    "none",
    "external",
    "seatbelt",
    "seccomp",
    "windows_sandbox",
    "windows_elevated",
    "windows_mxc",
];

pub(super) const KNOWN_TURN_METADATA_KEYS: &[&str] = &[
    "guardian_recorded_items",
    "installation_id",
    "session_id",
    "thread_id",
    "parent_thread_id",
    "forked_from_thread_id",
    "forked_from_ordinal_exclusive",
    "turn_id",
    "parent_turn_id",
    "root_turn_id",
    "sampling_request_id",
    "predecessor_response_ids",
    "subagent_kind",
    "window_id",
    "window_number",
    "context_window_id",
    "request_kind",
    "history_initialization",
    "thread_source",
    "turn_trigger",
    "sandbox",
    "auto_review_enabled",
    "node_repl_auto_review_required",
    "node_repl_disabled",
    "turn_started_at_unix_ms",
    "history_ingest_requested",
    "analytics_enabled",
    "compaction",
    "model",
    "reasoning_effort",
    "agent_name",
    "sandbox_mode",
    "workspace_kind",
    "tool_namespaces_info",
];

#[derive(Debug, Clone)]
pub struct TurnIdentity {
    pub salt: String,
    pub now_ms: i64,
    pub raw_client_thread_id: String,
    pub session_prefix: String,
    pub sandbox: &'static str,
    pub explicit_sandbox: Option<&'static str>,
    pub installation_id: String,
    pub session_id: String,
    pub header_session_id: String,
    pub thread_id: String,
    pub turn_id: String,
    pub salted_parent_thread: Option<String>,
    pub salted_parent_turn: Option<String>,
    pub salted_root_turn: Option<String>,
    pub subagent: Option<String>,
    pub window_number: u64,
    pub window_id: String,
    pub context_window_id: String,
    pub prompt_cache_key: String,
}

impl TurnIdentity {
    pub fn apply_user_agent(&mut self, ua: &str) {
        let (sb, exp) = sandbox_for_user_agent(ua);
        self.sandbox = sb;
        self.explicit_sandbox = exp;
    }
}

#[derive(Debug)]
pub struct BuiltCodexRequest {
    pub url: String,
    pub headers: Vec<(String, String)>,
    pub body: Vec<u8>,
    pub model: String,
}

pub struct MergedMetadata {
    pub header_turn_meta: String,
    pub client_metadata: Map<String, Value>,
    pub subagent: Option<String>,
    pub parent_thread_id: Option<String>,
    pub turn_state: Option<String>,
    pub responses_lite: bool,
    pub memgen_request: bool,
    pub is_guardian: bool,
}

pub(super) struct SaltedLineage<'a> {
    pub parent_thread: Option<&'a str>,
    pub parent_turn: Option<&'a str>,
    pub root_turn: Option<&'a str>,
}

pub fn normalize_responses_url(base_url: Option<&str>) -> String {
    let base = base_url
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_CHATGPT_BASE)
        .trim_end_matches('/');
    if base.ends_with("/responses") {
        base.to_string()
    } else if base.ends_with("/backend-api/codex") || base.ends_with("/v1") {
        format!("{base}/responses")
    } else {
        format!("{base}/backend-api/codex/responses")
    }
}

pub fn routing_hint(model: &str, service_tier: &str) -> Option<String> {
    let m = model.trim();
    if m.is_empty() {
        return None;
    }
    let t = service_tier.trim();
    if t.is_empty() {
        Some(format!("model={m}"))
    } else {
        Some(format!("model={m};tier={t}"))
    }
}

pub(super) fn push_valid_header(headers: &mut Vec<(String, String)>, name: &str, value: &str) {
    if http::HeaderValue::from_str(value).is_ok() {
        headers.push((name.to_string(), value.to_string()));
    }
}

pub(super) fn non_empty_trimmed(val: Option<&Value>) -> Option<String> {
    val.and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

pub(super) fn unix_now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

pub(super) fn format_uuid_bytes(b: &[u8; 16]) -> String {
    format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]
    )
}

pub(super) fn extract_uuidv7_ts_ms(b: &[u8; 16]) -> i64 {
    ((b[0] as i64) << 40)
        | ((b[1] as i64) << 32)
        | ((b[2] as i64) << 24)
        | ((b[3] as i64) << 16)
        | ((b[4] as i64) << 8)
        | (b[5] as i64)
}

pub(super) fn put_uuidv7_ts_ms(b: &mut [u8; 16], ts_ms: i64) {
    b[0] = (ts_ms >> 40) as u8;
    b[1] = (ts_ms >> 32) as u8;
    b[2] = (ts_ms >> 24) as u8;
    b[3] = (ts_ms >> 16) as u8;
    b[4] = (ts_ms >> 8) as u8;
    b[5] = ts_ms as u8;
}

pub fn build_responses_headers(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    ids: &TurnIdentity,
    turn_meta: &str,
    model: &str,
    service_tier: &str,
) -> Vec<(String, String)> {
    let originator = acc.effective_originator(cli_originator);
    let user_agent = acc.effective_user_agent(cli_user_agent, &originator);
    let header_sess = if ids.header_session_id.is_empty() {
        &ids.session_id
    } else {
        &ids.header_session_id
    };

    let mut headers = vec![
        (
            "authorization".to_string(),
            format!("Bearer {}", acc.access_token),
        ),
        ("originator".to_string(), originator),
        ("user-agent".to_string(), user_agent),
        ("version".to_string(), CODEX_VERSION.to_string()),
        ("session-id".to_string(), header_sess.to_string()),
        ("thread-id".to_string(), ids.thread_id.clone()),
        ("x-client-request-id".to_string(), ids.thread_id.clone()),
        (
            "x-codex-installation-id".to_string(),
            ids.installation_id.clone(),
        ),
        ("x-codex-window-id".to_string(), ids.window_id.clone()),
        ("x-codex-turn-metadata".to_string(), turn_meta.to_string()),
        (
            "x-codex-beta-features".to_string(),
            OFFICIAL_BETA_FEATURES.to_string(),
        ),
        ("x-codex-exclude".to_string(), OFFICIAL_EXCLUDE.to_string()),
        (
            "x-codex-exclude-stream-fields".to_string(),
            OFFICIAL_EXCLUDE_STREAM_FIELDS.to_string(),
        ),
    ];
    if !acc.chatgpt_account_id.is_empty() {
        headers.push((
            "chatgpt-account-id".to_string(),
            acc.chatgpt_account_id.clone(),
        ));
    }
    if acc.is_fedramp() {
        headers.push(("x-openai-fedramp".to_string(), "true".to_string()));
    }
    if let Some(hint) = routing_hint(model, service_tier) {
        push_valid_header(&mut headers, "x-codex-routing-hint", &hint);
    }
    headers.push(("accept".to_string(), "text/event-stream".to_string()));
    headers.push(("content-type".to_string(), "application/json".to_string()));
    headers
}
