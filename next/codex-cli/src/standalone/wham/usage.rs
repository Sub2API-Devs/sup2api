//! Quota and rate-limit window parsing & formatting (`GET /backend-api/wham/usage`).

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use super::{
    format_duration_until, redact_token, resolve_reset_unix, send_wham_request, unix_now_secs,
    window_key_from_minutes, WHAM_USAGE_PATH,
};
use crate::standalone::auth::{AuthSession, StoredAccount};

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
