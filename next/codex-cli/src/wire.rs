use std::time::{SystemTime, UNIX_EPOCH};

use ring::digest::{digest, SHA1_FOR_LEGACY_USE_ONLY, SHA256};
use serde_json::{json, Map, Value};

use crate::auth::{StoredAccount, DEFAULT_CHATGPT_BASE};
use crate::cookies::hex_encode;
use crate::env_info::{default_sandbox, sandbox_for_user_agent, CODEX_VERSION};

pub const OFFICIAL_BETA_FEATURES: &str = "remote_compaction_v2";
pub const OFFICIAL_EXCLUDE: &str = "tools,usage.attribution";
pub const OFFICIAL_EXCLUDE_STREAM_FIELDS: &str =
    "delta.sequence_number,reasoning.added.encrypted_content";
pub const DEFAULT_TEST_MODEL: &str = "gpt-6-luna";
pub const DEFAULT_RESPONSES_MODEL: &str = "gpt-6-sol";

const MAX_TURN_METADATA_BYTES: usize = 8096;
const BODY_HASH_SAMPLE_BYTES: usize = 4096;
const MIN_PLAUSIBLE_UUIDV7_MS: i64 = 946_684_800_000; // 2000-01-01T00:00:00Z
const MAX_FUTURE_UUIDV7_SKEW_MS: i64 = 5 * 60_000; // 5 minutes clock skew upper bound
const FALLBACK_EPOCH_2026_MS: i64 = 1_767_225_600_000; // 2026-01-01T00:00:00Z
const FALLBACK_SPAN_MS: i64 = 60 * 86_400_000; // 60 days in ms

/// RFC 9562 `NameSpace_OID` (`6ba7b812-9dad-11d1-80b4-00c04fd430c8`), used by
/// `codex-rs/thread-context-ids/src/lib.rs` to derive UUIDv5 prompt item IDs.
const UUID_NAMESPACE_OID: [u8; 16] = [
    0x6b, 0xa7, 0xb8, 0x12, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
];

const UNSUPPORTED_FIELDS: &[&str] = &[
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
];

const ALLOWED_HTTP_RESPONSES_FIELDS: &[&str] = &[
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
    "access_programs",
    "request_country",
];

const OFFICIAL_SANDBOX_TAGS: &[&str] = &[
    "none",
    "external",
    "seatbelt",
    "seccomp",
    "windows_sandbox",
    "windows_elevated",
    "windows_mxc",
];

const KNOWN_TURN_METADATA_KEYS: &[&str] = &[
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

fn sandbox_os_family(tag: &str) -> Option<&'static str> {
    match tag {
        "seatbelt" => Some("macos"),
        "windows_sandbox" | "windows_elevated" | "windows_mxc" => Some("windows"),
        "seccomp" => Some("linux"),
        _ => None,
    }
}

fn align_turn_sandbox(
    raw_client_sb: &str,
    ids: &TurnIdentity,
    eff_sandbox: &'static str,
) -> String {
    let target = ids.explicit_sandbox.unwrap_or(eff_sandbox);
    let trimmed = raw_client_sb.trim();
    if trimmed.is_empty() {
        return target.to_string();
    }
    let normalized = match trimmed {
        "landlock" | "bwrap" | "linux_bubblewrap" | "linux" => "seccomp",
        "windows" | "windows_restricted_token" => "windows_sandbox",
        other => other,
    };
    if !OFFICIAL_SANDBOX_TAGS.contains(&normalized) {
        return target.to_string();
    }
    if let (Some(in_fam), Some(target_fam)) =
        (sandbox_os_family(normalized), sandbox_os_family(target))
    {
        if in_fam != target_fam {
            return target.to_string();
        }
    }
    normalized.to_string()
}

fn model_requires_node_repl_auto_review(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    m.starts_with("gpt-6.3-astra")
        || m.starts_with("gpt-6.2-")
        || m.starts_with("gpt-6.1-")
        || m == "gpt-6-astra"
        || m == "gpt-6-sol"
}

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

pub struct BuiltCodexRequest {
    pub url: String,
    pub headers: Vec<(String, String)>,
    pub body: Vec<u8>,
    pub model: String,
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

fn unix_now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

fn format_uuid_bytes(b: &[u8; 16]) -> String {
    format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]
    )
}

fn parse_uuid_bytes(s: &str) -> Option<([u8; 16], u8)> {
    let bytes = s.trim().as_bytes();
    if bytes.len() != 36
        || bytes[8] != b'-'
        || bytes[13] != b'-'
        || bytes[18] != b'-'
        || bytes[23] != b'-'
    {
        return None;
    }
    let hex_val = |c: u8| -> Option<u8> {
        match c {
            b'0'..=b'9' => Some(c - b'0'),
            b'a'..=b'f' => Some(c - b'a' + 10),
            b'A'..=b'F' => Some(c - b'A' + 10),
            _ => None,
        }
    };
    let mut compact = [0u8; 32];
    compact[0..8].copy_from_slice(&bytes[0..8]);
    compact[8..12].copy_from_slice(&bytes[9..13]);
    compact[12..16].copy_from_slice(&bytes[14..18]);
    compact[16..20].copy_from_slice(&bytes[19..23]);
    compact[20..32].copy_from_slice(&bytes[24..36]);
    let mut out = [0u8; 16];
    for i in 0..16 {
        let hi = hex_val(compact[2 * i])?;
        let lo = hex_val(compact[2 * i + 1])?;
        out[i] = (hi << 4) | lo;
    }
    ((out[8] & 0xc0) == 0x80).then_some((out, out[6] >> 4))
}

fn extract_uuidv7_ts_ms(b: &[u8; 16]) -> i64 {
    ((b[0] as i64) << 40)
        | ((b[1] as i64) << 32)
        | ((b[2] as i64) << 24)
        | ((b[3] as i64) << 16)
        | ((b[4] as i64) << 8)
        | (b[5] as i64)
}

fn put_uuidv7_ts_ms(b: &mut [u8; 16], ts_ms: i64) {
    b[0] = (ts_ms >> 40) as u8;
    b[1] = (ts_ms >> 32) as u8;
    b[2] = (ts_ms >> 24) as u8;
    b[3] = (ts_ms >> 16) as u8;
    b[4] = (ts_ms >> 8) as u8;
    b[5] = ts_ms as u8;
}

fn uuid_v5_bytes(ns: &[u8; 16], name: &[u8]) -> [u8; 16] {
    let mut buf = Vec::with_capacity(16 + name.len());
    buf.extend_from_slice(ns);
    buf.extend_from_slice(name);
    let sum = digest(&SHA1_FOR_LEGACY_USE_ONLY, &buf);
    let mut out = [0u8; 16];
    out.copy_from_slice(&sum.as_ref()[..16]);
    out[6] = (out[6] & 0x0f) | 0x50;
    out[8] = (out[8] & 0x3f) | 0x80;
    out
}

pub fn thread_content_uuid_v5(thread_id: &str, content: &[u8]) -> String {
    let ns = uuid_v5_bytes(&UUID_NAMESPACE_OID, thread_id.as_bytes());
    format_uuid_bytes(&uuid_v5_bytes(&ns, content))
}

fn hashed_uuid(seed: &str, version_nibble: u8) -> String {
    let sum = digest(&SHA256, seed.as_bytes());
    let mut b = [0u8; 16];
    b.copy_from_slice(&sum.as_ref()[..16]);
    b[6] = (b[6] & 0x0f) | version_nibble;
    b[8] = (b[8] & 0x3f) | 0x80;
    format_uuid_bytes(&b)
}

fn account_fixed_salt(saved_install_id: &str) -> (String, String) {
    let base_inst = if saved_install_id.trim().is_empty() {
        hashed_uuid("codex-installation:default", 0x40)
    } else {
        saved_install_id.trim().to_string()
    };
    let sum = digest(
        &SHA256,
        format!("sub2api-codex-salt:v1:{base_inst}").as_bytes(),
    );
    (hex_encode(&sum.as_ref()[..16]), base_inst)
}

fn salted_uuid_v4(salt: &str, domain: &str, raw: &str) -> String {
    let trimmed = raw.trim();
    let canon = if parse_uuid_bytes(trimmed).is_some() {
        trimmed.to_ascii_lowercase()
    } else {
        trimmed.to_string()
    };
    hashed_uuid(&format!("{salt}:0:{domain}:{canon}"), 0x40)
}

fn salted_uuid_v5(salt: &str, raw: &str) -> String {
    hashed_uuid(
        &format!("{salt}:0:uuid5:{}", raw.trim().to_ascii_lowercase()),
        0x50,
    )
}

fn is_plausible_timestamp_ms(ts_ms: i64, now_ms: i64) -> bool {
    if ts_ms < MIN_PLAUSIBLE_UUIDV7_MS {
        return false;
    }
    if now_ms >= MIN_PLAUSIBLE_UUIDV7_MS && ts_ms > now_ms + MAX_FUTURE_UUIDV7_SKEW_MS {
        return false;
    }
    true
}

/// Maps any thread, session, parent/fork thread, context-window, turn, parent/root turn,
/// or client item UUID into a single unified per-account UUIDv7 space so every equality
/// (`session_id == thread_id` on root threads, `child.session_id == child.parent_thread_id == root.thread_id`
/// on subagents, `root_turn_id == turn_id` on root turns, `child.parent_turn_id == parent.turn_id`)
/// and every chronological timestamp ordering (`bytes[0..6]`) is 100% preserved.
fn salted_entity_uuid_v7(salt: &str, raw: &str, explicit_ts_ms: i64, now_ms: i64) -> String {
    let trimmed = raw.trim();
    let mut ts_ms = 0i64;
    let canon = if let Some((parsed, ver)) = parse_uuid_bytes(trimmed) {
        if ver == 7 {
            let orig = extract_uuidv7_ts_ms(&parsed);
            if is_plausible_timestamp_ms(orig, now_ms) {
                ts_ms = orig;
            }
        }
        trimmed.to_ascii_lowercase()
    } else {
        trimmed.to_string()
    };
    let sum = digest(&SHA256, format!("{salt}:0:entity:{canon}").as_bytes());
    let sb = sum.as_ref();
    if ts_ms == 0 {
        ts_ms = resolve_fallback_uuidv7_ts(sb, explicit_ts_ms, now_ms);
    }
    let mut out = [0u8; 16];
    out.copy_from_slice(&sb[..16]);
    put_uuidv7_ts_ms(&mut out, ts_ms);
    out[6] = (out[6] & 0x0f) | 0x70;
    out[8] = (out[8] & 0x3f) | 0x80;
    format_uuid_bytes(&out)
}

fn resolve_fallback_uuidv7_ts(sb: &[u8], explicit_ts_ms: i64, now_ms: i64) -> i64 {
    if is_plausible_timestamp_ms(explicit_ts_ms, now_ms) {
        return explicit_ts_ms;
    }
    let rnd = u32::from_be_bytes([sb[0], sb[1], sb[2], sb[3]]) as i64;
    let candidate = FALLBACK_EPOCH_2026_MS + (rnd % FALLBACK_SPAN_MS);
    if now_ms >= MIN_PLAUSIBLE_UUIDV7_MS && candidate > now_ms - 60_000 {
        now_ms - 60_000
    } else {
        candidate
    }
}

fn split_prefixed_session_key(raw: &str) -> Option<(&str, &str)> {
    let s = raw.trim();
    let (prefix, rhs) = s.split_once(':')?;
    let rhs = rhs.trim();
    if prefix.is_empty() || rhs.is_empty() || rhs.parse::<u64>().is_ok() {
        return None;
    }
    let mut chars = prefix.bytes();
    if !chars.next()?.is_ascii_lowercase() {
        return None;
    }
    if !chars.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'-') {
        return None;
    }
    Some((prefix, rhs))
}

fn salt_session_or_prefixed_id(salt: &str, raw: &str, explicit_ts_ms: i64, now_ms: i64) -> String {
    match split_prefixed_session_key(raw) {
        Some((prefix, rhs)) => format!(
            "{prefix}:{}",
            salted_entity_uuid_v7(salt, rhs, explicit_ts_ms, now_ms)
        ),
        None => salted_entity_uuid_v7(salt, raw, explicit_ts_ms, now_ms),
    }
}

fn parse_client_window_suffix(window_id: &str) -> Option<u64> {
    let (_, suffix) = window_id.trim().rsplit_once(':')?;
    suffix.trim().parse::<u64>().ok()
}

fn first_non_empty<'a>(vals: &[Option<&'a str>]) -> Option<&'a str> {
    vals.iter()
        .flatten()
        .map(|s| s.trim())
        .find(|s| !s.is_empty())
}

fn body_digest_seed(raw: &[u8]) -> String {
    let sample = &raw[..raw.len().min(BODY_HASH_SAMPLE_BYTES)];
    let mut input = Vec::with_capacity(24 + sample.len());
    input.extend_from_slice(format!("{}:", raw.len()).as_bytes());
    input.extend_from_slice(sample);
    let sum = digest(&SHA256, &input);
    hex_encode(&sum.as_ref()[..16])
}

pub fn derive_turn_identity(
    installation_id: &str,
    conv_hint: Option<&str>,
    raw_body: &[u8],
) -> TurnIdentity {
    derive_turn_identity_at(installation_id, conv_hint, raw_body, unix_now_ms())
}

pub fn derive_turn_identity_at(
    installation_id: &str,
    conv_hint: Option<&str>,
    raw_body: &[u8],
    now_ms: i64,
) -> TurnIdentity {
    let (salt, base_inst_id) = account_fixed_salt(installation_id);
    let turn_seed = body_digest_seed(raw_body);

    let parsed = serde_json::from_slice::<Value>(raw_body).ok();
    let cm = parsed.as_ref().and_then(|v| v.get("client_metadata"));
    let tm: Option<Value> = cm
        .and_then(|c| c.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .and_then(|s| serde_json::from_str::<Value>(s).ok());

    let cm_str = |k: &str| cm.and_then(|c| c.get(k)).and_then(Value::as_str);
    let tm_str = |k: &str| tm.as_ref().and_then(|t| t.get(k)).and_then(Value::as_str);

    let _ = cm_str("x-codex-installation-id");
    let client_sess = first_non_empty(&[cm_str("session_id"), tm_str("session_id")]);
    let client_thr = first_non_empty(&[cm_str("thread_id"), tm_str("thread_id")]);
    let client_turn = first_non_empty(&[cm_str("turn_id"), tm_str("turn_id")]);
    let client_win = first_non_empty(&[cm_str("x-codex-window-id"), tm_str("window_id")]);
    let client_ctx_win = tm_str("context_window_id")
        .map(str::trim)
        .filter(|s| !s.is_empty());
    let raw_parent_thread = first_non_empty(&[
        cm_str("x-codex-parent-thread-id"),
        tm_str("parent_thread_id"),
    ]);
    let raw_parent_turn = first_non_empty(&[cm_str("parent_turn_id"), tm_str("parent_turn_id")]);
    let raw_root_turn = first_non_empty(&[cm_str("root_turn_id"), tm_str("root_turn_id")]);
    let subagent = cm_str("x-openai-subagent").and_then(normalize_subagent_header);
    let is_memory_kind =
        tm_str("request_kind").is_some_and(|rk| rk.trim().eq_ignore_ascii_case("memory"));
    let client_pck = first_non_empty(&[
        parsed
            .as_ref()
            .and_then(|v| v.get("prompt_cache_key"))
            .and_then(Value::as_str),
        conv_hint,
    ]);

    let inst = base_inst_id;

    let salted_parent_thread =
        raw_parent_thread.map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));
    let salted_parent_turn = raw_parent_turn.map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));
    let mut salted_root_turn = raw_root_turn.map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));

    let ref_start_ms = tm
        .as_ref()
        .and_then(|t| t.get("turn_started_at_unix_ms"))
        .and_then(|v| valid_turn_start_ms(v, now_ms))
        .unwrap_or(now_ms);
    let (stateless_thr_ts, stateless_ctx_ts, stateless_turn_ts) =
        if ref_start_ms >= MIN_PLAUSIBLE_UUIDV7_MS {
            (ref_start_ms - 9, ref_start_ms - 4, ref_start_ms - 1)
        } else {
            (0, 0, 0)
        };

    let (conv_fallback, conv_explicit_ts) = match client_pck {
        Some(pck) => (format!("pck:{pck}"), 0),
        None => (format!("body:{turn_seed}"), stateless_thr_ts),
    };

    let sess_prefixed = client_sess.and_then(split_prefixed_session_key);

    let thread_id = if let Some(ct) = client_thr {
        salted_entity_uuid_v7(&salt, ct, 0, now_ms)
    } else if let Some(cs) = client_sess.filter(|_| sess_prefixed.is_none()) {
        salted_entity_uuid_v7(&salt, cs, 0, now_ms)
    } else {
        salted_entity_uuid_v7(&salt, &conv_fallback, conv_explicit_ts, now_ms)
    };

    let session_id = if let Some((_, rhs)) = sess_prefixed {
        salted_entity_uuid_v7(&salt, rhs, 0, now_ms)
    } else if let Some(cs) = client_sess {
        salted_entity_uuid_v7(&salt, cs, 0, now_ms)
    } else if let Some(ref pt) = salted_parent_thread {
        pt.clone()
    } else {
        thread_id.clone()
    };

    let turn_id = match client_turn {
        Some(ct) => salted_entity_uuid_v7(&salt, ct, 0, now_ms),
        None => salted_entity_uuid_v7(
            &salt,
            &format!("turn:{turn_seed}"),
            stateless_turn_ts,
            now_ms,
        ),
    };
    if salted_root_turn.is_none()
        && salted_parent_thread.is_none()
        && salted_parent_turn.is_none()
        && subagent.is_none()
        && !is_memory_kind
    {
        salted_root_turn = Some(turn_id.clone());
    }

    let window_number = client_win
        .and_then(parse_client_window_suffix)
        .or_else(|| {
            tm.as_ref()
                .and_then(|t| t.get("window_number"))
                .and_then(Value::as_u64)
        })
        .unwrap_or(0);
    let window_id = format!("{thread_id}:{window_number}");

    let context_window_id = match client_ctx_win {
        Some(cw) => salted_entity_uuid_v7(&salt, cw, 0, now_ms),
        None => {
            let ctx_ts = if client_thr.is_none() && client_sess.is_none() && client_pck.is_none() {
                stateless_ctx_ts
            } else {
                0
            };
            salted_entity_uuid_v7(&salt, &format!("ctxwin:{window_id}"), ctx_ts, now_ms)
        }
    };

    let mut eff_session_prefix = sess_prefixed
        .map(|(pfx, _)| pfx.to_string())
        .unwrap_or_default();
    let mut prompt_cache_key = session_id.clone();
    let mut header_session_id = session_id.clone();
    if let Some((sess_pfx, _)) = sess_prefixed {
        header_session_id = format!("{sess_pfx}:{session_id}");
        if client_pck.is_none() {
            prompt_cache_key = header_session_id.clone();
        }
    }
    if let Some(pck) = client_pck {
        if let Some((pfx, _)) = split_prefixed_session_key(pck) {
            eff_session_prefix = pfx.to_string();
            prompt_cache_key = salt_session_or_prefixed_id(&salt, pck, 0, now_ms);
            if subagent.is_none() && sess_prefixed.is_none() {
                header_session_id = prompt_cache_key.clone();
            }
        } else if client_sess.is_some_and(|cs| pck != cs) {
            prompt_cache_key = salt_session_or_prefixed_id(&salt, pck, 0, now_ms);
        }
    } else if sess_prefixed.is_none()
        && (is_memory_kind || subagent.as_deref() == Some("memory_consolidation"))
    {
        eff_session_prefix = "memory_consolidation".to_string();
        let base_uuid = salted_parent_thread.as_deref().unwrap_or(&session_id);
        prompt_cache_key = format!("memory_consolidation:{base_uuid}");
    }

    let raw_client_thread_id = client_thr
        .or_else(|| client_sess.filter(|_| sess_prefixed.is_none()))
        .unwrap_or_default()
        .to_string();

    TurnIdentity {
        salt,
        now_ms,
        raw_client_thread_id,
        session_prefix: eff_session_prefix,
        sandbox: default_sandbox(),
        explicit_sandbox: None,
        installation_id: inst,
        session_id,
        header_session_id,
        thread_id,
        turn_id,
        salted_parent_thread,
        salted_parent_turn,
        salted_root_turn,
        subagent,
        window_number,
        window_id,
        context_window_id,
        prompt_cache_key,
    }
}

fn valid_turn_start_ms(v: &Value, now_ms: i64) -> Option<i64> {
    let ts = if let Some(i) = v.as_i64() {
        i
    } else {
        let f = v.as_f64()?;
        if !f.is_finite() || f < MIN_PLAUSIBLE_UUIDV7_MS as f64 || f >= 1e16 {
            return None;
        }
        f as i64
    };
    is_plausible_timestamp_ms(ts, now_ms).then_some(ts)
}

fn normalize_subagent_header(raw: &str) -> Option<String> {
    match raw.trim().to_ascii_lowercase().as_str() {
        s @ ("collab_spawn" | "review" | "compact" | "memory_consolidation" | "guardian") => {
            Some(s.to_string())
        }
        _ => None,
    }
}

fn subagent_kind_for_header(subagent: &str) -> Option<&'static str> {
    match subagent {
        "collab_spawn" => Some("thread_spawn"),
        "review" => Some("review"),
        "compact" => Some("compact"),
        "memory_consolidation" => Some("memory_consolidation"),
        "guardian" => Some("guardian"),
        _ => None,
    }
}

fn is_valid_subagent_kind(s: &str) -> bool {
    matches!(
        s,
        "thread_spawn" | "review" | "compact" | "memory_consolidation" | "guardian" | "other"
    )
}

fn normalize_request_kind(raw: Option<&Value>) -> String {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(k @ ("turn" | "prewarm" | "memory" | "compaction" | "thread_title")) => k.to_string(),
        _ => "turn".to_string(),
    }
}

fn normalize_sandbox_mode(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(m @ ("read-only" | "workspace-write" | "danger-full-access" | "external-sandbox")) => {
            Some(m.to_string())
        }
        _ => None,
    }
}

fn normalize_history_initialization(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(
            h @ ("new" | "cleared" | "cold_resume" | "warm_fork" | "cold_fork" | "supplied_history"
            | "resumed" | "forked"),
        ) => Some(h.to_string()),
        _ => None,
    }
}

fn normalize_workspace_kind(raw: Option<&Value>) -> Option<String> {
    match raw
        .and_then(Value::as_str)
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        Some(w @ ("projectless" | "project")) => Some(w.to_string()),
        _ => None,
    }
}

fn is_valid_root_agent_path(s: &str) -> bool {
    if s == "/root" {
        return true;
    }
    let Some(rest) = s.strip_prefix("/root/") else {
        return false;
    };
    if rest.is_empty() || rest.ends_with('/') {
        return false;
    }
    rest.split('/').all(|seg| {
        !seg.is_empty()
            && seg != "."
            && seg != ".."
            && seg != "root"
            && seg
                .bytes()
                .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'-')
    })
}

/// Escapes all non-ASCII characters (`> 0x7f`) as lowercase `\uXXXX` UTF-16
/// code units, matching `codex_utils_string::json::to_ascii_json_string`.
pub fn to_ascii_json_string(s: &str) -> String {
    if s.is_ascii() {
        return s.to_string();
    }
    let mut out = String::with_capacity(s.len() + 16);
    let mut utf16_buf = [0u16; 2];
    for ch in s.chars() {
        if ch.is_ascii() {
            out.push(ch);
        } else {
            for unit in ch.encode_utf16(&mut utf16_buf) {
                out.push_str(&format!("\\u{unit:04x}"));
            }
        }
    }
    out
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

struct SaltedLineage<'a> {
    parent_thread: Option<&'a str>,
    parent_turn: Option<&'a str>,
    root_turn: Option<&'a str>,
}

fn fit_turn_metadata_ascii(
    src: &Map<String, Value>,
    include_tool_namespaces: bool,
    fallback_sandbox: &str,
) -> String {
    let mut cp = src.clone();
    if !include_tool_namespaces {
        cp.remove("tool_namespaces_info");
    }
    let encode = |m: &Map<String, Value>| -> String {
        let raw = serde_json::to_string(m).unwrap_or_else(|_| "{}".to_string());
        to_ascii_json_string(&raw)
    };
    let mut ascii = encode(&cp);
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    // 1. Strip any unknown/custom client keys first.
    cp.retain(|k, _| KNOWN_TURN_METADATA_KEYS.contains(&k.as_str()));
    ascii = encode(&cp);
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    // 2. Progressively drop optional bulky fields.
    for drop_key in ["tool_namespaces_info", "model", "reasoning_effort"] {
        if ascii.len() <= MAX_TURN_METADATA_BYTES {
            break;
        }
        cp.remove(drop_key);
        ascii = encode(&cp);
    }
    if ascii.len() <= MAX_TURN_METADATA_BYTES {
        return ascii;
    }

    // 3. Final guarantee <= 8096 bytes while preserving sandbox, request_kind, window_number, and non-null IDs.
    let sb = cp
        .get("sandbox")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| {
            if fallback_sandbox.is_empty() {
                default_sandbox()
            } else {
                fallback_sandbox
            }
        })
        .to_string();
    let req_kind = cp
        .get("request_kind")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("turn")
        .to_string();
    let mut minimal = Map::new();
    if let Some(tid) = cp.get("turn_id").filter(|v| !v.is_null()) {
        minimal.insert("turn_id".to_string(), tid.clone());
    }
    minimal.insert("request_kind".to_string(), Value::String(req_kind));
    minimal.insert("sandbox".to_string(), Value::String(sb));
    for key in [
        "installation_id",
        "session_id",
        "thread_id",
        "window_id",
        "window_number",
        "context_window_id",
    ] {
        if let Some(v) = cp.get(key).filter(|v| !v.is_null()) {
            minimal.insert(key.to_string(), v.clone());
        }
    }
    encode(&minimal)
}

#[allow(clippy::too_many_arguments)]
fn merge_turn_metadata_map(
    mut map: Map<String, Value>,
    ids: &TurnIdentity,
    lineage: SaltedLineage<'_>,
    subagent: Option<&str>,
    is_guardian: bool,
    model: &str,
    reasoning_effort: &str,
    responses_lite: bool,
) -> (String, String) {
    // Strip client filesystem paths, git remotes, commit hashes, and unknown keys.
    map.remove("workspaces");
    map.retain(|k, _| KNOWN_TURN_METADATA_KEYS.contains(&k.as_str()));

    let req_kind = normalize_request_kind(map.get("request_kind"));
    map.insert("request_kind".to_string(), Value::String(req_kind.clone()));
    let is_memory = req_kind == "memory";
    let is_prewarm = req_kind == "prewarm";

    if !is_memory {
        map.insert(
            "installation_id".to_string(),
            Value::String(ids.installation_id.clone()),
        );
        map.insert(
            "session_id".to_string(),
            Value::String(ids.session_id.clone()),
        );
        map.insert(
            "thread_id".to_string(),
            Value::String(ids.thread_id.clone()),
        );
        map.insert(
            "window_id".to_string(),
            Value::String(ids.window_id.clone()),
        );
        map.insert(
            "window_number".to_string(),
            Value::Number(ids.window_number.into()),
        );
        map.insert(
            "context_window_id".to_string(),
            Value::String(ids.context_window_id.clone()),
        );
    } else {
        for (key, val) in [
            ("installation_id", &ids.installation_id),
            ("session_id", &ids.session_id),
            ("thread_id", &ids.thread_id),
            ("window_id", &ids.window_id),
            ("context_window_id", &ids.context_window_id),
        ] {
            if map.contains_key(key) {
                map.insert(key.to_string(), Value::String(val.clone()));
            }
        }
        if map.contains_key("window_number") {
            map.insert(
                "window_number".to_string(),
                Value::Number(ids.window_number.into()),
            );
        }
    }
    map.insert(
        "turn_id".to_string(),
        Value::String(if is_prewarm {
            String::new()
        } else {
            ids.turn_id.clone()
        }),
    );

    if let Some(pt) = lineage.parent_thread {
        map.insert(
            "parent_thread_id".to_string(),
            Value::String(pt.to_string()),
        );
        map.remove("forked_from_thread_id");
        map.remove("forked_from_ordinal_exclusive");
    } else if let Some(f) = map
        .get("forked_from_thread_id")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
    {
        map.insert(
            "forked_from_thread_id".to_string(),
            Value::String(salted_entity_uuid_v7(&ids.salt, &f, 0, ids.now_ms)),
        );
    } else {
        map.remove("forked_from_thread_id");
    }
    if let Some(ord_val) = map.get("forked_from_ordinal_exclusive") {
        let valid_ord = ord_val.as_u64().or_else(|| {
            let f = ord_val.as_f64()?;
            (f.is_finite() && f >= 0.0 && f.fract() == 0.0 && f <= u64::MAX as f64)
                .then_some(f as u64)
        });
        match valid_ord {
            Some(ord) => {
                map.insert(
                    "forked_from_ordinal_exclusive".to_string(),
                    Value::Number(ord.into()),
                );
            }
            None => {
                map.remove("forked_from_ordinal_exclusive");
            }
        }
    }
    if let Some(ptu) = lineage.parent_turn {
        map.insert("parent_turn_id".to_string(), Value::String(ptu.to_string()));
    } else {
        map.remove("parent_turn_id");
    }
    if let Some(rtu) = lineage.root_turn.filter(|_| !is_prewarm) {
        map.insert("root_turn_id".to_string(), Value::String(rtu.to_string()));
    } else {
        map.remove("root_turn_id");
    }

    if is_prewarm {
        map.remove("turn_started_at_unix_ms");
    } else if let Some(ts) = map
        .get("turn_started_at_unix_ms")
        .and_then(|v| valid_turn_start_ms(v, ids.now_ms))
    {
        map.insert(
            "turn_started_at_unix_ms".to_string(),
            Value::Number(ts.into()),
        );
    } else {
        map.remove("turn_started_at_unix_ms");
        if ids.now_ms > 0 {
            map.insert(
                "turn_started_at_unix_ms".to_string(),
                Value::Number(ids.now_ms.into()),
            );
        }
    }

    let eff_sandbox = if ids.sandbox.is_empty() {
        default_sandbox()
    } else {
        ids.sandbox
    };
    let existing_sb = map
        .get("sandbox")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string();
    let final_sandbox = align_turn_sandbox(&existing_sb, ids, eff_sandbox);
    map.insert("sandbox".to_string(), Value::String(final_sandbox.clone()));

    let is_subagent_turn = subagent.is_some() || lineage.parent_thread.is_some() || is_guardian;
    if !is_memory && is_subagent_turn {
        let existing_sk = map
            .get("subagent_kind")
            .and_then(Value::as_str)
            .map(|s| s.trim().to_ascii_lowercase())
            .filter(|s| is_valid_subagent_kind(s));
        if let Some(sk) = existing_sk {
            map.insert("subagent_kind".to_string(), Value::String(sk));
        } else if let Some(mapped) = subagent.and_then(subagent_kind_for_header) {
            map.insert(
                "subagent_kind".to_string(),
                Value::String(mapped.to_string()),
            );
        } else {
            map.remove("subagent_kind");
        }
    } else {
        map.remove("subagent_kind");
    }

    let is_turn = req_kind == "turn";
    let default_sandbox_mode = if final_sandbox == "none" {
        "danger-full-access"
    } else {
        "workspace-write"
    };

    if is_memory {
        let mode = normalize_sandbox_mode(map.get("sandbox_mode"))
            .unwrap_or_else(|| "read-only".to_string());
        map.insert("sandbox_mode".to_string(), Value::String(mode));
        if map.contains_key("history_initialization") {
            let hi = normalize_history_initialization(map.get("history_initialization"))
                .unwrap_or_else(|| "new".to_string());
            map.insert("history_initialization".to_string(), Value::String(hi));
        }
        map.insert(
            "thread_source".to_string(),
            Value::String("memory_consolidation".to_string()),
        );
        map.insert(
            "turn_trigger".to_string(),
            Value::String("memory_consolidation".to_string()),
        );
        map.remove("workspace_kind");
    } else if is_turn || is_prewarm {
        let mode = match map.get("sandbox_mode") {
            None => default_sandbox_mode.to_string(),
            Some(Value::String(s)) if s.trim().is_empty() => default_sandbox_mode.to_string(),
            other => normalize_sandbox_mode(other).unwrap_or_else(|| "workspace-write".to_string()),
        };
        map.insert("sandbox_mode".to_string(), Value::String(mode));
        let hi = normalize_history_initialization(map.get("history_initialization"))
            .unwrap_or_else(|| "new".to_string());
        map.insert("history_initialization".to_string(), Value::String(hi));

        if is_guardian {
            map.insert(
                "thread_source".to_string(),
                Value::String("guardian_review".to_string()),
            );
            map.remove("turn_trigger");
            map.remove("workspace_kind");
        } else {
            let existing_ts = non_empty_trimmed(map.get("thread_source")).unwrap_or_default();
            let ts = if is_subagent_turn
                && (existing_ts.is_empty() || existing_ts.eq_ignore_ascii_case("user"))
            {
                "subagent".to_string()
            } else if existing_ts.is_empty() {
                "user".to_string()
            } else {
                existing_ts
            };
            map.insert("thread_source".to_string(), Value::String(ts.clone()));

            if is_prewarm {
                map.remove("turn_trigger");
                map.remove("workspace_kind");
            } else {
                if non_empty_trimmed(map.get("turn_trigger")).is_none() {
                    if subagent == Some("memory_consolidation") {
                        map.insert(
                            "turn_trigger".to_string(),
                            Value::String("memory_consolidation".to_string()),
                        );
                    } else if ts == "user" || ts == "subagent" {
                        map.insert(
                            "turn_trigger".to_string(),
                            Value::String("user".to_string()),
                        );
                    } else {
                        map.remove("turn_trigger");
                    }
                }
                if is_subagent_turn || ts != "user" {
                    map.remove("workspace_kind");
                } else if map.contains_key("workspace_kind") {
                    let wk = normalize_workspace_kind(map.get("workspace_kind"))
                        .unwrap_or_else(|| "projectless".to_string());
                    map.insert("workspace_kind".to_string(), Value::String(wk));
                } else if map.get("turn_trigger").and_then(Value::as_str) == Some("user") {
                    map.insert(
                        "workspace_kind".to_string(),
                        Value::String("projectless".to_string()),
                    );
                }
            }
        }
    } else {
        if map.contains_key("sandbox_mode") {
            let sm = normalize_sandbox_mode(map.get("sandbox_mode"))
                .unwrap_or_else(|| "workspace-write".to_string());
            map.insert("sandbox_mode".to_string(), Value::String(sm));
        }
        if map.contains_key("history_initialization") {
            let hi = normalize_history_initialization(map.get("history_initialization"))
                .unwrap_or_else(|| "new".to_string());
            map.insert("history_initialization".to_string(), Value::String(hi));
        }
        if is_guardian {
            map.insert(
                "thread_source".to_string(),
                Value::String("guardian_review".to_string()),
            );
            map.remove("turn_trigger");
            map.remove("workspace_kind");
        } else if is_subagent_turn {
            map.remove("workspace_kind");
        } else if map.contains_key("workspace_kind") {
            let wk = normalize_workspace_kind(map.get("workspace_kind"))
                .unwrap_or_else(|| "projectless".to_string());
            map.insert("workspace_kind".to_string(), Value::String(wk));
        }
    }

    if is_turn || is_prewarm {
        if !map.get("analytics_enabled").is_some_and(Value::is_boolean) {
            map.insert("analytics_enabled".to_string(), Value::Bool(true));
        }
    } else if map.contains_key("analytics_enabled")
        && !map.get("analytics_enabled").is_some_and(Value::is_boolean)
    {
        map.insert("analytics_enabled".to_string(), Value::Bool(true));
    }

    if is_memory {
        map.remove("agent_name");
    } else {
        let valid_agent = map
            .get("agent_name")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| is_valid_root_agent_path(s))
            .map(ToString::to_string);
        map.insert(
            "agent_name".to_string(),
            Value::String(valid_agent.unwrap_or_else(|| "/root".to_string())),
        );
    }

    let repl_req = model_requires_node_repl_auto_review(model);
    for (key, def_bool, require_non_mem) in [
        ("auto_review_enabled", false, true),
        ("node_repl_auto_review_required", repl_req, true),
        ("node_repl_disabled", false, true),
        ("guardian_recorded_items", false, false),
        ("history_ingest_requested", false, false),
    ] {
        if map.contains_key(key) {
            if !map.get(key).is_some_and(Value::is_boolean) {
                map.insert(key.to_string(), Value::Bool(def_bool));
            }
        } else if require_non_mem && !is_memory {
            map.insert(key.to_string(), Value::Bool(def_bool));
        }
    }

    if map
        .get("tool_namespaces_info")
        .is_some_and(|v| !v.is_object() || !responses_lite)
    {
        map.remove("tool_namespaces_info");
    }
    if map.get("compaction").is_some_and(|v| !v.is_object()) {
        map.remove("compaction");
    }

    if req_kind != "compaction" {
        if !model.is_empty() {
            map.insert("model".to_string(), Value::String(model.to_string()));
        }
        if !reasoning_effort.is_empty() {
            map.insert(
                "reasoning_effort".to_string(),
                Value::String(reasoning_effort.to_string()),
            );
        }
    }

    let body_tm = fit_turn_metadata_ascii(&map, true, eff_sandbox);
    let header_tm = fit_turn_metadata_ascii(&map, false, eff_sandbox);
    (header_tm, body_tm)
}

fn non_empty_trimmed(val: Option<&Value>) -> Option<String> {
    val.and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

pub fn merge_client_metadata(
    existing: Option<Value>,
    ids: &TurnIdentity,
    originator: &str,
    model: &str,
    reasoning_effort: &str,
    inferred_lite: bool,
) -> MergedMetadata {
    let mut cm = Map::new();
    let mut raw_tm: Option<String> = None;
    let mut raw_parent_thread: Option<String> = None;
    let mut raw_parent_turn: Option<String> = None;
    let mut raw_root_turn: Option<String> = None;

    if let Some(Value::Object(in_map)) = existing {
        for (k, v) in in_map {
            let key = k.trim();
            let Some(val_str) = v.as_str() else { continue };
            if key.is_empty() {
                continue;
            }
            let trimmed_val = val_str.trim();
            match key {
                "x-codex-installation-id"
                | "session_id"
                | "thread_id"
                | "turn_id"
                | "x-codex-window-id" => {}
                "x-codex-turn-metadata" => raw_tm = Some(val_str.to_string()),
                "x-codex-parent-thread-id" if !trimmed_val.is_empty() => {
                    raw_parent_thread = Some(trimmed_val.to_string());
                }
                "parent_turn_id" if !trimmed_val.is_empty() => {
                    raw_parent_turn = Some(trimmed_val.to_string());
                }
                "root_turn_id" if !trimmed_val.is_empty() => {
                    raw_root_turn = Some(trimmed_val.to_string());
                }
                "x-codex-parent-thread-id" | "parent_turn_id" | "root_turn_id" => {}
                _ => {
                    cm.insert(key.to_string(), Value::String(val_str.to_string()));
                }
            }
        }
    }

    let tm_map = raw_tm
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .and_then(|s| match serde_json::from_str::<Value>(s) {
            Ok(Value::Object(m)) => Some(m),
            _ => None,
        })
        .unwrap_or_default();

    let resolve_salted_id =
        |precomputed: &Option<String>, raw_opt: Option<String>, tm_key: &str| {
            precomputed.clone().or_else(|| {
                raw_opt
                    .or_else(|| non_empty_trimmed(tm_map.get(tm_key)))
                    .map(|p| salted_entity_uuid_v7(&ids.salt, &p, 0, ids.now_ms))
            })
        };

    let salted_parent_thread = resolve_salted_id(
        &ids.salted_parent_thread,
        raw_parent_thread,
        "parent_thread_id",
    );
    let salted_parent_turn =
        resolve_salted_id(&ids.salted_parent_turn, raw_parent_turn, "parent_turn_id");
    let mut salted_root_turn =
        resolve_salted_id(&ids.salted_root_turn, raw_root_turn, "root_turn_id");

    let subagent = ids.subagent.clone().or_else(|| {
        cm.get("x-openai-subagent")
            .and_then(Value::as_str)
            .and_then(normalize_subagent_header)
    });
    cm.remove("x-openai-subagent");

    let is_memory_kind = tm_map
        .get("request_kind")
        .and_then(Value::as_str)
        .is_some_and(|rk| rk.trim().eq_ignore_ascii_case("memory"));
    let is_guardian = subagent.as_deref() == Some("guardian")
        || tm_map
            .get("thread_source")
            .and_then(Value::as_str)
            .is_some_and(|ts| ts.trim().eq_ignore_ascii_case("guardian_review"));
    if is_memory_kind && salted_parent_turn.is_none() {
        salted_root_turn = None;
    }

    let turn_state = non_empty_trimmed(cm.get("x-codex-turn-state"));
    let is_truthy = |key: &str| {
        cm.get(key)
            .and_then(Value::as_str)
            .is_some_and(|s| s.trim().eq_ignore_ascii_case("true"))
    };
    let is_falsy = |key: &str| {
        cm.get(key)
            .and_then(Value::as_str)
            .is_some_and(|s| s.trim().eq_ignore_ascii_case("false"))
    };
    let responses_lite = !is_falsy("x-openai-internal-codex-responses-lite")
        && (inferred_lite || is_truthy("x-openai-internal-codex-responses-lite"));
    let memgen_request = ids.session_prefix == "memory_consolidation"
        || subagent.as_deref() == Some("memory_consolidation")
        || is_truthy("x-openai-memgen-request");

    let (header_turn_meta, body_turn_meta) = merge_turn_metadata_map(
        tm_map,
        ids,
        SaltedLineage {
            parent_thread: salted_parent_thread.as_deref(),
            parent_turn: salted_parent_turn.as_deref(),
            root_turn: salted_root_turn.as_deref(),
        },
        subagent.as_deref(),
        is_guardian,
        model,
        reasoning_effort,
        responses_lite,
    );

    let mut clean_cm = Map::new();
    clean_cm.insert(
        "x-codex-installation-id".to_string(),
        Value::String(ids.installation_id.clone()),
    );
    let eff_orig = non_empty_trimmed(cm.get("originator"))
        .or_else(|| {
            let trimmed = originator.trim();
            (!trimmed.is_empty()).then(|| trimmed.to_string())
        })
        .unwrap_or_else(|| "codex_cli_rs".to_string());
    clean_cm.insert("originator".to_string(), Value::String(eff_orig));
    clean_cm.insert(
        "session_id".to_string(),
        Value::String(ids.session_id.clone()),
    );
    clean_cm.insert(
        "thread_id".to_string(),
        Value::String(ids.thread_id.clone()),
    );
    clean_cm.insert("turn_id".to_string(), Value::String(ids.turn_id.clone()));
    clean_cm.insert(
        "x-codex-window-id".to_string(),
        Value::String(ids.window_id.clone()),
    );
    if let Some(ref sa) = subagent {
        clean_cm.insert("x-openai-subagent".to_string(), Value::String(sa.clone()));
    }
    if let Some(ref pt) = salted_parent_thread {
        clean_cm.insert(
            "x-codex-parent-thread-id".to_string(),
            Value::String(pt.clone()),
        );
    }
    if let Some(ref ptu) = salted_parent_turn {
        clean_cm.insert("parent_turn_id".to_string(), Value::String(ptu.clone()));
    }
    if let Some(ref rtu) = salted_root_turn {
        clean_cm.insert("root_turn_id".to_string(), Value::String(rtu.clone()));
    }
    clean_cm.insert(
        "x-codex-turn-metadata".to_string(),
        Value::String(body_turn_meta),
    );
    if !is_guardian {
        let gcr = match non_empty_trimmed(cm.get("guardian_credits_requested")).as_deref() {
            Some(s) if s.eq_ignore_ascii_case("false") => "false",
            _ => "true",
        };
        clean_cm.insert(
            "guardian_credits_requested".to_string(),
            Value::String(gcr.to_string()),
        );
    }

    MergedMetadata {
        header_turn_meta,
        client_metadata: clean_cm,
        subagent,
        parent_thread_id: salted_parent_thread,
        turn_state,
        responses_lite,
        memgen_request,
        is_guardian,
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

fn push_valid_header(headers: &mut Vec<(String, String)>, name: &str, value: &str) {
    if http::HeaderValue::from_str(value).is_ok() {
        headers.push((name.to_string(), value.to_string()));
    }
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

fn role_message_item(role: &str, text: &str, item_id: Option<String>) -> Value {
    let mut m = Map::new();
    if let Some(id) = item_id.filter(|s| !s.is_empty()) {
        m.insert("id".to_string(), Value::String(id));
    }
    m.insert("type".to_string(), Value::String("message".to_string()));
    m.insert("role".to_string(), Value::String(role.to_string()));
    m.insert(
        "content".to_string(),
        json!([{
            "type": "input_text",
            "text": text,
        }]),
    );
    Value::Object(m)
}

fn is_client_allocated_input_item(map: &Map<String, Value>) -> bool {
    if map.get("encrypted_content").is_some_and(|v| !v.is_null())
        || map
            .get("encrypted_function_args")
            .is_some_and(|v| !v.is_null())
    {
        return false;
    }
    match map.get("type").and_then(Value::as_str).unwrap_or_default() {
        "additional_tools" | "configuration_update" => true,
        "" | "message" => matches!(
            map.get("role").and_then(Value::as_str).unwrap_or_default(),
            "user" | "developer" | "system"
        ),
        _ => false,
    }
}

fn extract_message_input_text(content: Option<&Value>) -> String {
    match content {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(parts)) => parts
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect(),
        _ => String::new(),
    }
}

fn rewrite_input_element(item: &mut Value, ids: &TurnIdentity) {
    let Some(map) = item.as_object_mut() else {
        return;
    };
    if map.get("role").and_then(Value::as_str) == Some("system") {
        map.insert("role".to_string(), Value::String("developer".to_string()));
    }
    rewrite_input_item_id(map, ids);
}

fn split_client_item_id(raw: &str) -> Option<(&'static str, &str)> {
    // Match `"msg_input_"` BEFORE `"msg_"` so user message IDs (`msg_input_<uuidv7>`)
    // never split at the first underscore into `("msg", "input_<uuid>")`.
    for prefix in ["msg_input_", "msg_", "at_", "cu_"] {
        if let Some(rest) = raw.strip_prefix(prefix) {
            return Some((prefix, rest));
        }
    }
    None
}

fn recompute_client_item_uuid_v5(
    prefix: &str,
    uuid_part: &str,
    map: &Map<String, Value>,
    ids: &TurnIdentity,
) -> Option<String> {
    if ids.raw_client_thread_id.is_empty() {
        return None;
    }
    match prefix {
        "msg_" => {
            let txt = extract_message_input_text(map.get("content"));
            let expected = thread_content_uuid_v5(&ids.raw_client_thread_id, txt.as_bytes());
            uuid_part
                .eq_ignore_ascii_case(&expected)
                .then(|| thread_content_uuid_v5(&ids.thread_id, txt.as_bytes()))
        }
        "at_" => {
            let raw_tools = serde_json::to_vec(map.get("tools")?).ok()?;
            let expected = thread_content_uuid_v5(&ids.raw_client_thread_id, &raw_tools);
            uuid_part
                .eq_ignore_ascii_case(&expected)
                .then(|| thread_content_uuid_v5(&ids.thread_id, &raw_tools))
        }
        _ => None,
    }
}

fn rewrite_input_item_id(map: &mut Map<String, Value>, ids: &TurnIdentity) {
    if !is_client_allocated_input_item(map) {
        return;
    }
    let Some(id_str) = map
        .get("id")
        .and_then(Value::as_str)
        .map(ToString::to_string)
    else {
        return;
    };
    let Some((prefix, uuid_part)) = split_client_item_id(&id_str) else {
        return;
    };
    let Some((_, ver)) = parse_uuid_bytes(uuid_part) else {
        return;
    };
    let new_uuid = match ver {
        4 => salted_uuid_v4(&ids.salt, "item", uuid_part),
        5 => recompute_client_item_uuid_v5(prefix, uuid_part, map, ids)
            .unwrap_or_else(|| salted_uuid_v5(&ids.salt, uuid_part)),
        7 => salted_entity_uuid_v7(&ids.salt, uuid_part, 0, ids.now_ms),
        _ => return,
    };
    map.insert(
        "id".to_string(),
        Value::String(format!("{prefix}{new_uuid}")),
    );
}

fn normalize_service_tier(raw: Option<Value>) -> Option<&'static str> {
    match raw?.as_str()?.trim().to_ascii_lowercase().as_str() {
        "fast" | "priority" => Some("priority"),
        "auto" => Some("auto"),
        "default" => Some("default"),
        "flex" => Some("flex"),
        _ => None,
    }
}

fn default_reasoning_effort_for_model(model: &str) -> &'static str {
    let m = model.trim().to_ascii_lowercase();
    let slug = m.rsplit('/').next().unwrap_or(&m).trim();
    match slug {
        "gpt-6.3-astra"
        | "gpt-6.2-sol"
        | "gpt-6.2-astra"
        | "gpt-6.1-sol"
        | "gpt-6.1-terra"
        | "gpt-6-astra"
        | "gpt-5.6-sol"
        | "gpt-daybreak-blue-latest" => "low",
        "gpt-6"
        | "gpt-6-sol"
        | "gpt-6-luna"
        | "gpt-5.6"
        | "gpt-5.6-terra"
        | "gpt-5.6-luna"
        | "codex-auto-review"
        | "gpt-daybreak-red-latest"
        | "gpt-5.5" => "medium",
        _ if slug.starts_with("gpt-6") => "low",
        _ => "medium",
    }
}

fn model_uses_responses_lite(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    let slug = m.rsplit('/').next().unwrap_or(&m).trim();
    slug.starts_with("gpt-6")
        || slug.starts_with("gpt-5.6")
        || slug.starts_with("gpt-daybreak")
        || slug == "codex-auto-review"
}

fn model_supports_verbosity(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    let slug = m.rsplit('/').next().unwrap_or(&m).trim();
    slug.starts_with("gpt-6")
        || slug.starts_with("gpt-5")
        || slug.starts_with("gpt-daybreak")
        || slug.contains("codex")
        || slug.starts_with("o1")
        || slug.starts_with("o3")
        || slug.starts_with("o4")
}

fn normalize_reasoning_effort_str(raw: &str, model: &str) -> String {
    let lower = raw.trim().to_ascii_lowercase();
    if lower == "minimal" && model_uses_responses_lite(model) {
        return "low".to_string();
    }
    match lower.as_str() {
        "none" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max" => lower,
        _ => default_reasoning_effort_for_model(model).to_string(),
    }
}

fn sanitize_reasoning_value(
    raw: Option<Value>,
    model: &str,
    allow_all_turns: bool,
) -> (Option<Value>, String) {
    let Some(val) = raw else {
        return (None, String::new());
    };
    if val.is_null() {
        return (Some(Value::Null), String::new());
    }
    let Some(in_map) = val.as_object() else {
        let fb = match val.as_str() {
            Some(s) if !s.trim().is_empty() => normalize_reasoning_effort_str(s, model),
            _ => default_reasoning_effort_for_model(model).to_string(),
        };
        let mut rebuilt = Map::new();
        rebuilt.insert("effort".to_string(), Value::String(fb.clone()));
        if fb != "none" {
            rebuilt.insert("summary".to_string(), Value::String("auto".to_string()));
        }
        return (Some(Value::Object(rebuilt)), fb);
    };

    let mut out = Map::new();
    let mut eff_str = String::new();
    if let Some(ef) = in_map.get("effort") {
        match ef {
            Value::String(s) if !s.trim().is_empty() => {
                let norm = normalize_reasoning_effort_str(s, model);
                eff_str = norm.clone();
                out.insert("effort".to_string(), Value::String(norm));
            }
            Value::Number(n) if n.as_u64().is_some_and(|u| u > 0) => {
                let u = n.as_u64().unwrap();
                eff_str = u.to_string();
                out.insert("effort".to_string(), Value::Number(u.into()));
            }
            Value::Null => {}
            _ => {
                let fb = default_reasoning_effort_for_model(model).to_string();
                eff_str = fb.clone();
                out.insert("effort".to_string(), Value::String(fb));
            }
        }
    }

    if eff_str != "none" {
        if let Some(sm) = in_map.get("summary") {
            match sm
                .as_str()
                .map(|s| s.trim().to_ascii_lowercase())
                .as_deref()
            {
                Some("none") => {}
                Some(s @ ("auto" | "concise" | "detailed")) => {
                    out.insert("summary".to_string(), Value::String(s.to_string()));
                }
                _ if !sm.is_null() => {
                    out.insert("summary".to_string(), Value::String("auto".to_string()));
                }
                _ => {}
            }
        }
    }

    if let Some(cx) = in_map.get("context").and_then(Value::as_str) {
        match cx.trim().to_ascii_lowercase().as_str() {
            c @ ("auto" | "current_turn") => {
                out.insert("context".to_string(), Value::String(c.to_string()));
            }
            "all_turns" if allow_all_turns => {
                out.insert(
                    "context".to_string(),
                    Value::String("all_turns".to_string()),
                );
            }
            _ => {}
        }
    }

    if out.is_empty() {
        (Some(Value::Null), String::new())
    } else {
        (Some(Value::Object(out)), eff_str)
    }
}

fn sanitize_text_controls_value(raw: Option<Value>, model: &str) -> Option<Value> {
    let Value::Object(in_map) = raw? else {
        return None;
    };
    let mut out = Map::new();
    if model_supports_verbosity(model) {
        if let Some(v) = in_map
            .get("verbosity")
            .and_then(Value::as_str)
            .map(|s| s.trim().to_ascii_lowercase())
            .filter(|s| matches!(s.as_str(), "low" | "medium" | "high"))
        {
            out.insert("verbosity".to_string(), Value::String(v));
        }
    }
    if let Some(Value::Object(fmt)) = in_map.get("format") {
        match fmt.get("type").and_then(Value::as_str).map(str::trim) {
            Some("text") => {
                out.insert("format".to_string(), json!({ "type": "text" }));
            }
            Some("json_object") => {
                out.insert("format".to_string(), json!({ "type": "json_object" }));
            }
            Some("json_schema") => {
                let valid_fmt = fmt.get("schema").is_some_and(Value::is_object)
                    && fmt
                        .get("name")
                        .and_then(Value::as_str)
                        .is_some_and(|n| !n.trim().is_empty());
                if valid_fmt {
                    let mut clean_fmt = Map::new();
                    clean_fmt.insert("type".to_string(), Value::String("json_schema".to_string()));
                    clean_fmt.insert(
                        "strict".to_string(),
                        Value::Bool(fmt.get("strict").and_then(Value::as_bool).unwrap_or(false)),
                    );
                    clean_fmt.insert("schema".to_string(), fmt.get("schema").unwrap().clone());
                    clean_fmt.insert(
                        "name".to_string(),
                        Value::String(
                            fmt.get("name")
                                .and_then(Value::as_str)
                                .unwrap()
                                .trim()
                                .to_string(),
                        ),
                    );
                    if let Some(desc) = fmt
                        .get("description")
                        .and_then(Value::as_str)
                        .map(str::trim)
                        .filter(|d| !d.is_empty())
                    {
                        clean_fmt
                            .insert("description".to_string(), Value::String(desc.to_string()));
                    }
                    out.insert("format".to_string(), Value::Object(clean_fmt));
                }
            }
            _ => {}
        }
    }
    (!out.is_empty()).then_some(Value::Object(out))
}

fn is_valid_encrypted_content_include_item(s: &str) -> bool {
    let Some(prefix) = s.strip_suffix(".encrypted_content") else {
        return false;
    };
    !prefix.is_empty()
        && !prefix.starts_with('.')
        && !prefix.ends_with('.')
        && !prefix.contains("..")
        && prefix
            .bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'.')
}

/// Rewrites an incoming Responses JSON payload into the exact official `codex-rs`
/// `0.179.0` HTTP `ResponsesApiRequest` shape and builds matching headers.
pub fn build_codex_responses_request(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    base_url: Option<&str>,
    raw_body: &[u8],
) -> Result<BuiltCodexRequest, String> {
    let parsed: Value =
        serde_json::from_slice(raw_body).map_err(|e| format!("invalid JSON request body: {e}"))?;
    let Value::Object(mut obj) = parsed else {
        return Err("request body must be a JSON object".to_string());
    };

    let pck_hint = obj
        .get("prompt_cache_key")
        .and_then(Value::as_str)
        .map(ToString::to_string);
    let eff_orig = acc.effective_originator(cli_originator);
    let eff_ua = acc.effective_user_agent(cli_user_agent, &eff_orig);
    let mut ids = derive_turn_identity(&acc.installation_id, pck_hint.as_deref(), raw_body);
    ids.apply_user_agent(&eff_ua);

    let model = obj
        .get("model")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_RESPONSES_MODEL)
        .to_string();
    obj.insert("model".to_string(), Value::String(model.clone()));

    let mut service_tier = normalize_service_tier(obj.remove("service_tier")).unwrap_or_default();
    if obj.get("tools").is_some_and(|v| !v.is_array()) {
        obj.remove("tools");
    }
    if obj
        .get("prompt_cache_options")
        .is_some_and(|v| !v.is_object())
    {
        obj.remove("prompt_cache_options");
    }
    if obj
        .get("access_programs")
        .is_some_and(|v| !v.is_null() && !v.is_object())
    {
        obj.remove("access_programs");
    }
    if let Some(rc) = obj.get("request_country") {
        let valid_rc = rc.is_null()
            || rc
                .as_str()
                .is_some_and(|s| s.len() == 2 && s.bytes().all(|b| b.is_ascii_uppercase()));
        if !valid_rc {
            obj.remove("request_country");
        }
    }

    let inferred_lite = obj
        .get("reasoning")
        .and_then(Value::as_object)
        .and_then(|r| r.get("context"))
        .and_then(Value::as_str)
        .is_some_and(|s| s.trim().eq_ignore_ascii_case("all_turns"));
    let (sanitized_reasoning, reasoning_effort) =
        sanitize_reasoning_value(obj.remove("reasoning"), &model, inferred_lite);
    if let Some(r_val) = sanitized_reasoning {
        obj.insert("reasoning".to_string(), r_val);
    }
    match sanitize_text_controls_value(obj.remove("text"), &model) {
        Some(t_val) => {
            obj.insert("text".to_string(), t_val);
        }
        None => {
            obj.remove("text");
        }
    }

    let merged = merge_client_metadata(
        obj.remove("client_metadata"),
        &ids,
        &eff_orig,
        &model,
        &reasoning_effort,
        inferred_lite,
    );
    if merged.is_guardian {
        service_tier = "";
    }
    if !service_tier.is_empty() {
        obj.insert(
            "service_tier".to_string(),
            Value::String(service_tier.to_string()),
        );
    }

    for &field in UNSUPPORTED_FIELDS {
        obj.remove(field);
    }

    if obj
        .remove("stream_options")
        .and_then(|so| {
            so.as_object()
                .and_then(|m| m.get("reasoning_summary_delivery"))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| s.eq_ignore_ascii_case("sequential_cutoff"))
                .map(ToString::to_string)
        })
        .is_some()
    {
        obj.insert(
            "stream_options".to_string(),
            json!({ "reasoning_summary_delivery": "sequential_cutoff" }),
        );
    }

    let dev_prefix = match obj.remove("instructions") {
        Some(Value::String(s)) if !s.is_empty() => {
            let msg_id = format!(
                "msg_{}",
                thread_content_uuid_v5(&ids.thread_id, s.as_bytes())
            );
            Some(role_message_item("developer", &s, Some(msg_id)))
        }
        _ => None,
    };

    let rewritten_input = match obj.remove("input") {
        None | Some(Value::Null) => Value::Array(dev_prefix.into_iter().collect()),
        Some(Value::String(s)) if s.trim().is_empty() => {
            Value::Array(dev_prefix.into_iter().collect())
        }
        Some(Value::String(s)) => {
            let mut out: Vec<Value> = dev_prefix.into_iter().collect();
            out.push(role_message_item("user", &s, None));
            Value::Array(out)
        }
        Some(Value::Array(items)) => {
            let mut out = Vec::with_capacity(items.len() + usize::from(dev_prefix.is_some()));
            if let Some(dev) = dev_prefix {
                out.push(dev);
            }
            for mut item in items {
                rewrite_input_element(&mut item, &ids);
                out.push(item);
            }
            Value::Array(out)
        }
        Some(mut other) => {
            rewrite_input_element(&mut other, &ids);
            let mut out: Vec<Value> = dev_prefix.into_iter().collect();
            out.push(other);
            Value::Array(out)
        }
    };
    obj.insert("input".to_string(), rewritten_input);

    obj.insert("store".to_string(), Value::Bool(false));
    obj.insert("stream".to_string(), Value::Bool(true));

    let normalized_tc = match obj.remove("tool_choice") {
        Some(Value::String(s)) => match s.trim().to_ascii_lowercase().as_str() {
            tc @ ("auto" | "none" | "required") => Value::String(tc.to_string()),
            _ => Value::String("auto".to_string()),
        },
        Some(Value::Object(m))
            if m.get("type")
                .and_then(Value::as_str)
                .is_some_and(|t| !t.trim().is_empty()) =>
        {
            Value::Object(m)
        }
        _ => Value::String("auto".to_string()),
    };
    obj.insert("tool_choice".to_string(), normalized_tc);
    if !obj
        .get("parallel_tool_calls")
        .is_some_and(Value::is_boolean)
    {
        obj.insert("parallel_tool_calls".to_string(), Value::Bool(false));
    }

    let mut include_vec: Vec<Value> = Vec::new();
    if let Some(Value::Array(arr)) = obj.remove("include") {
        for v in arr {
            if let Some(s) = v.as_str().map(str::trim) {
                if is_valid_encrypted_content_include_item(s)
                    && !include_vec.iter().any(|x| x.as_str() == Some(s))
                {
                    include_vec.push(Value::String(s.to_string()));
                }
            }
        }
    }
    if !include_vec
        .iter()
        .any(|v| v.as_str() == Some("reasoning.encrypted_content"))
    {
        include_vec.push(Value::String("reasoning.encrypted_content".to_string()));
    }
    obj.insert("include".to_string(), Value::Array(include_vec));

    obj.insert(
        "prompt_cache_key".to_string(),
        Value::String(ids.prompt_cache_key.clone()),
    );
    obj.insert(
        "client_metadata".to_string(),
        Value::Object(merged.client_metadata),
    );
    obj.retain(|k, _| ALLOWED_HTTP_RESPONSES_FIELDS.contains(&k.as_str()));

    let body =
        serde_json::to_vec(&Value::Object(obj)).map_err(|e| format!("encode request JSON: {e}"))?;
    let mut headers = build_responses_headers(
        acc,
        cli_originator,
        cli_user_agent,
        &ids,
        &merged.header_turn_meta,
        &model,
        service_tier,
    );
    if merged.is_guardian {
        headers.retain(|(k, _)| k != "x-codex-routing-hint");
    }
    if let Some(ref sa) = merged.subagent {
        push_valid_header(&mut headers, "x-openai-subagent", sa);
    }
    if merged.memgen_request {
        headers.push(("x-openai-memgen-request".to_string(), "true".to_string()));
    }
    if let Some(ref pid) = merged.parent_thread_id {
        push_valid_header(&mut headers, "x-codex-parent-thread-id", pid);
    }
    if let Some(ref ts) = merged.turn_state {
        push_valid_header(&mut headers, "x-codex-turn-state", ts);
    }
    if merged.responses_lite {
        headers.push((
            "x-openai-internal-codex-responses-lite".to_string(),
            "true".to_string(),
        ));
    }

    Ok(BuiltCodexRequest {
        url: normalize_responses_url(base_url),
        headers,
        body,
        model,
    })
}

/// Converts a standard OpenAI `/v1/chat/completions` JSON request body into a
/// Responses JSON payload ready for `build_codex_responses_request`.
pub fn chat_completions_to_responses_body(raw_body: &[u8]) -> Result<(Vec<u8>, bool), String> {
    let val: Value = serde_json::from_slice(raw_body)
        .map_err(|e| format!("invalid chat completions JSON: {e}"))?;
    let Some(obj) = val.as_object() else {
        return Err("chat completions body must be a JSON object".to_string());
    };
    let stream = obj.get("stream").and_then(Value::as_bool).unwrap_or(false);
    let model = obj
        .get("model")
        .and_then(Value::as_str)
        .unwrap_or(DEFAULT_RESPONSES_MODEL);

    let mut input_items = Vec::new();
    if let Some(messages) = obj.get("messages").and_then(Value::as_array) {
        for msg in messages {
            let role = msg.get("role").and_then(Value::as_str).unwrap_or("user");
            let mapped_role = if role == "system" { "developer" } else { role };
            let content_type = if mapped_role == "assistant" {
                "output_text"
            } else {
                "input_text"
            };
            let text = extract_message_input_text(msg.get("content"));
            input_items.push(json!({
                "type": "message",
                "role": mapped_role,
                "content": [{ "type": content_type, "text": text }],
            }));
        }
    }

    let mut out = Map::new();
    out.insert("model".to_string(), Value::String(model.to_string()));
    out.insert("stream".to_string(), Value::Bool(stream));
    out.insert("input".to_string(), Value::Array(input_items));
    if let Some(st) = obj.get("service_tier") {
        out.insert("service_tier".to_string(), st.clone());
    }
    if let Some(re) = obj.get("reasoning_effort").and_then(Value::as_str) {
        out.insert("reasoning".to_string(), json!({ "effort": re }));
    }
    if let Some(pck) = obj.get("prompt_cache_key") {
        out.insert("prompt_cache_key".to_string(), pck.clone());
    }
    let bytes = serde_json::to_vec(&Value::Object(out)).map_err(|e| e.to_string())?;
    Ok((bytes, stream))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn builds_official_0172_responses_payload_and_ascii_turn_metadata() {
        let mut acc = StoredAccount {
            access_token: "at-local".to_string(),
            chatgpt_account_id: "acct-local".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();

        let raw = r#"{"model":"gpt-6-sol","instructions":"用中文回答 🚀","input":"hello","temperature":0.5,"service_tier":"fast","stream_options":{"include_usage":true,"reasoning_summary_delivery":"sequential_cutoff"},"previous_response_id":"resp_1","generate":false,"prompt_cache_key":"conv-42"}"#.as_bytes();
        let http_built = build_codex_responses_request(&acc, None, None, None, raw).unwrap();
        assert_eq!(
            http_built.url,
            "https://chatgpt.com/backend-api/codex/responses"
        );
        let doc: Value = serde_json::from_slice(&http_built.body).unwrap();

        assert_eq!(doc["store"], Value::Bool(false));
        assert_eq!(doc["stream"], Value::Bool(true));
        assert_eq!(doc["service_tier"], Value::String("priority".to_string()));
        assert!(doc.get("type").is_none());
        assert!(doc.get("instructions").is_none());
        assert!(doc.get("temperature").is_none());
        assert!(doc.get("generate").is_none());
        assert_eq!(
            doc["stream_options"],
            json!({ "reasoning_summary_delivery": "sequential_cutoff" })
        );
        assert!(doc.get("previous_response_id").is_none());
        assert_eq!(doc["input"][0]["role"], "developer");
        assert_eq!(doc["input"][1]["role"], "user");
        assert_eq!(
            doc["prompt_cache_key"],
            doc["client_metadata"]["session_id"]
        );
        assert_eq!(
            doc["client_metadata"]["x-codex-installation-id"],
            "550e8400-e29b-41d4-a716-446655440000"
        );

        let tm_hdr = &http_built
            .headers
            .iter()
            .find(|(k, _)| k == "x-codex-turn-metadata")
            .unwrap()
            .1;
        assert!(tm_hdr.is_ascii());
        let tm_val: Value = serde_json::from_str(tm_hdr).unwrap();
        assert_eq!(tm_val["sandbox"], default_sandbox());
        assert_eq!(tm_val["request_kind"], "turn");
    }

    #[test]
    fn preserves_client_metadata_isolates_account_ids_and_strips_workspaces_and_trace_headers() {
        let mut acc1 = StoredAccount {
            access_token: "at-local-1".to_string(),
            chatgpt_account_id: "acct-local-1".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440077".to_string(),
            ..Default::default()
        };
        acc1.normalize(None).unwrap();
        let mut acc2 = StoredAccount {
            access_token: "at-local-2".to_string(),
            chatgpt_account_id: "acct-local-2".to_string(),
            installation_id: "660e8400-e29b-41d4-a716-446655440088".to_string(),
            ..Default::default()
        };
        acc2.normalize(None).unwrap();

        let raw_root_thread = "019ab73f-ef00-7abc-8def-0123456789ab";
        let raw_root_turn = "019ab73f-f0f4-7111-8222-333344445555";
        let raw_child_thread = "019ab740-0288-7333-8444-555566667777";
        let raw_child_turn = "019ab740-02ec-7555-8666-777788889999";
        let raw_msg_input = "msg_input_019ab740-02ec-7555-8666-777788889999";
        let base_text = "Base Codex instructions";
        let raw_base_msg_id = format!(
            "msg_{}",
            thread_content_uuid_v5(raw_root_thread, base_text.as_bytes())
        );

        let root_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "prompt_cache_key": raw_root_thread,
            "conversation": "conv_strip_1",
            "conversation_id": "conv_strip_2",
            "moderation": "auto",
            "context_management": { "compact": true },
            "input": [
                { "id": raw_base_msg_id, "type": "message", "role": "developer", "content": [{ "type": "input_text", "text": base_text }] },
                { "id": raw_msg_input, "type": "message", "role": "user", "content": [{ "type": "input_text", "text": "user question" }] },
                { "id": "rs_019ab73f-f0fa-7bbb-8ccc-ddddeeeeffff", "type": "reasoning", "summary": [], "encrypted_content": "cipher" },
                { "id": "msg_019ab73f-f0fc-7ddd-8eee-ffff00001111", "type": "message", "role": "assistant", "content": [{ "type": "output_text", "text": "prior reply" }] }
            ],
            "client_metadata": {
                "x-codex-installation-id": "client-machine-id",
                "session_id": raw_root_thread,
                "thread_id": raw_root_thread,
                "turn_id": raw_root_turn,
                "root_turn_id": raw_root_turn,
                "x-codex-window-id": format!("{raw_root_thread}:3"),
                "x-codex-turn-state": "sticky-state-1",
                "x-openai-internal-codex-responses-lite": "true",
                "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
                "tracestate": "vendor=leak",
                "x-codex-turn-metadata": json!({
                    "installation_id": "client-machine-id",
                    "session_id": raw_root_thread,
                    "thread_id": raw_root_thread,
                    "turn_id": raw_root_turn,
                    "root_turn_id": raw_root_turn,
                    "turn_started_at_unix_ms": 1_777_777_777_123i64,
                    "request_kind": "compaction",
                    "agent_name": "planner",
                    "sandbox_mode": "workspace-write",
                    "codex_version": "0.172.0",
                    "workspaces": { "/repo/测试": { "latest_git_commit_hash": "deadbeef" } },
                    "tool_namespaces_info": { "mcp": 3 }
                }).to_string()
            }
        }))
        .unwrap();

        let built_root = build_codex_responses_request(&acc1, None, None, None, &root_raw).unwrap();
        let built_root_acc2 =
            build_codex_responses_request(&acc2, None, None, None, &root_raw).unwrap();
        let doc_root: Value = serde_json::from_slice(&built_root.body).unwrap();
        let doc_root_acc2: Value = serde_json::from_slice(&built_root_acc2.body).unwrap();

        for stripped in [
            "conversation",
            "conversation_id",
            "moderation",
            "context_management",
        ] {
            assert!(
                doc_root.get(stripped).is_none(),
                "expected unsupported field {stripped} removed"
            );
        }

        let salted_inst = doc_root["client_metadata"]["x-codex-installation-id"]
            .as_str()
            .unwrap()
            .to_string();
        assert_eq!(salted_inst, "550e8400-e29b-41d4-a716-446655440077");
        assert_ne!(
            salted_inst,
            doc_root_acc2["client_metadata"]["x-codex-installation-id"]
                .as_str()
                .unwrap()
        );
        assert!(built_root
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-installation-id" && v == &salted_inst));

        let salted_root_thread = doc_root["client_metadata"]["thread_id"]
            .as_str()
            .unwrap()
            .to_string();
        let salted_root_turn = doc_root["client_metadata"]["turn_id"]
            .as_str()
            .unwrap()
            .to_string();
        assert!(salted_root_thread.starts_with("019ab73f-ef00-7"));
        assert_ne!(salted_root_thread, raw_root_thread);
        assert_eq!(
            doc_root["client_metadata"]["session_id"],
            salted_root_thread
        );
        assert_eq!(doc_root["prompt_cache_key"], salted_root_thread);
        assert_eq!(
            doc_root["client_metadata"]["x-codex-window-id"],
            format!("{salted_root_thread}:3")
        );
        assert_eq!(
            doc_root["client_metadata"]["root_turn_id"],
            salted_root_turn
        );
        // Default `guardian_credits_requested: "true"` injected automatically on non-guardian turns.
        assert_eq!(
            doc_root["client_metadata"]["guardian_credits_requested"],
            "true"
        );
        assert!(doc_root["client_metadata"]
            .get("x-codex-turn-state")
            .is_none());
        assert!(built_root
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-turn-state" && v == "sticky-state-1"));
        assert!(built_root
            .headers
            .iter()
            .any(|(k, v)| k == "x-openai-internal-codex-responses-lite" && v == "true"));
        // `traceparent` and `tracestate` are stripped from both client_metadata and outbound headers!
        assert!(doc_root["client_metadata"].get("traceparent").is_none());
        assert!(doc_root["client_metadata"].get("tracestate").is_none());
        assert!(!built_root
            .headers
            .iter()
            .any(|(k, _)| k == "traceparent" || k == "tracestate"));

        assert_eq!(
            doc_root["input"][0]["id"],
            format!(
                "msg_{}",
                thread_content_uuid_v5(&salted_root_thread, base_text.as_bytes())
            )
        );
        // `msg_input_<uuidv7>` is matched before `msg_` and salted per account while keeping timestamp!
        let salted_msg_input_1 = doc_root["input"][1]["id"].as_str().unwrap();
        let salted_msg_input_2 = doc_root_acc2["input"][1]["id"].as_str().unwrap();
        assert!(salted_msg_input_1.starts_with("msg_input_019ab740-02ec-7"));
        assert_ne!(salted_msg_input_1, raw_msg_input);
        assert_ne!(salted_msg_input_1, salted_msg_input_2);

        assert_eq!(
            doc_root["input"][2]["id"],
            "rs_019ab73f-f0fa-7bbb-8ccc-ddddeeeeffff"
        );
        assert_eq!(
            doc_root["input"][3]["id"],
            "msg_019ab73f-f0fc-7ddd-8eee-ffff00001111"
        );

        let body_tm: Value = serde_json::from_str(
            doc_root["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(body_tm["installation_id"], salted_inst);
        assert_eq!(body_tm["turn_started_at_unix_ms"], 1_777_777_777_123i64);
        assert_eq!(body_tm["window_number"], 3);
        assert_eq!(body_tm["request_kind"], "compaction");
        assert_eq!(body_tm["agent_name"], "/root");
        assert_eq!(body_tm["sandbox_mode"], "workspace-write");
        assert!(body_tm.get("codex_version").is_none());
        assert!(body_tm.get("workspaces").is_none());
        assert_eq!(body_tm["tool_namespaces_info"]["mcp"], 3);

        let hdr_tm_str = &built_root
            .headers
            .iter()
            .find(|(k, _)| k == "x-codex-turn-metadata")
            .unwrap()
            .1;
        assert!(hdr_tm_str.is_ascii());
        let hdr_tm: Value = serde_json::from_str(hdr_tm_str).unwrap();
        assert!(hdr_tm.get("tool_namespaces_info").is_none());
        assert!(hdr_tm.get("workspaces").is_none());

        // Child subagent turn WITHOUT explicit `session_id` inherits `salted_parent_thread`,
        // and `memory_consolidation` emits `x-openai-memgen-request: true`!
        let child_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "prompt_cache_key": format!("memory_consolidation:{raw_root_thread}"),
            "input": "subtask",
            "client_metadata": {
                "x-codex-installation-id": "client-machine-id",
                "thread_id": raw_child_thread,
                "turn_id": raw_child_turn,
                "parent_turn_id": raw_root_turn,
                "root_turn_id": raw_root_turn,
                "x-openai-subagent": "memory_consolidation",
                "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
                "x-codex-turn-metadata": json!({
                    "parent_thread_id": raw_root_thread,
                    "forked_from_thread_id": raw_root_thread,
                    "request_kind": "turn"
                }).to_string()
            }
        }))
        .unwrap();
        let built_child =
            build_codex_responses_request(&acc1, None, None, None, &child_raw).unwrap();
        let doc_child: Value = serde_json::from_slice(&built_child.body).unwrap();
        let child_tm: Value = serde_json::from_str(
            doc_child["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(
            doc_child["client_metadata"]["session_id"],
            salted_root_thread
        );
        assert_eq!(child_tm["session_id"], salted_root_thread);
        assert_eq!(
            doc_child["prompt_cache_key"],
            format!("memory_consolidation:{salted_root_thread}")
        );
        assert!(doc_child["client_metadata"].get("traceparent").is_none());
        assert!(!built_child
            .headers
            .iter()
            .any(|(k, _)| k == "traceparent" || k == "tracestate"));
        assert!(built_child
            .headers
            .iter()
            .any(|(k, v)| k == "x-openai-memgen-request" && v == "true"));
        assert!(built_child
            .headers
            .iter()
            .any(|(k, v)| k == "session-id" && v == &salted_root_thread));
        assert_eq!(
            doc_child["client_metadata"]["x-codex-parent-thread-id"],
            salted_root_thread
        );
        assert_eq!(child_tm["parent_thread_id"], salted_root_thread);
        assert!(child_tm.get("forked_from_thread_id").is_none());
        assert!(built_child
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-parent-thread-id" && v == &salted_root_thread));
        assert_eq!(
            doc_child["client_metadata"]["parent_turn_id"],
            salted_root_turn
        );
        assert_eq!(
            doc_child["client_metadata"]["root_turn_id"],
            salted_root_turn
        );
        assert_eq!(child_tm["parent_turn_id"], salted_root_turn);
        assert_eq!(child_tm["root_turn_id"], salted_root_turn);
        assert!(child_tm["turn_started_at_unix_ms"].as_i64().unwrap() > 0);

        // `guardian` subagent must NOT auto-inject `guardian_credits_requested: "true"`.
        let guardian_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "input": "review safety",
            "client_metadata": {
                "x-openai-subagent": "guardian"
            }
        }))
        .unwrap();
        let built_guardian =
            build_codex_responses_request(&acc1, None, None, None, &guardian_raw).unwrap();
        let doc_guardian: Value = serde_json::from_slice(&built_guardian.body).unwrap();
        assert!(doc_guardian["client_metadata"]
            .get("guardian_credits_requested")
            .is_none());
    }

    #[test]
    fn parses_profile_email_fallback_and_emits_fedramp_header() {
        use base64::engine::general_purpose::URL_SAFE_NO_PAD;
        use base64::Engine;

        let hdr = URL_SAFE_NO_PAD.encode(br#"{"alg":"none"}"#);
        let payload = URL_SAFE_NO_PAD.encode(
            json!({
                "exp": 1_900_000_000i64,
                "https://api.openai.com/profile": {
                    "email": "fedramp-user@agency.gov"
                },
                "https://api.openai.com/auth": {
                    "chatgpt_account_id": "acct-gov-1",
                    "chatgpt_plan_type": "enterprise",
                    "chatgpt_account_is_fedramp": true
                }
            })
            .to_string()
            .as_bytes(),
        );
        let id_tok = format!("{hdr}.{payload}.sig");

        let mut acc = StoredAccount {
            access_token: "at-gov".to_string(),
            id_token: id_tok,
            installation_id: "550e8400-e29b-41d4-a716-446655440011".to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();
        assert_eq!(acc.email, "fedramp-user@agency.gov");
        assert_eq!(acc.chatgpt_account_id, "acct-gov-1");
        assert_eq!(acc.plan_type, "enterprise");
        assert!(acc.is_fedramp());

        let built = build_codex_responses_request(
            &acc,
            None,
            None,
            None,
            br#"{"model":"gpt-6-sol","input":"hi"}"#,
        )
        .unwrap();
        assert!(built
            .headers
            .iter()
            .any(|(k, v)| k == "x-openai-fedramp" && v == "true"));

        let wham_hdrs = crate::wham::build_wham_headers(&acc, None, None, false);
        assert!(wham_hdrs
            .iter()
            .any(|(k, v)| k == "x-openai-fedramp" && v == "true"));
    }

    #[test]
    fn user_agent_os_aligns_turn_metadata_sandbox() {
        for (ua, client_sb, want_sb) in [
            (
                "codex_cli_rs/0.179.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
                None,
                "seatbelt",
            ),
            (
                "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
                None,
                "windows_sandbox",
            ),
            (
                "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
                None,
                "seccomp",
            ),
            (
                "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
                Some("landlock"),
                "windows_sandbox",
            ),
            (
                "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
                Some("windows_restricted_token"),
                "windows_sandbox",
            ),
            (
                "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
                Some("windows_elevated"),
                "windows_elevated",
            ),
            (
                "codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
                Some("windows_mxc"),
                "windows_mxc",
            ),
            (
                "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
                Some("seatbelt"),
                "seccomp",
            ),
            (
                "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
                Some("bwrap"),
                "seccomp",
            ),
            (
                "codex_cli_rs/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color",
                Some("docker"),
                "seccomp",
            ),
            (
                "codex_cli_rs/0.179.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
                Some("bad"),
                "seatbelt",
            ),
            (
                "codex_cli_rs/0.179.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
                Some("external"),
                "external",
            ),
            (
                "codex_cli_rs/0.179.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
                Some("none"),
                "none",
            ),
        ] {
            let mut acc = StoredAccount {
                access_token: "at".to_string(),
                installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
                user_agent: ua.to_string(),
                ..Default::default()
            };
            acc.normalize(None).unwrap();
            let raw = match client_sb {
                Some(sb) => serde_json::to_vec(&json!({
                    "model": "gpt-6-sol",
                    "input": "hi",
                    "client_metadata": {
                        "x-codex-turn-metadata": json!({ "sandbox": sb }).to_string()
                    }
                }))
                .unwrap(),
                None => br#"{"model":"gpt-6-sol","input":"hi"}"#.to_vec(),
            };
            let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
            let doc: Value = serde_json::from_slice(&built.body).unwrap();
            let body_tm: Value = serde_json::from_str(
                doc["client_metadata"]["x-codex-turn-metadata"]
                    .as_str()
                    .unwrap(),
            )
            .unwrap();
            assert_eq!(
                body_tm["sandbox"], want_sb,
                "ua={ua} client_sb={client_sb:?}"
            );
        }
    }

    #[test]
    fn enforces_0179_field_whitelist_subagent_metadata_and_future_timestamp_guard() {
        let mut acc = StoredAccount {
            access_token: "at-local".to_string(),
            chatgpt_account_id: "acct-local".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();
        let now_ms = unix_now_ms();
        let far_future_ms = now_ms + 30 * 60_000;
        let mut fb = [0x22u8; 16];
        put_uuidv7_ts_ms(&mut fb, far_future_ms);
        fb[6] = (fb[6] & 0x0f) | 0x70;
        fb[8] = (fb[8] & 0x3f) | 0x80;
        let far_future_uuid = format_uuid_bytes(&fb);

        // 1. Unknown top-level keys, invalid reasoning/text/include/stream_options/parallel_tool_calls/tools,
        //    future UUIDv7 / future turn_started_at_unix_ms, and collab_spawn subagent enrichment.
        let raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "input": "subagent work",
            "custom_sdk_private_key": { "leak": true },
            "metadata": { "tag": "bad" },
            "tools": "not-an-array",
            "parallel_tool_calls": "yes",
            "reasoning": {
                "effort": "super_ultra",
                "summary": "verbose_invalid",
                "unknown_subkey": 123
            },
            "text": {
                "verbosity": "extreme",
                "unknown_text_key": "drop"
            },
            "include": ["bad.field", 42, "reasoning.encrypted_content", "message.encrypted_content"],
            "stream_options": { "reasoning_summary_delivery": "auto", "include_usage": true },
            "client_metadata": {
                "thread_id": far_future_uuid,
                "x-openai-subagent": "collab_spawn",
                "x-codex-turn-metadata": json!({
                    "request_kind": "invalid_kind",
                    "sandbox_mode": "invalid_mode",
                    "history_initialization": "bogus_init",
                    "workspace_kind": "bogus_ws",
                    "analytics_enabled": "not-a-bool",
                    "agent_name": "/root/worker",
                    "subagent_kind": "bogus_subagent_kind",
                    "turn_started_at_unix_ms": far_future_ms,
                    "forked_from_ordinal_exclusive": 7,
                    "guardian_recorded_items": true,
                    "history_ingest_requested": true,
                    "subagent_source": "must_strip_0180_field"
                }).to_string()
            }
        }))
        .unwrap();

        let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
        let doc: Value = serde_json::from_slice(&built.body).unwrap();
        assert!(doc.get("custom_sdk_private_key").is_none());
        assert!(doc.get("metadata").is_none());
        assert!(doc.get("tools").is_none());
        assert_eq!(doc["parallel_tool_calls"], Value::Bool(false));
        assert_eq!(
            doc["reasoning"],
            json!({ "effort": "medium", "summary": "auto" })
        );
        assert!(doc.get("text").is_none());
        assert!(doc.get("stream_options").is_none());
        assert_eq!(
            doc["include"],
            json!(["reasoning.encrypted_content", "message.encrypted_content"])
        );

        let out_thread = doc["client_metadata"]["thread_id"].as_str().unwrap();
        let (tb, _) = parse_uuid_bytes(out_thread).unwrap();
        assert!(extract_uuidv7_ts_ms(&tb) <= now_ms + MAX_FUTURE_UUIDV7_SKEW_MS);

        let tm: Value = serde_json::from_str(
            doc["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm["request_kind"], "turn");
        assert_eq!(tm["sandbox_mode"], "workspace-write");
        assert_eq!(tm["history_initialization"], "new");
        assert!(tm.get("workspace_kind").is_none());
        assert_eq!(tm["analytics_enabled"], Value::Bool(true));
        assert_eq!(tm["agent_name"], "/root/worker");
        assert_eq!(tm["subagent_kind"], "thread_spawn");
        assert_eq!(tm["forked_from_ordinal_exclusive"], 7);
        assert_eq!(tm["guardian_recorded_items"], Value::Bool(true));
        assert_eq!(tm["history_ingest_requested"], Value::Bool(true));
        assert!(tm.get("subagent_source").is_none());
        assert!(
            tm["turn_started_at_unix_ms"].as_i64().unwrap() <= now_ms + MAX_FUTURE_UUIDV7_SKEW_MS
        );

        // Root user turn rewrites invalid workspace_kind -> "projectless" and strips stray subagent_kind.
        let root_bad_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "input": "root turn",
            "client_metadata": {
                "x-codex-turn-metadata": json!({
                    "workspace_kind": "bogus_ws",
                    "subagent_kind": "thread_spawn"
                }).to_string()
            }
        }))
        .unwrap();
        let built_rb =
            build_codex_responses_request(&acc, None, None, None, &root_bad_raw).unwrap();
        let doc_rb: Value = serde_json::from_slice(&built_rb.body).unwrap();
        let tm_rb: Value = serde_json::from_str(
            doc_rb["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm_rb["workspace_kind"], "projectless");
        assert!(tm_rb.get("subagent_kind").is_none());

        // 2. Guardian turn strips service_tier, x-codex-routing-hint, turn_trigger, sets thread_source=guardian_review & subagent_kind=guardian.
        let guardian_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "service_tier": "fast",
            "input": "check command",
            "client_metadata": {
                "x-openai-subagent": "guardian",
                "x-codex-turn-metadata": json!({
                    "turn_trigger": "user",
                    "turn_started_at_unix_ms": (now_ms - 1000) as f64 + 0.75
                }).to_string()
            }
        }))
        .unwrap();
        let built_g = build_codex_responses_request(&acc, None, None, None, &guardian_raw).unwrap();
        let doc_g: Value = serde_json::from_slice(&built_g.body).unwrap();
        assert!(doc_g.get("service_tier").is_none());
        assert!(!built_g
            .headers
            .iter()
            .any(|(k, _)| k == "x-codex-routing-hint"));
        let tm_g: Value = serde_json::from_str(
            doc_g["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm_g["thread_source"], "guardian_review");
        assert_eq!(tm_g["subagent_kind"], "guardian");
        assert_eq!(tm_g["agent_name"], "/root");
        assert!(tm_g.get("turn_trigger").is_none());
        assert_eq!(tm_g["turn_started_at_unix_ms"], now_ms - 1000);

        // 3. Memory request sets read-only + memory_consolidation thread_source/turn_trigger and omits agent_name & subagent_kind.
        let mem_raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "input": "consolidate",
            "client_metadata": {
                "x-openai-subagent": "memory_consolidation",
                "x-codex-turn-metadata": json!({
                    "request_kind": "memory",
                    "agent_name": "/root",
                    "subagent_kind": "memory_consolidation"
                }).to_string()
            }
        }))
        .unwrap();
        let built_m = build_codex_responses_request(&acc, None, None, None, &mem_raw).unwrap();
        let doc_m: Value = serde_json::from_slice(&built_m.body).unwrap();
        let tm_m: Value = serde_json::from_str(
            doc_m["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm_m["sandbox_mode"], "read-only");
        assert_eq!(tm_m["thread_source"], "memory_consolidation");
        assert_eq!(tm_m["turn_trigger"], "memory_consolidation");
        assert!(tm_m.get("agent_name").is_none());
        assert!(tm_m.get("subagent_kind").is_none());
    }

    #[test]
    fn strips_ws_pseudo_headers_without_promoting_to_http_headers() {
        let mut acc = StoredAccount {
            access_token: "at".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();

        let raw = serde_json::to_vec(&json!({
            "model": "gpt-6-sol",
            "input": "hi",
            "client_metadata": {
                "ws_request_header_traceparent": "00-1111-2222-01",
                "ws_request_header_tracestate": "vendor=1",
                "ws_request_header_x_openai_internal_codex_responses_lite": "true",
                "ws_request_header_x_openai_memgen_request": "true",
                "ws_request_header_custom": "legacy",
                "x-codex-ws-stream-request-start-ms": "1777777777000",
                "x-openai-memgen-request": "false"
            }
        }))
        .unwrap();

        let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
        let doc: Value = serde_json::from_slice(&built.body).unwrap();
        let cm = doc["client_metadata"].as_object().unwrap();

        assert!(!cm.keys().any(|k| k.starts_with("ws_request_header_")));
        assert!(!cm.contains_key("x-codex-ws-stream-request-start-ms"));
        assert!(!cm.contains_key("x-openai-memgen-request"));
        assert!(!built.headers.iter().any(|(k, _)| {
            matches!(
                k.as_str(),
                "traceparent"
                    | "tracestate"
                    | "x-openai-internal-codex-responses-lite"
                    | "x-openai-memgen-request"
            )
        }));
    }
}
