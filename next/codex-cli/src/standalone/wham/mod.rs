//! ChatGPT `/backend-api/wham/*` quota usage and rate-limit reset credits client.

mod reset_credits;
mod usage;

#[cfg(test)]
mod tests;

use std::time::{SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use http::StatusCode;

#[cfg(test)]
pub use reset_credits::parse_reset_credits_list;
pub use reset_credits::{consume_reset_credit, fetch_reset_credits, format_reset_credits_human};
#[cfg(test)]
pub use usage::parse_wham_usage;
pub use usage::{
    extract_response_header_windows, fetch_quota_usage, format_quota_human, quota_response_json,
};

use super::auth::{AuthSession, StoredAccount, DEFAULT_CHATGPT_BASE};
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

pub fn build_wham_headers(
    acc: &StoredAccount,
    cli_originator: Option<&str>,
    cli_user_agent: Option<&str>,
    has_json_body: bool,
) -> Vec<(String, String)> {
    let originator = acc.effective_originator(cli_originator);
    let user_agent = acc.effective_user_agent(cli_user_agent, &originator);
    let mut headers = vec![
        ("user-agent".to_string(), user_agent),
        (
            "authorization".to_string(),
            format!("Bearer {}", acc.access_token),
        ),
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

pub(super) fn unix_now_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0)
}

pub(super) fn redact_token(text: &str, token: &str) -> String {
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

pub(super) async fn send_wham_request(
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

pub(super) fn resolve_reset_unix(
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
