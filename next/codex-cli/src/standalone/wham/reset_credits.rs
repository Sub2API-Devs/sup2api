//! Rate-limit reset credits list and idempotent consumption
//! (`GET /backend-api/wham/rate-limit-reset-credits`, `POST .../consume`).

use std::cmp::Ordering;
use std::collections::BTreeMap;

use serde::Serialize;
use serde_json::Value;

use super::{
    format_duration_until, parse_rfc3339_unix, redact_token, send_wham_request, unix_now_secs,
    OUTCOME_ALREADY_REDEEMED, OUTCOME_NOTHING_TO_RESET, OUTCOME_NO_CREDIT, OUTCOME_RESET,
    WHAM_RESET_CONSUME_PATH, WHAM_RESET_CREDITS_PATH,
};
use crate::standalone::auth::{generate_uuid_v4, is_uuid_like, AuthSession};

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
