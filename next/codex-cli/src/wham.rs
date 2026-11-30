use std::cmp::Ordering;
use std::collections::BTreeMap;
use std::time::{SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use http::StatusCode;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::auth::{
    generate_uuid_v4, is_uuid_like, AuthSession, StoredAccount, DEFAULT_CHATGPT_BASE,
};
use crate::http_client::{read_decoded_body, HttpRequestSpec};

pub const WHAM_USAGE_PATH: &str = "/backend-api/wham/usage";
pub const WHAM_RESET_CREDITS_PATH: &str = "/backend-api/wham/rate-limit-reset-credits";
pub const WHAM_RESET_CONSUME_PATH: &str = "/backend-api/wham/rate-limit-reset-credits/consume";

pub const OUTCOME_RESET: &str = "reset";
pub const OUTCOME_ALREADY_REDEEMED: &str = "already_redeemed";
pub const OUTCOME_NOTHING_TO_RESET: &str = "nothing_to_reset";
pub const OUTCOME_NO_CREDIT: &str = "no_credit";

const MAX_WINDOW_MINUTES: i64 = 366 * 24 * 60;
const MAX_RESET_UNIX: i64 = 253_402_300_799; // 9999-12-31T23:59:59Z

/// Normalizes `--base-url` into the ChatGPT root URL (stripping trailing `/backend-api/codex`,
/// `/backend-api`, or `/v1` when present) so `/backend-api/wham/*` paths join cleanly.
pub fn normalize_chatgpt_root(base_url: Option<&str>) -> String {
    let raw = base_url
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_CHATGPT_BASE)
        .trim_end_matches('/');
    if let Some(root) = raw.strip_suffix("/backend-api/codex/responses") {
        return root.to_string();
    }
    if let Some(root) = raw.strip_suffix("/backend-api/codex") {
        return root.to_string();
    }
    if let Some(root) = raw.strip_suffix("/backend-api") {
        return root.to_string();
    }
    if let Some(root) = raw.strip_suffix("/v1") {
        return root.to_string();
    }
    raw.to_string()
}

/// Builds the official ChatGPT backend JSON headers (`codex-rs/backend-client/src/client.rs`
/// and `plugins/codex/internal/codex/resetcredits.go`).
pub fn build_wham_headers(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    has_json_body: bool,
) -> Vec<(String, String)> {
    let originator = acc.effective_originator(cli_originator);
    let user_agent = acc.effective_user_agent(cli_user_agent, &originator);
    let mut headers = vec![
        (
            "authorization".to_string(),
            format!("Bearer {}", acc.access_token),
        ),
        ("originator".to_string(), originator),
        ("user-agent".to_string(), user_agent),
        ("accept".to_string(), "application/json".to_string()),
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
    if has_json_body {
        headers.push(("content-type".to_string(), "application/json".to_string()));
    }
    headers
}

fn unix_now_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0)
}

fn redact_token(text: &str, token: &str) -> String {
    let trimmed = text.trim();
    let cleaned = if !token.is_empty() {
        trimmed.replace(token, "[redacted]")
    } else {
        trimmed.to_string()
    };
    if cleaned.chars().count() > 240 {
        let mut out: String = cleaned.chars().take(240).collect();
        out.push_str("...");
        out
    } else {
        cleaned
    }
}

/// Sends an authenticated HTTP request to a `/backend-api/wham/*` endpoint with:
/// - proactive & `401` OAuth token refresh via `AuthSession`,
/// - per-account HTTP/2 & Cloudflare Cookie isolation (`cookie_scope`),
/// - optional single transport-level retry (`retry_transport_once`, used with idempotent `redeem_request_id`).
async fn send_wham_request(
    session: &AuthSession,
    base_url: Option<&str>,
    method: &str,
    path: &str,
    body: Option<&[u8]>,
    retry_transport_once: bool,
) -> Result<(u16, Vec<u8>, StoredAccount), String> {
    let root = normalize_chatgpt_root(base_url);
    let url = format!("{root}{path}");
    let mut acc = session.valid_account(None).await?;

    let send_once = |a: StoredAccount| {
        let pool = session.pool().clone();
        let headers = build_wham_headers(
            &a,
            session.cli_originator(),
            session.cli_user_agent(),
            body.is_some(),
        );
        let spec = HttpRequestSpec {
            method: method.to_string(),
            url: url.clone(),
            headers,
            proxy: a.effective_proxy(session.cli_proxy()),
            allow_private: session.allow_private(),
            cookie_scope: Some(a.cookie_scope()),
            ..Default::default()
        };
        let payload = Bytes::copy_from_slice(body.unwrap_or_default());
        async move { pool.execute(&spec, payload).await }
    };

    let resp = match send_once(acc.clone()).await {
        Ok(r) => r,
        Err(_first_err) if retry_transport_once => send_once(acc.clone()).await?,
        Err(err) => return Err(err),
    };

    if resp.status() == StatusCode::UNAUTHORIZED && !acc.refresh_token.is_empty() {
        acc = session.valid_account(Some("unauthorized_recovery")).await?;
        let retry_resp = match send_once(acc.clone()).await {
            Ok(r) => r,
            Err(_first_err) if retry_transport_once => send_once(acc.clone()).await?,
            Err(err) => return Err(err),
        };
        let st = retry_resp.status().as_u16();
        let bytes = read_decoded_body(retry_resp).await?;
        return Ok((st, bytes, acc));
    }

    let st = resp.status().as_u16();
    let bytes = read_decoded_body(resp).await?;
    Ok((st, bytes, acc))
}

// ------------------------------------------------------------------ Window Key & Timestamp Helpers

/// Maps a window length in minutes to its canonical window key (`300` -> `"5h"`,
/// `10080` -> `"7d"`, exact days `<n>d`, exact hours `<n>h`, otherwise `<n>m`),
/// matching `CONTRACTS.md` §105 and `PLUGIN-CODEX.md` §13.
pub fn window_key_from_minutes(minutes: i64) -> Option<String> {
    if minutes <= 0 || minutes > MAX_WINDOW_MINUTES {
        return None;
    }
    if minutes == 300 {
        return Some("5h".to_string());
    }
    if minutes == 10_080 {
        return Some("7d".to_string());
    }
    if minutes % (24 * 60) == 0 {
        return Some(format!("{}d", minutes / (24 * 60)));
    }
    if minutes % 60 == 0 {
        return Some(format!("{}h", minutes / 60));
    }
    Some(format!("{minutes}m"))
}

fn resolve_reset_unix(
    now_unix: i64,
    reset_at: Option<f64>,
    reset_after_seconds: Option<f64>,
) -> Option<i64> {
    if let Some(ra) = reset_at {
        if ra.is_finite() && ra > 0.0 {
            let secs = if ra > 1e11 {
                (ra / 1000.0).round() as i64
            } else {
                ra.round() as i64
            };
            if secs > 0 && secs <= MAX_RESET_UNIX {
                return Some(secs);
            }
        }
    }
    if let Some(after) = reset_after_seconds {
        if after.is_finite() && after >= 0.0 {
            let secs = now_unix.saturating_add(after.round() as i64);
            if secs > 0 && secs <= MAX_RESET_UNIX {
                return Some(secs);
            }
        }
    }
    None
}

pub fn format_duration_until(now_unix: i64, target_unix: i64) -> String {
    let diff = target_unix - now_unix;
    if diff <= 0 {
        return "now".to_string();
    }
    let days = diff / 86_400;
    let hours = (diff % 86_400) / 3_600;
    let mins = (diff % 3_600) / 60;
    let secs = diff % 60;
    if days > 0 {
        format!("{days}d {hours}h")
    } else if hours > 0 {
        format!("{hours}h {mins}m")
    } else if mins > 0 {
        format!("{mins}m {secs}s")
    } else {
        format!("{secs}s")
    }
}

fn days_from_civil(year: i64, month: u32, day: u32) -> i64 {
    let y = year - if month <= 2 { 1 } else { 0 };
    let era = if y >= 0 { y } else { y - 399 } / 400;
    let yoe = (y - era * 400) as u64;
    let m = month as u64;
    let d = day as u64;
    let doy = (153 * (if m > 2 { m - 3 } else { m + 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + (doe as i64) - 719_468
}

fn is_leap_year(year: i64) -> bool {
    (year % 4 == 0 && year % 100 != 0) || (year % 400 == 0)
}

fn days_in_month(year: i64, month: u32) -> u32 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if is_leap_year(year) => 29,
        2 => 28,
        _ => 0,
    }
}

/// Parses an ISO-8601 / RFC 3339 timestamp (e.g. `"2026-11-10T08:30:00Z"`,
/// `"2026-11-10T08:30:00.123456+08:00"`) into Unix seconds without external crates.
pub fn parse_rfc3339_unix(s: &str) -> Option<i64> {
    let s = s.trim();
    if s.len() < 20 {
        return None;
    }
    let sep = s.as_bytes().get(10).copied()?;
    if sep != b'T' && sep != b't' && sep != b' ' {
        return None;
    }
    if s.as_bytes().get(4) != Some(&b'-') || s.as_bytes().get(7) != Some(&b'-') {
        return None;
    }
    let year: i64 = s.get(0..4)?.parse().ok()?;
    let month: u32 = s.get(5..7)?.parse().ok()?;
    let day: u32 = s.get(8..10)?.parse().ok()?;
    if !(1..=12).contains(&month) || day < 1 || day > days_in_month(year, month) {
        return None;
    }

    let time_part = s.get(11..)?;
    if time_part.len() < 9
        || time_part.as_bytes().get(2) != Some(&b':')
        || time_part.as_bytes().get(5) != Some(&b':')
    {
        return None;
    }
    let hour: u32 = time_part.get(0..2)?.parse().ok()?;
    let minute: u32 = time_part.get(3..5)?.parse().ok()?;
    let second: u32 = time_part.get(6..8)?.parse().ok()?;
    if hour > 23 || minute > 59 || second > 60 {
        return None;
    }

    let mut rest = time_part.get(8..)?;
    if let Some(after_dot) = rest.strip_prefix('.') {
        let frac_len = after_dot.bytes().take_while(|b| b.is_ascii_digit()).count();
        if frac_len == 0 {
            return None;
        }
        rest = after_dot.get(frac_len..)?;
    }

    let offset_secs: i64 = if rest.eq_ignore_ascii_case("Z") {
        0
    } else if rest.len() == 6
        && (rest.starts_with('+') || rest.starts_with('-'))
        && rest.as_bytes().get(3) == Some(&b':')
    {
        let sign = if rest.starts_with('-') { -1_i64 } else { 1_i64 };
        let off_h: i64 = rest.get(1..3)?.parse().ok()?;
        let off_m: i64 = rest.get(4..6)?.parse().ok()?;
        if off_h > 23 || off_m > 59 {
            return None;
        }
        sign * (off_h * 3_600 + off_m * 60)
    } else {
        return None;
    };

    let days = days_from_civil(year, month, day);
    let day_secs = (hour as i64) * 3_600 + (minute as i64) * 60 + (second.min(59) as i64);
    Some(days * 86_400 + day_secs - offset_secs)
}

// ------------------------------------------------------------------ Quota / Usage (`GET /backend-api/wham/usage`)

#[derive(Debug, Clone, Deserialize)]
struct RawUsageWindow {
    #[serde(default)]
    used_percent: Option<f64>,
    #[serde(default)]
    limit_window_seconds: Option<f64>,
    #[serde(default)]
    reset_after_seconds: Option<f64>,
    #[serde(default)]
    reset_at: Option<f64>,
}

#[derive(Debug, Clone, Deserialize)]
struct RawRateLimitDetails {
    #[serde(default = "default_true")]
    allowed: bool,
    #[serde(default)]
    limit_reached: bool,
    #[serde(default)]
    primary_window: Option<RawUsageWindow>,
    #[serde(default)]
    secondary_window: Option<RawUsageWindow>,
}

fn default_true() -> bool {
    true
}

#[derive(Debug, Clone, Deserialize)]
struct RawAdditionalRateLimit {
    #[serde(default)]
    limit_name: String,
    #[serde(default)]
    metered_feature: String,
    #[serde(default)]
    rate_limit: Option<RawRateLimitDetails>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CreditsDetails {
    #[serde(default)]
    pub has_credits: bool,
    #[serde(default)]
    pub unlimited: bool,
    #[serde(default)]
    pub balance: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub approx_local_messages: Option<[i64; 2]>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub approx_cloud_tasks: Option<[i64; 2]>,
}

#[derive(Debug, Clone, Deserialize)]
struct RawResetCreditsSummary {
    #[serde(default)]
    available_count: Option<i64>,
}

#[derive(Debug, Clone, Deserialize)]
struct RawUsagePayload {
    #[serde(default)]
    plan_type: String,
    #[serde(default)]
    rate_limit: Option<RawRateLimitDetails>,
    #[serde(default)]
    code_review_rate_limit: Option<RawRateLimitDetails>,
    #[serde(default)]
    additional_rate_limits: Option<Vec<RawAdditionalRateLimit>>,
    #[serde(default)]
    credits: Option<CreditsDetails>,
    #[serde(default)]
    rate_limit_reset_credits: Option<RawResetCreditsSummary>,
}

#[derive(Debug, Clone, Serialize)]
pub struct QuotaWindowView {
    pub key: String,
    pub slot: String,
    pub window_minutes: i64,
    pub used_percent: f64,
    pub remaining_percent: f64,
    pub used_up: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reset_at: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub resets_in: Option<String>,
}

#[derive(Debug, Clone, Serialize)]
pub struct AdditionalQuotaGroup {
    pub limit_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub metered_feature: String,
    pub allowed: bool,
    pub limit_reached: bool,
    pub windows: Vec<QuotaWindowView>,
}

#[derive(Debug, Clone, Serialize)]
pub struct QuotaSummary {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub email: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub account_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub installation_id: String,
    pub plan_type: String,
    pub allowed: bool,
    pub limit_reached: bool,
    pub windows: Vec<QuotaWindowView>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub code_review_windows: Vec<QuotaWindowView>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub additional_rate_limits: Vec<AdditionalQuotaGroup>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub credits: Option<CreditsDetails>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub available_reset_credits: Option<i64>,
}

fn push_or_max_window(out: &mut Vec<QuotaWindowView>, view: QuotaWindowView) {
    if let Some(existing) = out.iter_mut().find(|e| e.key == view.key) {
        if view.used_percent > existing.used_percent {
            *existing = view;
        }
    } else {
        out.push(view);
    }
}

fn convert_windows(details: &RawRateLimitDetails, now_unix: i64) -> Vec<QuotaWindowView> {
    let mut out: Vec<QuotaWindowView> = Vec::new();
    for (slot, raw_opt) in [
        ("primary", details.primary_window.as_ref()),
        ("secondary", details.secondary_window.as_ref()),
    ] {
        let Some(w) = raw_opt else { continue };
        let secs = w.limit_window_seconds.unwrap_or(0.0);
        if !secs.is_finite() || secs <= 0.0 {
            continue;
        }
        let minutes = (secs / 60.0).round() as i64;
        let Some(key) = window_key_from_minutes(minutes) else {
            continue;
        };
        let used = w
            .used_percent
            .filter(|v| v.is_finite())
            .unwrap_or(0.0)
            .max(0.0);
        let remaining = (100.0 - used).clamp(0.0, 100.0);
        let reset_at = resolve_reset_unix(now_unix, w.reset_at, w.reset_after_seconds);
        let resets_in = reset_at.map(|ts| format_duration_until(now_unix, ts));
        push_or_max_window(
            &mut out,
            QuotaWindowView {
                key,
                slot: slot.to_string(),
                window_minutes: minutes,
                used_percent: (used * 100.0).round() / 100.0,
                remaining_percent: (remaining * 100.0).round() / 100.0,
                used_up: used >= 100.0,
                reset_at,
                resets_in,
            },
        );
    }
    out
}

pub fn parse_wham_usage(
    body: &[u8],
    acc: Option<&StoredAccount>,
    now_unix: i64,
) -> Result<(QuotaSummary, Value), String> {
    let raw_val: Value =
        serde_json::from_slice(body).map_err(|e| format!("parse wham/usage JSON: {e}"))?;
    let parsed: RawUsagePayload = serde_json::from_value(raw_val.clone())
        .map_err(|e| format!("decode wham/usage payload: {e}"))?;

    let (allowed, limit_reached, windows) = match parsed.rate_limit.as_ref() {
        Some(rl) => (rl.allowed, rl.limit_reached, convert_windows(rl, now_unix)),
        None => (true, false, Vec::new()),
    };
    let code_review_windows = parsed
        .code_review_rate_limit
        .as_ref()
        .map(|rl| convert_windows(rl, now_unix))
        .unwrap_or_default();
    let additional_rate_limits = parsed
        .additional_rate_limits
        .unwrap_or_default()
        .into_iter()
        .map(|item| {
            let (a, lr, ws) = match item.rate_limit.as_ref() {
                Some(rl) => (rl.allowed, rl.limit_reached, convert_windows(rl, now_unix)),
                None => (true, false, Vec::new()),
            };
            AdditionalQuotaGroup {
                limit_name: item.limit_name,
                metered_feature: item.metered_feature,
                allowed: a,
                limit_reached: lr,
                windows: ws,
            }
        })
        .collect();

    let plan_type = if !parsed.plan_type.trim().is_empty() {
        parsed.plan_type.trim().to_string()
    } else {
        acc.map(|a| a.plan_type.clone()).unwrap_or_default()
    };

    let summary = QuotaSummary {
        email: acc.map(|a| a.email.clone()).unwrap_or_default(),
        account_id: acc
            .map(|a| a.chatgpt_account_id.clone())
            .unwrap_or_default(),
        installation_id: acc.map(|a| a.installation_id.clone()).unwrap_or_default(),
        plan_type,
        allowed,
        limit_reached,
        windows,
        code_review_windows,
        additional_rate_limits,
        credits: parsed.credits,
        available_reset_credits: parsed
            .rate_limit_reset_credits
            .and_then(|r| r.available_count),
    };
    Ok((summary, raw_val))
}

pub async fn fetch_quota_usage(
    session: &AuthSession,
    base_url: Option<&str>,
) -> Result<(QuotaSummary, Value), String> {
    let (status, body, acc) =
        send_wham_request(session, base_url, "GET", WHAM_USAGE_PATH, None, false).await?;
    if !(200..300).contains(&status) {
        return Err(format!(
            "query quota usage failed (HTTP {status}): {}",
            redact_token(&String::from_utf8_lossy(&body), &acc.access_token)
        ));
    }
    parse_wham_usage(&body, Some(&acc), unix_now_secs())
}

pub fn format_quota_human(q: &QuotaSummary) -> String {
    let mut lines = Vec::new();
    if !q.email.is_empty() {
        lines.push(format!("account:         {}", q.email));
    }
    if !q.account_id.is_empty() {
        lines.push(format!("account_id:      {}", q.account_id));
    }
    lines.push(format!(
        "plan_type:       {}",
        if q.plan_type.is_empty() {
            "(unknown)"
        } else {
            &q.plan_type
        }
    ));
    lines.push(format!(
        "status:          {}",
        if q.limit_reached || !q.allowed {
            "LIMIT_REACHED"
        } else {
            "OK"
        }
    ));

    if q.windows.is_empty() {
        lines.push("windows:         (none)".to_string());
    } else {
        for w in &q.windows {
            let reset_note = match (&w.resets_in, w.reset_at) {
                (Some(rel), Some(ts)) => format!("resets in {rel} (unix {ts})"),
                (_, Some(ts)) => format!("resets at unix {ts}"),
                _ => "reset unknown".to_string(),
            };
            lines.push(format!(
                "window {:<9} {:>6.2}% used ({:>6.2}% left) | {}",
                format!("[{}]:", w.key),
                w.used_percent,
                w.remaining_percent,
                reset_note
            ));
        }
    }

    for cw in &q.code_review_windows {
        let reset_note = cw.resets_in.as_deref().unwrap_or("unknown");
        lines.push(format!(
            "code_review [{}]: {:.2}% used ({:.2}% left) | resets in {}",
            cw.key, cw.used_percent, cw.remaining_percent, reset_note
        ));
    }

    for group in &q.additional_rate_limits {
        for w in &group.windows {
            let reset_note = w.resets_in.as_deref().unwrap_or("unknown");
            lines.push(format!(
                "feature {} [{}]: {:.2}% used ({:.2}% left) | resets in {}",
                group.limit_name, w.key, w.used_percent, w.remaining_percent, reset_note
            ));
        }
    }

    if let Some(ref c) = q.credits {
        if c.unlimited {
            lines.push("credits:         unlimited".to_string());
        } else if let Some(ref bal) = c.balance {
            lines.push(format!(
                "credits:         {} (has_credits={})",
                bal, c.has_credits
            ));
        } else {
            lines.push(format!("credits:         has_credits={}", c.has_credits));
        }
    }
    if let Some(rc) = q.available_reset_credits {
        lines.push(format!("reset_credits:   {rc} available"));
    }
    lines.join("\n")
}

// ------------------------------------------------------------------ Reset Credits ("重置卡": list & consume)

#[derive(Debug, Clone, Serialize)]
pub struct ResetCreditItem {
    pub id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reset_type: String,
    pub status: String,
    pub title: String,
    pub description: String,
    pub granted_at: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub granted_at_raw: String,
    pub expires_at: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub expires_at_raw: Option<String>,
}

#[derive(Debug, Clone, Serialize)]
pub struct ResetCreditsList {
    pub available_count: usize,
    pub credits: Vec<ResetCreditItem>,
}

fn compare_credit_expiry(a: &ResetCreditItem, b: &ResetCreditItem) -> Ordering {
    match (a.expires_at, b.expires_at) {
        (None, None) => Ordering::Equal,
        (None, Some(_)) => Ordering::Greater,
        (Some(_), None) => Ordering::Less,
        (Some(ea), Some(eb)) => ea.cmp(&eb),
    }
}

/// Parses `GET /backend-api/wham/rate-limit-reset-credits` leniently and sorts
/// credits by soonest expiry first (`None` last), matching `resetcredits.go` `parseResetCredits`.
pub fn parse_reset_credits_list(body: &[u8]) -> Result<(ResetCreditsList, Value), String> {
    let raw_val: Value =
        serde_json::from_slice(body).map_err(|e| format!("parse reset-credits JSON: {e}"))?;
    let mut credits = Vec::new();
    if let Some(arr) = raw_val.get("credits").and_then(|v| v.as_array()) {
        for item in arr {
            let granted_raw = item
                .get("granted_at")
                .and_then(|v| v.as_str())
                .unwrap_or_default()
                .trim()
                .to_string();
            let granted_at = parse_rfc3339_unix(&granted_raw).unwrap_or(0);
            let expires_raw = item
                .get("expires_at")
                .and_then(|v| v.as_str())
                .map(|s| s.trim().to_string())
                .filter(|s| !s.is_empty());
            let expires_at = expires_raw.as_deref().and_then(parse_rfc3339_unix);
            credits.push(ResetCreditItem {
                id: item
                    .get("id")
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string(),
                reset_type: item
                    .get("reset_type")
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string(),
                status: item
                    .get("status")
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string(),
                title: item
                    .get("title")
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string(),
                description: item
                    .get("description")
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string(),
                granted_at,
                granted_at_raw: granted_raw,
                expires_at,
                expires_at_raw: expires_raw,
            });
        }
    }
    credits.sort_by(compare_credit_expiry);

    let available_count = match raw_val.get("available_count").and_then(|v| v.as_i64()) {
        Some(n) if n >= 0 => n as usize,
        _ => credits.iter().filter(|c| c.status == "available").count(),
    };

    Ok((
        ResetCreditsList {
            available_count,
            credits,
        },
        raw_val,
    ))
}

pub async fn fetch_reset_credits(
    session: &AuthSession,
    base_url: Option<&str>,
) -> Result<(ResetCreditsList, Value), String> {
    let (status, body, acc) = send_wham_request(
        session,
        base_url,
        "GET",
        WHAM_RESET_CREDITS_PATH,
        None,
        false,
    )
    .await?;
    if !(200..300).contains(&status) {
        return Err(format!(
            "list reset credits failed (HTTP {status}): {}",
            redact_token(&String::from_utf8_lossy(&body), &acc.access_token)
        ));
    }
    parse_reset_credits_list(&body)
}

pub fn format_reset_credits_human(list: &ResetCreditsList) -> String {
    let now_unix = unix_now_secs();
    let mut lines = vec![format!("available_count: {}", list.available_count)];
    if list.credits.is_empty() {
        lines.push("credits:         (none)".to_string());
        return lines.join("\n");
    }
    for (idx, c) in list.credits.iter().enumerate() {
        let exp_str = match (c.expires_at, c.expires_at_raw.as_deref()) {
            (Some(ts), _) => format!(
                "expires in {} (unix {ts})",
                format_duration_until(now_unix, ts)
            ),
            (None, Some(raw)) => format!("expires_at={raw}"),
            (None, None) => "never expires".to_string(),
        };
        let label = if !c.title.is_empty() {
            format!(" | {}", c.title)
        } else if !c.description.is_empty() {
            format!(" | {}", c.description)
        } else {
            String::new()
        };
        lines.push(format!(
            "  [{}] id={} status={} {} {}",
            idx + 1,
            c.id,
            c.status,
            exp_str,
            label
        ));
    }
    lines.join("\n")
}

#[derive(Debug, Clone, Serialize)]
pub struct ResetConsumeOutcome {
    pub ok: bool,
    pub outcome: String,
    pub windows_reset: i64,
    pub redeem_request_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub credit_id: Option<String>,
    pub message: String,
}

impl ResetConsumeOutcome {
    pub fn is_spent_or_replayed(&self) -> bool {
        self.outcome == OUTCOME_RESET || self.outcome == OUTCOME_ALREADY_REDEEMED
    }
}

/// Spends one rate-limit reset credit (`POST /backend-api/wham/rate-limit-reset-credits/consume`).
/// Uses an idempotent UUID `redeem_request_id` and retries once on transport failure with the
/// exact same `redeem_request_id` so transient network drops never spend two credits.
pub async fn consume_reset_credit(
    session: &AuthSession,
    base_url: Option<&str>,
    credit_id: Option<&str>,
    explicit_request_id: Option<&str>,
) -> Result<ResetConsumeOutcome, String> {
    let redeem_request_id = match explicit_request_id.map(str::trim).filter(|s| !s.is_empty()) {
        Some(id) => {
            if !is_uuid_like(id) {
                return Err(format!("--request-id {id:?} must be a valid UUID"));
            }
            id.to_string()
        }
        None => generate_uuid_v4()?,
    };
    let clean_credit_id = credit_id
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string);

    let mut payload = BTreeMap::new();
    if let Some(ref cid) = clean_credit_id {
        payload.insert("credit_id", cid.as_str());
    }
    payload.insert("redeem_request_id", redeem_request_id.as_str());
    let body_bytes =
        serde_json::to_vec(&payload).map_err(|e| format!("encode consume JSON: {e}"))?;

    let (status, resp_bytes, acc) = send_wham_request(
        session,
        base_url,
        "POST",
        WHAM_RESET_CONSUME_PATH,
        Some(&body_bytes),
        true,
    )
    .await?;

    if !(200..300).contains(&status) {
        return Err(format!(
            "consume reset credit failed (HTTP {status}): {}",
            redact_token(&String::from_utf8_lossy(&resp_bytes), &acc.access_token)
        ));
    }

    let val: Value = serde_json::from_slice(&resp_bytes)
        .map_err(|e| format!("parse consume response JSON: {e}"))?;
    let code = val
        .get("code")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_string();
    let windows_reset = val
        .get("windows_reset")
        .and_then(|v| v.as_i64())
        .unwrap_or(0);

    let (ok, message) = match code.as_str() {
        OUTCOME_RESET => (
            true,
            format!("reset succeeded ({windows_reset} window(s) reset)"),
        ),
        OUTCOME_ALREADY_REDEEMED => (
            true,
            format!("idempotent replay: credit already redeemed ({windows_reset} window(s) reset)"),
        ),
        OUTCOME_NOTHING_TO_RESET => (
            false,
            "no usage window can be reset right now; no reset credit was spent".to_string(),
        ),
        OUTCOME_NO_CREDIT => (
            false,
            "the account has no available reset credits left".to_string(),
        ),
        other => {
            return Err(format!(
                "unknown reset consume outcome code {other:?} in response {}",
                redact_token(&String::from_utf8_lossy(&resp_bytes), &acc.access_token)
            ));
        }
    };

    Ok(ResetConsumeOutcome {
        ok,
        outcome: code,
        windows_reset,
        redeem_request_id,
        credit_id: clean_credit_id,
        message,
    })
}

/// Extracts response-header quota windows (`x-codex-{primary,secondary}-*`) keyed by
/// their actual `window-minutes` (`300` -> `5h`, `10080` -> `7d`, etc.).
pub fn extract_response_header_windows(
    headers: &[(String, String)],
    now_unix: i64,
) -> Vec<QuotaWindowView> {
    let find_hdr = |name: &str| -> Option<&str> {
        headers
            .iter()
            .find(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, v)| v.trim())
            .filter(|s| !s.is_empty())
    };

    let mut out: Vec<QuotaWindowView> = Vec::new();
    for slot in ["primary", "secondary"] {
        let pct_str = find_hdr(&format!("x-codex-{slot}-used-percent"));
        let min_str = find_hdr(&format!("x-codex-{slot}-window-minutes"));
        let rst_str = find_hdr(&format!("x-codex-{slot}-reset-at"));

        let Some(minutes) = min_str.and_then(|s| s.parse::<i64>().ok()) else {
            continue;
        };
        let Some(key) = window_key_from_minutes(minutes) else {
            continue;
        };
        let Some(used) = pct_str
            .and_then(|s| s.parse::<f64>().ok())
            .filter(|v| v.is_finite())
        else {
            continue;
        };
        let used_clamped = used.max(0.0);
        let remaining = (100.0 - used_clamped).clamp(0.0, 100.0);
        let reset_at = rst_str
            .and_then(|s| s.parse::<f64>().ok())
            .and_then(|v| resolve_reset_unix(now_unix, Some(v), None));
        let resets_in = reset_at.map(|ts| format_duration_until(now_unix, ts));

        push_or_max_window(
            &mut out,
            QuotaWindowView {
                key,
                slot: slot.to_string(),
                window_minutes: minutes,
                used_percent: (used_clamped * 100.0).round() / 100.0,
                remaining_percent: (remaining * 100.0).round() / 100.0,
                used_up: used_clamped >= 100.0,
                reset_at,
                resets_in,
            },
        );
    }
    out
}

pub fn quota_response_json(summary: &QuotaSummary, raw: &Value) -> Value {
    json!({
        "summary": summary,
        "raw": raw,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rfc3339_parser_handles_utc_fractional_and_offsets() {
        assert_eq!(parse_rfc3339_unix("1970-01-01T00:00:00Z"), Some(0));
        assert_eq!(
            parse_rfc3339_unix("2026-11-10T08:30:00Z"),
            Some(1_794_299_400)
        );
        assert_eq!(
            parse_rfc3339_unix("2026-11-10T16:30:00.987654+08:00"),
            Some(1_794_299_400)
        );
        assert_eq!(parse_rfc3339_unix("not-a-timestamp"), None);
    }

    #[test]
    fn parses_wham_usage_windows_by_length_and_sorts_reset_credits() {
        let now = 1_794_300_000;
        let usage_json = br#"{
            "plan_type": "pro",
            "rate_limit": {
                "allowed": true,
                "limit_reached": false,
                "primary_window": {
                    "used_percent": 62.5,
                    "limit_window_seconds": 604800,
                    "reset_at": 1794700000
                },
                "secondary_window": {
                    "used_percent": 18.25,
                    "limit_window_seconds": 18000,
                    "reset_after_seconds": 7200
                }
            },
            "additional_rate_limits": [
                {
                    "limit_name": "GPT-5.3-Codex-Spark",
                    "metered_feature": "codex_spark",
                    "rate_limit": {
                        "allowed": true,
                        "limit_reached": false,
                        "primary_window": {
                            "used_percent": 5.0,
                            "limit_window_seconds": 18000,
                            "reset_at": 1794307200
                        }
                    }
                }
            ],
            "credits": {
                "has_credits": true,
                "unlimited": false,
                "balance": "15.00"
            },
            "rate_limit_reset_credits": {
                "available_count": 2
            }
        }"#;

        let (summary, _) = parse_wham_usage(usage_json, None, now).unwrap();
        assert_eq!(summary.plan_type, "pro");
        assert!(summary.allowed);
        assert!(!summary.limit_reached);
        assert_eq!(summary.windows.len(), 2);
        // Notice primary had 604800s -> 7d, secondary had 18000s -> 5h!
        assert_eq!(summary.windows[0].key, "7d");
        assert_eq!(summary.windows[0].used_percent, 62.5);
        assert_eq!(summary.windows[1].key, "5h");
        assert_eq!(summary.windows[1].used_percent, 18.25);
        assert_eq!(summary.windows[1].reset_at, Some(now + 7200));
        assert_eq!(summary.additional_rate_limits.len(), 1);
        assert_eq!(summary.available_reset_credits, Some(2));

        let credits_json = br#"{
            "available_count": 2,
            "credits": [
                {"id": "rc_never", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": null, "title": "Permanent"},
                {"id": "rc_later", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": "2026-12-01T00:00:00Z", "title": "Dec"},
                {"id": "rc_sooner", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": "2026-11-15T00:00:00Z", "title": "Nov"}
            ]
        }"#;
        let (list, _) = parse_reset_credits_list(credits_json).unwrap();
        assert_eq!(list.available_count, 2);
        assert_eq!(list.credits[0].id, "rc_sooner");
        assert_eq!(list.credits[1].id, "rc_later");
        assert_eq!(list.credits[2].id, "rc_never");
    }
}
