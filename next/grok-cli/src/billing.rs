use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::auth::AuthSession;
use crate::http_client::HttpRequestSpec;
use crate::wire::{build_endpoint_url, build_grok_headers, RequestIdentity};

pub const BILLING_WEEKLY_PATH: &str = "/billing?format=credits";
pub const BILLING_MONTHLY_PATH: &str = "/billing";

const SUPERGROK_LIMIT_CENTS: f64 = 15_000.0;
const SUPERGROK_HEAVY_LIMIT_CENTS: f64 = 150_000.0;

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct BillingSummary {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub plan: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub period_type: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub usage_percent: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub period_start: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub period_end: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub monthly_limit_cents: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub used_cents: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub prepaid_balance: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub on_demand_cap: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub on_demand_used: Option<f64>,
    pub weekly_status_code: u16,
    pub monthly_status_code: u16,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub raw_weekly: Option<Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub raw_monthly: Option<Value>,
}

fn parse_money_number(val: Option<&Value>) -> Option<f64> {
    let v = val?;
    if v.is_null() {
        return None;
    }
    if let Some(n) = v.as_f64() {
        return Some(n);
    }
    if let Some(s) = v.as_str() {
        return s.trim().parse::<f64>().ok();
    }
    if let Some(obj) = v.as_object() {
        for k in ["val", "value", "amount", "cents"] {
            if let Some(inner) = obj.get(k) {
                if let Some(n) = parse_money_number(Some(inner)) {
                    return Some(n);
                }
            }
        }
        // Proto3 `Cent` message omits default `val == 0` as `{}`.
        if obj.is_empty() {
            return Some(0.0);
        }
    }
    None
}

pub fn merge_billing_payloads(
    weekly_status: u16,
    weekly: Option<Value>,
    monthly_status: u16,
    monthly: Option<Value>,
) -> BillingSummary {
    let mut out = BillingSummary {
        weekly_status_code: weekly_status,
        monthly_status_code: monthly_status,
        raw_weekly: weekly.clone(),
        raw_monthly: monthly.clone(),
        ..Default::default()
    };

    if let Some(cfg) = weekly.as_ref().and_then(|v| v.get("config")) {
        out.usage_percent = parse_money_number(cfg.get("creditUsagePercent"));
        out.prepaid_balance = parse_money_number(cfg.get("prepaidBalance"));
        out.on_demand_cap = parse_money_number(cfg.get("onDemandCap"));
        out.on_demand_used = parse_money_number(cfg.get("onDemandUsed"));
        if let Some(cp) = cfg.get("currentPeriod") {
            out.period_type = cp
                .get("type")
                .and_then(Value::as_str)
                .map(ToString::to_string);
            out.period_start = cp
                .get("start")
                .and_then(Value::as_str)
                .map(ToString::to_string);
            out.period_end = cp
                .get("end")
                .and_then(Value::as_str)
                .map(ToString::to_string);
        }
    }

    if let Some(cfg) = monthly.as_ref().and_then(|v| v.get("config")) {
        out.monthly_limit_cents = parse_money_number(cfg.get("monthlyLimit"));
        out.used_cents = parse_money_number(cfg.get("used"));
        if out.prepaid_balance.is_none() {
            out.prepaid_balance = parse_money_number(cfg.get("prepaidBalance"));
        }
        if out.period_start.is_none() {
            out.period_start = cfg
                .get("billingPeriodStart")
                .and_then(Value::as_str)
                .map(ToString::to_string);
        }
        if out.period_end.is_none() {
            out.period_end = cfg
                .get("billingPeriodEnd")
                .and_then(Value::as_str)
                .map(ToString::to_string);
        }
    }

    if let Some(limit) = out.monthly_limit_cents {
        if (limit - SUPERGROK_HEAVY_LIMIT_CENTS).abs() < 1.0 {
            out.plan = Some("SuperGrok Heavy".to_string());
        } else if (limit - SUPERGROK_LIMIT_CENTS).abs() < 1.0 {
            out.plan = Some("SuperGrok".to_string());
        }
    }

    out
}

pub async fn fetch_billing(
    session: &AuthSession,
    base_url: &str,
) -> Result<BillingSummary, String> {
    let (weekly_status, weekly_val) =
        fetch_one_billing(session, base_url, BILLING_WEEKLY_PATH).await?;
    let (monthly_status, monthly_val) =
        fetch_one_billing(session, base_url, BILLING_MONTHLY_PATH).await?;
    Ok(merge_billing_payloads(
        weekly_status,
        weekly_val,
        monthly_status,
        monthly_val,
    ))
}

async fn fetch_one_billing(
    session: &AuthSession,
    base_url: &str,
    rel_path: &str,
) -> Result<(u16, Option<Value>), String> {
    let url = build_endpoint_url(base_url, rel_path);
    let snap = session.ensure_fresh_snapshot().await?;
    let mut headers = build_grok_headers(
        &url,
        &RequestIdentity {
            access_token: snap.effective_token(),
            client_version: session.client_version_override(),
            client_identifier: session.client_identifier_override(),
            user_agent: session.user_agent_override(),
            user_id: snap.user_id_opt(),
            conv_id: None,
            req_id: None,
            model_override: None,
        },
        "application/json",
        None,
    );
    if let Some(uid) = snap.user_id_opt() {
        headers.push(("x-userid".to_string(), uid.to_string()));
    }

    let spec = HttpRequestSpec {
        method: "GET".to_string(),
        url,
        headers,
        proxy: session.effective_proxy(&snap),
        follow_redirects: false,
        allow_private: session.allow_private(),
        compress_zstd: false,
        force_http1: false,
        cookie_scope: Some(snap.cookie_scope()),
        ..Default::default()
    };

    let resp = session.pool().execute(&spec, bytes::Bytes::new()).await?;
    let status = resp.status().as_u16();
    let body = resp
        .bytes()
        .await
        .map_err(|e| format!("read billing response: {e}"))?;
    let parsed = serde_json::from_slice::<Value>(&body).ok();
    Ok((status, parsed))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn merges_weekly_and_monthly_billing() {
        let weekly = json!({
            "config": {
                "creditUsagePercent": 24.5,
                "prepaidBalance": 12.5,
                "currentPeriod": { "type": "weekly", "start": "2026-11-23", "end": "2026-11-30" }
            }
        });
        let monthly = json!({
            "config": {
                "monthlyLimit": 15000,
                "used": 3200
            }
        });
        let summary = merge_billing_payloads(200, Some(weekly), 200, Some(monthly));
        assert_eq!(summary.plan.as_deref(), Some("SuperGrok"));
        assert_eq!(summary.usage_percent, Some(24.5));
        assert_eq!(summary.monthly_limit_cents, Some(15000.0));
        assert_eq!(summary.used_cents, Some(3200.0));
    }

    #[test]
    fn parses_proto3_cent_objects_and_zero_empty_maps() {
        let weekly = json!({
            "config": {
                "creditUsagePercent": 12.0,
                "prepaidBalance": { "val": "25.5" },
                "onDemandCap": { "val": 5000 },
                "onDemandUsed": {}
            }
        });
        let monthly = json!({
            "config": {
                "monthlyLimit": { "val": 150000 },
                "used": {}
            }
        });
        let summary = merge_billing_payloads(200, Some(weekly), 200, Some(monthly));
        assert_eq!(summary.plan.as_deref(), Some("SuperGrok Heavy"));
        assert_eq!(summary.prepaid_balance, Some(25.5));
        assert_eq!(summary.on_demand_cap, Some(5000.0));
        assert_eq!(summary.on_demand_used, Some(0.0));
        assert_eq!(summary.monthly_limit_cents, Some(150000.0));
        assert_eq!(summary.used_cents, Some(0.0));
    }
}
