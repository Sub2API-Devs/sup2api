//! Per-account deterministic salted UUIDv7 / UUIDv5 / UUIDv4 identity derivation.

use ring::digest::{digest, SHA1_FOR_LEGACY_USE_ONLY, SHA256};
use serde_json::Value;

use super::turn_metadata::normalize_subagent_header;
use super::{
    extract_uuidv7_ts_ms, format_uuid_bytes, put_uuidv7_ts_ms, unix_now_ms, TurnIdentity,
    BODY_HASH_SAMPLE_BYTES, FALLBACK_EPOCH_2026_MS, FALLBACK_SPAN_MS, MAX_FUTURE_UUIDV7_SKEW_MS,
    MIN_PLAUSIBLE_UUIDV7_MS, UUID_NAMESPACE_OID,
};
use crate::scope::{hex_encode, parse_rfc4122_uuid_bytes, split_prefixed_session_key};
use crate::standalone::env_info::default_sandbox;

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

pub(super) fn salted_uuid_v4(salt: &str, domain: &str, raw: &str) -> String {
    let trimmed = raw.trim();
    let canon = if parse_rfc4122_uuid_bytes(trimmed).is_some() {
        trimmed.to_ascii_lowercase()
    } else {
        trimmed.to_string()
    };
    hashed_uuid(&format!("{salt}:0:{domain}:{canon}"), 0x40)
}

pub(super) fn salted_uuid_v5(salt: &str, raw: &str) -> String {
    hashed_uuid(
        &format!("{salt}:0:uuid5:{}", raw.trim().to_ascii_lowercase()),
        0x50,
    )
}

pub(super) fn is_plausible_timestamp_ms(ts_ms: i64, now_ms: i64) -> bool {
    ts_ms >= MIN_PLAUSIBLE_UUIDV7_MS
        && (now_ms < MIN_PLAUSIBLE_UUIDV7_MS || ts_ms <= now_ms + MAX_FUTURE_UUIDV7_SKEW_MS)
}

pub(super) fn salted_entity_uuid_v7(
    salt: &str,
    raw: &str,
    explicit_ts_ms: i64,
    now_ms: i64,
) -> String {
    let trimmed = raw.trim();
    let mut ts_ms = 0i64;
    let canon = if let Some((parsed, ver)) = parse_rfc4122_uuid_bytes(trimmed) {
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

pub(super) fn valid_turn_start_ms(v: &Value, now_ms: i64) -> Option<i64> {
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

struct ClientIdentityHints {
    client_sess: Option<String>,
    client_thr: Option<String>,
    client_turn: Option<String>,
    client_win: Option<String>,
    client_ctx_win: Option<String>,
    raw_parent_thread: Option<String>,
    raw_parent_turn: Option<String>,
    raw_root_turn: Option<String>,
    subagent: Option<String>,
    is_memory_kind: bool,
    client_pck: Option<String>,
    tm_window_number: Option<u64>,
    ref_start_ms: i64,
}

fn extract_client_identity_hints(
    parsed: Option<&Value>,
    conv_hint: Option<&str>,
    now_ms: i64,
) -> ClientIdentityHints {
    let cm = parsed.and_then(|v| v.get("client_metadata"));
    let tm = cm
        .and_then(|c| c.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .and_then(|s| serde_json::from_str::<Value>(s).ok());
    let cm_str = |k: &str| cm.and_then(|c| c.get(k)).and_then(Value::as_str);
    let tm_str = |k: &str| tm.as_ref().and_then(|t| t.get(k)).and_then(Value::as_str);
    let pick = |a: &str, b: &str| first_non_empty(&[cm_str(a), tm_str(b)]).map(ToString::to_string);

    ClientIdentityHints {
        client_sess: pick("session_id", "session_id"),
        client_thr: pick("thread_id", "thread_id"),
        client_turn: pick("turn_id", "turn_id"),
        client_win: pick("x-codex-window-id", "window_id"),
        client_ctx_win: tm_str("context_window_id")
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string),
        raw_parent_thread: pick("x-codex-parent-thread-id", "parent_thread_id"),
        raw_parent_turn: pick("parent_turn_id", "parent_turn_id"),
        raw_root_turn: pick("root_turn_id", "root_turn_id"),
        subagent: cm_str("x-openai-subagent").and_then(normalize_subagent_header),
        is_memory_kind: tm_str("request_kind")
            .is_some_and(|rk| rk.trim().eq_ignore_ascii_case("memory")),
        client_pck: first_non_empty(&[
            parsed
                .and_then(|v| v.get("prompt_cache_key"))
                .and_then(Value::as_str),
            conv_hint,
        ])
        .map(ToString::to_string),
        tm_window_number: tm
            .as_ref()
            .and_then(|t| t.get("window_number"))
            .and_then(Value::as_u64),
        ref_start_ms: tm
            .as_ref()
            .and_then(|t| t.get("turn_started_at_unix_ms"))
            .and_then(|v| valid_turn_start_ms(v, now_ms))
            .unwrap_or(now_ms),
    }
}

#[allow(clippy::too_many_arguments)]
fn resolve_session_prefix_and_cache_key(
    salt: &str,
    now_ms: i64,
    session_id: &str,
    hints: &ClientIdentityHints,
    sess_prefixed: Option<(&str, &str)>,
    salted_parent_thread: Option<&str>,
) -> (String, String, String) {
    let mut eff_session_prefix = sess_prefixed
        .map(|(pfx, _)| pfx.to_string())
        .unwrap_or_default();
    let mut prompt_cache_key = session_id.to_string();
    let mut header_session_id = session_id.to_string();
    if let Some((sess_pfx, _)) = sess_prefixed {
        header_session_id = format!("{sess_pfx}:{session_id}");
        if hints.client_pck.is_none() {
            prompt_cache_key = header_session_id.clone();
        }
    }
    if let Some(pck) = hints.client_pck.as_deref() {
        if let Some((pfx, _)) = split_prefixed_session_key(pck) {
            eff_session_prefix = pfx.to_string();
            prompt_cache_key = salt_session_or_prefixed_id(salt, pck, 0, now_ms);
            if hints.subagent.is_none() && sess_prefixed.is_none() {
                header_session_id = prompt_cache_key.clone();
            }
        } else if hints.client_sess.as_deref().is_some_and(|cs| pck != cs) {
            prompt_cache_key = salt_session_or_prefixed_id(salt, pck, 0, now_ms);
        }
    } else if sess_prefixed.is_none()
        && (hints.is_memory_kind || hints.subagent.as_deref() == Some("memory_consolidation"))
    {
        eff_session_prefix = "memory_consolidation".to_string();
        let base_uuid = salted_parent_thread.unwrap_or(session_id);
        prompt_cache_key = format!("memory_consolidation:{base_uuid}");
    }
    (eff_session_prefix, header_session_id, prompt_cache_key)
}

fn derive_thread_and_session_ids<'a>(
    salt: &str,
    now_ms: i64,
    turn_seed: &str,
    stateless_thr_ts: i64,
    hints: &'a ClientIdentityHints,
    salted_parent_thread: Option<&str>,
) -> (Option<(&'a str, &'a str)>, String, String) {
    let (conv_fallback, conv_explicit_ts) = match hints.client_pck.as_deref() {
        Some(pck) => (format!("pck:{pck}"), 0),
        None => (format!("body:{turn_seed}"), stateless_thr_ts),
    };
    let sess_prefixed = hints
        .client_sess
        .as_deref()
        .and_then(split_prefixed_session_key);

    let thread_id = if let Some(ct) = hints.client_thr.as_deref() {
        salted_entity_uuid_v7(salt, ct, 0, now_ms)
    } else if let Some(cs) = hints
        .client_sess
        .as_deref()
        .filter(|_| sess_prefixed.is_none())
    {
        salted_entity_uuid_v7(salt, cs, 0, now_ms)
    } else {
        salted_entity_uuid_v7(salt, &conv_fallback, conv_explicit_ts, now_ms)
    };

    let session_id = if let Some((_, rhs)) = sess_prefixed {
        salted_entity_uuid_v7(salt, rhs, 0, now_ms)
    } else if let Some(cs) = hints.client_sess.as_deref() {
        salted_entity_uuid_v7(salt, cs, 0, now_ms)
    } else if let Some(pt) = salted_parent_thread {
        pt.to_string()
    } else {
        thread_id.clone()
    };

    (sess_prefixed, thread_id, session_id)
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
    let hints = extract_client_identity_hints(parsed.as_ref(), conv_hint, now_ms);

    let salted_parent_thread = hints
        .raw_parent_thread
        .as_deref()
        .map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));
    let salted_parent_turn = hints
        .raw_parent_turn
        .as_deref()
        .map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));
    let mut salted_root_turn = hints
        .raw_root_turn
        .as_deref()
        .map(|p| salted_entity_uuid_v7(&salt, p, 0, now_ms));

    let (stateless_thr_ts, stateless_ctx_ts, stateless_turn_ts) =
        if hints.ref_start_ms >= MIN_PLAUSIBLE_UUIDV7_MS {
            (
                hints.ref_start_ms - 9,
                hints.ref_start_ms - 4,
                hints.ref_start_ms - 1,
            )
        } else {
            (0, 0, 0)
        };

    let (sess_prefixed, thread_id, session_id) = derive_thread_and_session_ids(
        &salt,
        now_ms,
        &turn_seed,
        stateless_thr_ts,
        &hints,
        salted_parent_thread.as_deref(),
    );

    let turn_id = match hints.client_turn.as_deref() {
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
        && hints.subagent.is_none()
        && !hints.is_memory_kind
    {
        salted_root_turn = Some(turn_id.clone());
    }

    let window_number = hints
        .client_win
        .as_deref()
        .and_then(parse_client_window_suffix)
        .or(hints.tm_window_number)
        .unwrap_or(0);
    let window_id = format!("{thread_id}:{window_number}");
    let context_window_id = match hints.client_ctx_win.as_deref() {
        Some(cw) => salted_entity_uuid_v7(&salt, cw, 0, now_ms),
        None => {
            let stateless = hints.client_thr.is_none()
                && hints.client_sess.is_none()
                && hints.client_pck.is_none();
            let ctx_ts = if stateless { stateless_ctx_ts } else { 0 };
            salted_entity_uuid_v7(&salt, &format!("ctxwin:{window_id}"), ctx_ts, now_ms)
        }
    };

    let (eff_session_prefix, header_session_id, prompt_cache_key) =
        resolve_session_prefix_and_cache_key(
            &salt,
            now_ms,
            &session_id,
            &hints,
            sess_prefixed,
            salted_parent_thread.as_deref(),
        );
    let has_plain_sess = sess_prefixed.is_none();
    let raw_client_thread_id = hints
        .client_thr
        .or_else(|| hints.client_sess.filter(|_| has_plain_sess))
        .unwrap_or_default();

    TurnIdentity {
        salt,
        now_ms,
        raw_client_thread_id,
        session_prefix: eff_session_prefix,
        sandbox: default_sandbox(),
        explicit_sandbox: None,
        installation_id: base_inst_id,
        session_id,
        header_session_id,
        thread_id,
        turn_id,
        salted_parent_thread,
        salted_parent_turn,
        salted_root_turn,
        subagent: hints.subagent,
        window_number,
        window_id,
        context_window_id,
        prompt_cache_key,
    }
}
