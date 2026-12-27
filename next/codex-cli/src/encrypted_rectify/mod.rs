//! Encrypted-content rectification and same-account retry orchestrator for
//! HTTP `POST /backend-api/codex/responses` requests (design §§3–6, 8–10).

mod detect;
mod json_splice;
mod memory;
mod strip;

#[cfg(test)]
mod tests;

use std::time::Instant;

use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderMap, StatusCode, Version};

use detect::{detect_encrypted_content_error, DetectedEncryptedError};
use json_splice::{
    decode_json_string_bytes, extend_unique_digests, rebuild_object_members, SpanAction,
};
pub(crate) use memory::RectifyMemory;
use strip::{strip_encrypted_content, StripOutcome, StripScope};

use crate::http_client::{decode_body_bounded, CodexHttpPool, HttpRequestSpec, TurnClientLease};
use crate::json_scan::{scan_json_object_members, skip_json_ws};
use crate::scope::to_ascii_json_string;

const RECTIFY_ENCRYPTED_HEADER: &str = "x-sub2api-codex-rectify-encrypted";
const RECTIFY_ENABLED_VALUE: &str = "1";

const MAX_RECTIFY_RETRIES: usize = 2;
const MAX_ERROR_RAW_BYTES: usize = 256 * 1024;
const MAX_ERROR_DECODED_BYTES: usize = 512 * 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum RectifyStage {
    Remembered,
    Targeted,
    Full,
}

impl RectifyStage {
    const fn as_str(self) -> &'static str {
        match self {
            Self::Remembered => "remembered",
            Self::Targeted => "targeted",
            Self::Full => "full",
        }
    }
}

/// Returns `true` iff `headers` carries `x-sub2api-codex-rectify-encrypted: 1`
/// (and no conflicting non-`1` duplicate).
pub(crate) fn is_rectify_enabled(headers: &[(String, String)]) -> bool {
    let mut found = false;
    for (name, value) in headers {
        if name.trim().eq_ignore_ascii_case(RECTIFY_ENCRYPTED_HEADER) {
            if value.trim() != RECTIFY_ENABLED_VALUE {
                return false;
            }
            found = true;
        }
    }
    found
}

fn has_request_content_encoding(headers: &[(String, String)]) -> bool {
    headers
        .iter()
        .any(|(name, _)| name.trim().eq_ignore_ascii_case("content-encoding"))
}

fn log_rectify(account_id: i64, stage: RectifyStage, stripped_count: usize) {
    eprintln!(
        "sub2api-codex-cli: encrypted rectify: account_id={account_id} stage={} stripped={stripped_count}",
        stage.as_str()
    );
}

struct Captured400 {
    status: StatusCode,
    version: Version,
    headers: HeaderMap,
    raw_bytes: Bytes,
}

impl Captured400 {
    fn into_reqwest_response(self) -> reqwest::Response {
        build_reqwest_response(
            self.status,
            self.version,
            self.headers,
            reqwest::Body::from(self.raw_bytes),
        )
    }
}

fn build_reqwest_response(
    status: StatusCode,
    version: Version,
    headers: HeaderMap,
    body: reqwest::Body,
) -> reqwest::Response {
    let mut http_resp = http::Response::new(body);
    *http_resp.status_mut() = status;
    *http_resp.version_mut() = version;
    *http_resp.headers_mut() = headers;
    reqwest::Response::from(http_resp)
}

enum BadRequestInspection {
    PassThrough(reqwest::Response),
    Rectifiable {
        captured: Captured400,
        detected: DetectedEncryptedError,
    },
}

pub(crate) struct RectifyOutcome {
    pub response: reqwest::Response,
    pub turn_lease: Option<TurnClientLease>,
    pub prior_set_cookies: Vec<String>,
    pub retry_count: u32,
    pub rectified_enc_hashes: Vec<String>,
    pub attempt_started_at: Instant,
}

struct RectifyProgress {
    prior_set_cookies: Vec<String>,
    retry_count: u32,
    rectified_enc_hashes: Vec<String>,
    attempt_started_at: Instant,
}

impl RectifyProgress {
    fn new() -> Self {
        Self {
            prior_set_cookies: Vec::new(),
            retry_count: 0,
            rectified_enc_hashes: Vec::new(),
            attempt_started_at: Instant::now(),
        }
    }

    fn into_outcome(
        self,
        response: reqwest::Response,
        turn_lease: Option<TurnClientLease>,
    ) -> RectifyOutcome {
        RectifyOutcome {
            response,
            turn_lease,
            prior_set_cookies: self.prior_set_cookies,
            retry_count: self.retry_count,
            rectified_enc_hashes: self.rectified_enc_hashes,
            attempt_started_at: self.attempt_started_at,
        }
    }
}

fn collect_set_cookie_strings(headers: &HeaderMap) -> Vec<String> {
    let mut out = Vec::new();
    for val in headers.get_all(header::SET_COOKIE) {
        if let Ok(s) = val.to_str() {
            let trimmed = s.trim();
            if !trimmed.is_empty() && !out.iter().any(|existing| existing == trimmed) {
                out.push(trimmed.to_string());
            }
        }
    }
    out
}

fn parse_set_cookie_pair(raw: &str) -> Option<(String, String)> {
    let mut segments = raw.split(';');
    let (raw_name, raw_val) = segments.next()?.split_once('=')?;
    let name = raw_name.trim();
    if name.is_empty() {
        return None;
    }
    let expired = segments.any(|attr| {
        attr.split_once('=')
            .filter(|(k, _)| k.trim().eq_ignore_ascii_case("max-age"))
            .and_then(|(_, v)| v.trim().parse::<i64>().ok())
            .is_some_and(|secs| secs <= 0)
    });
    let val = if expired { "" } else { raw_val.trim() };
    Some((name.to_string(), val.to_string()))
}

fn upsert_cookie_pair(cookies: &mut Vec<(String, String)>, name: &str, value: &str) {
    let name = name.trim();
    if name.is_empty() {
        return;
    }
    let value = value.trim();
    if let Some(slot) = cookies.iter_mut().find(|(k, _)| k == name) {
        slot.1 = value.to_string();
    } else {
        cookies.push((name.to_string(), value.to_string()));
    }
}

fn collect_existing_cookie_pairs(
    spec_headers: &[(String, String)],
) -> (Vec<(String, String)>, Vec<usize>) {
    let mut cookies = Vec::new();
    let mut indices = Vec::new();
    for (idx, (h_name, h_val)) in spec_headers.iter().enumerate() {
        if !h_name.trim().eq_ignore_ascii_case("cookie") {
            continue;
        }
        indices.push(idx);
        for (ck, cv) in h_val.split(';').filter_map(|p| p.split_once('=')) {
            upsert_cookie_pair(&mut cookies, ck, cv);
        }
    }
    (cookies, indices)
}

fn merge_set_cookies_into_spec_headers(
    spec_headers: &mut Vec<(String, String)>,
    resp_headers: &HeaderMap,
) {
    let updates: Vec<(String, String)> = resp_headers
        .get_all(header::SET_COOKIE)
        .iter()
        .filter_map(|hv| hv.to_str().ok())
        .filter_map(parse_set_cookie_pair)
        .collect();
    if updates.is_empty() {
        return;
    }

    let (mut cookies, cookie_header_indices) = collect_existing_cookie_pairs(spec_headers);
    for (up_name, up_val) in updates {
        if up_val.is_empty() {
            cookies.retain(|(k, _)| k != &up_name);
        } else {
            upsert_cookie_pair(&mut cookies, &up_name, &up_val);
        }
    }

    if cookies.is_empty() {
        for &idx in cookie_header_indices.iter().rev() {
            spec_headers.remove(idx);
        }
        return;
    }

    let joined = cookies
        .iter()
        .map(|(k, v)| format!("{k}={v}"))
        .collect::<Vec<_>>()
        .join("; ");
    let Some(&first_idx) = cookie_header_indices.first() else {
        spec_headers.push(("cookie".to_string(), joined));
        return;
    };
    spec_headers[first_idx].1 = joined;
    for &dup_idx in cookie_header_indices[1..].iter().rev() {
        spec_headers.remove(dup_idx);
    }
}

/// Removes `"predecessor_response_ids"` from `client_metadata["x-codex-turn-metadata"]`
/// when encrypted items have been stripped from `input`, preserving `"sampling_request_id"`
/// and leaving all other top-level bytes untouched.
fn strip_turn_metadata_predecessor_response_ids(body: Vec<u8>) -> Vec<u8> {
    let top_start = skip_json_ws(&body, 0);
    let Some((top_end, top_members)) = scan_json_object_members(&body, top_start) else {
        return body;
    };
    if skip_json_ws(&body, top_end) != body.len() {
        return body;
    }
    let Some(cm_member) = top_members
        .iter()
        .rev()
        .find(|m| m.key == "client_metadata")
    else {
        return body;
    };
    let (cm_s, cm_e) = cm_member.val_span;
    if body.get(cm_s) != Some(&b'{') {
        return body;
    }
    let Some((cm_end, cm_members)) = scan_json_object_members(&body, cm_s) else {
        return body;
    };
    if cm_end != cm_e {
        return body;
    }
    let Some(tm_member) = cm_members
        .iter()
        .rev()
        .find(|m| m.key == "x-codex-turn-metadata")
    else {
        return body;
    };
    let Some(tm_cow) = decode_json_string_bytes(&body, tm_member.val_span) else {
        return body;
    };
    let tm_bytes = tm_cow.as_bytes();
    let tm_start = skip_json_ws(tm_bytes, 0);
    let Some((tm_end, tm_members)) = scan_json_object_members(tm_bytes, tm_start) else {
        return body;
    };
    if skip_json_ws(tm_bytes, tm_end) != tm_bytes.len()
        || !tm_members
            .iter()
            .any(|m| m.key == "predecessor_response_ids")
    {
        return body;
    }

    let actions: Vec<SpanAction> = tm_members
        .iter()
        .map(|m| {
            if m.key == "predecessor_response_ids" {
                SpanAction::Delete
            } else {
                SpanAction::Keep
            }
        })
        .collect();
    let rebuilt_tm_obj =
        rebuild_object_members(tm_bytes, tm_start, tm_end, &tm_members, &actions, &[]);
    let Ok(rebuilt_tm_str) = std::str::from_utf8(&rebuilt_tm_obj) else {
        return body;
    };
    let ascii_tm_str = to_ascii_json_string(rebuilt_tm_str);
    let Ok(encoded_tm_val) = serde_json::to_vec(&ascii_tm_str) else {
        return body;
    };

    let (vs, ve) = tm_member.val_span;
    let mut out = Vec::with_capacity(body.len() - (ve - vs) + encoded_tm_val.len());
    out.extend_from_slice(&body[..vs]);
    out.extend_from_slice(&encoded_tm_val);
    out.extend_from_slice(&body[ve..]);
    out
}

/// Per-request inputs for [`execute`].
pub(crate) struct RectifyRequest<'a> {
    pub spec: &'a HttpRequestSpec,
    pub body: Bytes,
    pub enabled: bool,
    pub account_id: i64,
    pub tls_profile: Option<&'a str>,
    pub obs_proxy_fp: Option<&'a str>,
}

/// Executes an outbound HTTP request through `pool`, transparently pre-stripping
/// remembered bad ciphertexts and retrying up to `MAX_RECTIFY_RETRIES` times on
/// encrypted-content verification 400s when `req.enabled` is true.
pub(crate) async fn execute(
    pool: &CodexHttpPool,
    memory: &RectifyMemory,
    req: RectifyRequest<'_>,
) -> Result<RectifyOutcome, String> {
    let RectifyRequest {
        spec,
        body,
        enabled,
        account_id,
        tls_profile,
        obs_proxy_fp,
    } = req;
    let mut progress = RectifyProgress::new();
    if !enabled || has_request_content_encoding(&spec.headers) {
        progress.attempt_started_at = Instant::now();
        let (response, turn_lease) = pool
            .execute_with_lease_and_context(spec, body, tls_profile, obs_proxy_fp)
            .await?;
        return Ok(progress.into_outcome(response, turn_lease));
    }

    let mut current_body = match pre_strip_remembered(memory, account_id, body) {
        PreStripAction::Proceed {
            body: b,
            stripped_digests,
        } => {
            extend_unique_digests(&mut progress.rectified_enc_hashes, stripped_digests);
            b
        }
        PreStripAction::InvalidJson(b) => {
            progress.attempt_started_at = Instant::now();
            let (response, turn_lease) = pool
                .execute_with_lease_and_context(spec, b, tls_profile, obs_proxy_fp)
                .await?;
            return Ok(progress.into_outcome(response, turn_lease));
        }
    };

    progress.attempt_started_at = Instant::now();
    let (initial_resp, initial_lease) = pool
        .execute_with_lease_and_context(spec, current_body.clone(), tls_profile, obs_proxy_fp)
        .await?;
    if initial_resp.status() != StatusCode::BAD_REQUEST {
        return Ok(progress.into_outcome(initial_resp, initial_lease));
    }
    drop(initial_lease);

    let (mut last_400, mut last_detected) = match inspect_bad_request_response(initial_resp).await {
        BadRequestInspection::PassThrough(resp) => {
            return Ok(progress.into_outcome(resp, None));
        }
        BadRequestInspection::Rectifiable { captured, detected } => (captured, detected),
    };

    let mut tried_full = false;
    let mut collected_digests: Vec<String> = Vec::new();
    let mut retry_spec = spec.clone();

    for retry_idx in 0..MAX_RECTIFY_RETRIES {
        if tried_full {
            break;
        }
        let target_id = (retry_idx == 0)
            .then_some(last_detected.item_id.as_deref())
            .flatten();
        let Some((stage, next_body_vec, stripped_items, digests)) =
            plan_retry_strip(&current_body, target_id)
        else {
            return Ok(progress.into_outcome(last_400.into_reqwest_response(), None));
        };

        if stage == RectifyStage::Full {
            tried_full = true;
        }
        merge_set_cookies_into_spec_headers(&mut retry_spec.headers, &last_400.headers);
        let cookies_from_400 = collect_set_cookie_strings(&last_400.headers);

        extend_unique_digests(&mut collected_digests, digests.iter().cloned());
        extend_unique_digests(&mut progress.rectified_enc_hashes, digests);
        log_rectify(account_id, stage, stripped_items);
        let cleaned_body_vec = strip_turn_metadata_predecessor_response_ids(next_body_vec);
        current_body = Bytes::from(cleaned_body_vec);

        progress.retry_count += 1;
        progress.attempt_started_at = Instant::now();
        let Ok((resp, retry_lease)) = pool
            .execute_with_lease_and_context(
                &retry_spec,
                current_body.clone(),
                tls_profile,
                obs_proxy_fp,
            )
            .await
        else {
            return Ok(progress.into_outcome(last_400.into_reqwest_response(), None));
        };

        for c in cookies_from_400 {
            if !progress.prior_set_cookies.contains(&c) {
                progress.prior_set_cookies.push(c);
            }
        }

        if resp.status().is_success() {
            memory.record_digests(account_id, &collected_digests);
            return Ok(progress.into_outcome(resp, retry_lease));
        }
        drop(retry_lease);

        let no_more_retries = retry_idx + 1 >= MAX_RECTIFY_RETRIES || tried_full;
        if no_more_retries || resp.status() != StatusCode::BAD_REQUEST {
            return Ok(progress.into_outcome(resp, None));
        }

        match inspect_bad_request_response(resp).await {
            BadRequestInspection::PassThrough(pass) => {
                return Ok(progress.into_outcome(pass, None));
            }
            BadRequestInspection::Rectifiable { captured, detected } => {
                last_400 = captured;
                last_detected = detected;
            }
        }
    }

    Ok(progress.into_outcome(last_400.into_reqwest_response(), None))
}

enum PreStripAction {
    Proceed {
        body: Bytes,
        stripped_digests: Vec<String>,
    },
    InvalidJson(Bytes),
}

fn pre_strip_remembered(memory: &RectifyMemory, account_id: i64, body: Bytes) -> PreStripAction {
    let Some(remembered) = memory.get_digests(account_id) else {
        return PreStripAction::Proceed {
            body,
            stripped_digests: Vec::new(),
        };
    };
    match strip_encrypted_content(&body, StripScope::Remembered(&remembered)) {
        StripOutcome::InvalidJson => PreStripAction::InvalidJson(body),
        StripOutcome::Unchanged | StripOutcome::InputBecameEmpty => PreStripAction::Proceed {
            body,
            stripped_digests: Vec::new(),
        },
        StripOutcome::Stripped {
            body: stripped,
            stripped_items,
            digests,
        } => {
            log_rectify(account_id, RectifyStage::Remembered, stripped_items);
            let cleaned = strip_turn_metadata_predecessor_response_ids(stripped);
            PreStripAction::Proceed {
                body: Bytes::from(cleaned),
                stripped_digests: digests,
            }
        }
    }
}

fn plan_retry_strip(
    current_body: &[u8],
    target_id: Option<&str>,
) -> Option<(RectifyStage, Vec<u8>, usize, Vec<String>)> {
    if let Some(id) = target_id {
        match strip_encrypted_content(current_body, StripScope::Targeted(id)) {
            StripOutcome::InvalidJson | StripOutcome::InputBecameEmpty => return None,
            StripOutcome::Stripped {
                body,
                stripped_items,
                digests,
            } => return Some((RectifyStage::Targeted, body, stripped_items, digests)),
            StripOutcome::Unchanged => {}
        }
    }
    match strip_encrypted_content(current_body, StripScope::Full) {
        StripOutcome::Stripped {
            body,
            stripped_items,
            digests,
        } => Some((RectifyStage::Full, body, stripped_items, digests)),
        StripOutcome::InvalidJson | StripOutcome::Unchanged | StripOutcome::InputBecameEmpty => {
            None
        }
    }
}

fn passthrough_prefixed_stream<S>(
    status: StatusCode,
    version: Version,
    headers: HeaderMap,
    chunks: Vec<Bytes>,
    tail: S,
) -> BadRequestInspection
where
    S: futures_util::Stream<Item = reqwest::Result<Bytes>> + Send + 'static,
{
    let prefix = futures_util::stream::iter(chunks.into_iter().map(Ok));
    BadRequestInspection::PassThrough(build_reqwest_response(
        status,
        version,
        headers,
        reqwest::Body::wrap_stream(prefix.chain(tail)),
    ))
}

async fn inspect_bad_request_response(resp: reqwest::Response) -> BadRequestInspection {
    let status = resp.status();
    let version = resp.version();
    let headers = resp.headers().clone();
    let mut stream = Box::pin(resp.bytes_stream());

    let mut chunks: Vec<Bytes> = Vec::new();
    let mut total_raw = 0usize;

    while let Some(next) = stream.next().await {
        let chunk = match next {
            Ok(c) => c,
            Err(err) => {
                // Yield once before surfacing the stream error so hyper flushes the
                // response headers and already-read prefix bytes instead of aborting
                // an unflushed write buffer.
                let tail_err = futures_util::stream::once(async move {
                    tokio::task::yield_now().await;
                    Err(err)
                });
                return passthrough_prefixed_stream(status, version, headers, chunks, tail_err);
            }
        };
        if chunk.is_empty() {
            continue;
        }
        total_raw = total_raw.saturating_add(chunk.len());
        chunks.push(chunk);
        if total_raw > MAX_ERROR_RAW_BYTES {
            return passthrough_prefixed_stream(status, version, headers, chunks, stream);
        }
    }

    let captured = Captured400 {
        status,
        version,
        headers,
        raw_bytes: flatten_chunks(chunks, total_raw),
    };
    let Some(decoded) = decode_body_bounded(
        &captured.headers,
        &captured.raw_bytes,
        MAX_ERROR_DECODED_BYTES,
    ) else {
        return BadRequestInspection::PassThrough(captured.into_reqwest_response());
    };

    match detect_encrypted_content_error(captured.status.as_u16(), &decoded) {
        Some(detected) => {
            drop(decoded);
            BadRequestInspection::Rectifiable { captured, detected }
        }
        None => {
            drop(decoded);
            BadRequestInspection::PassThrough(captured.into_reqwest_response())
        }
    }
}

fn flatten_chunks(mut chunks: Vec<Bytes>, total_len: usize) -> Bytes {
    match chunks.len() {
        0 => Bytes::new(),
        1 => chunks.pop().unwrap_or_default(),
        _ => {
            let mut buf = Vec::with_capacity(total_len);
            for chunk in chunks {
                buf.extend_from_slice(&chunk);
            }
            Bytes::from(buf)
        }
    }
}
