//! Official Codex Device Code login flow (`codex-rs/login/src/device_code_auth.rs`).

use std::time::Duration;

use bytes::Bytes;
use http::StatusCode;

use super::pkce::{
    apply_token_response, exchange_authorization_code, validate_optional_installation_id,
    LoginOptions,
};
use super::{StoredAccount, CODEX_CLIENT_ID};
use crate::http_client::{read_decoded_body, HttpRequestSpec};
use crate::standalone::http_client::StandaloneHttpClient;

const DEVICE_AUTH_TTL: Duration = Duration::from_secs(15 * 60);

fn build_device_json_spec(url: String, opts: &LoginOptions) -> HttpRequestSpec {
    HttpRequestSpec {
        method: "POST".to_string(),
        url,
        headers: vec![("content-type".to_string(), "application/json".to_string())],
        proxy: opts.proxy.clone(),
        allow_private: opts.allow_private,
        cookie_scope: Some("oauth-device".to_string()),
        ephemeral: true,
        ..Default::default()
    }
}

async fn request_device_user_code(
    pool: &StandaloneHttpClient,
    issuer: &str,
    opts: &LoginOptions,
) -> Result<(String, String, u64), String> {
    let start_spec =
        build_device_json_spec(format!("{issuer}/api/accounts/deviceauth/usercode"), opts);
    let start_body = serde_json::json!({ "client_id": CODEX_CLIENT_ID }).to_string();
    let start_resp = pool.execute(&start_spec, Bytes::from(start_body)).await?;
    let start_status = start_resp.status();
    let start_bytes = read_decoded_body(start_resp).await?;
    if start_status == StatusCode::NOT_FOUND {
        return Err(
            "device code login is disabled for this ChatGPT account/workspace (enable Device code authorization in ChatGPT Settings -> Security)"
                .to_string(),
        );
    }
    if !start_status.is_success() {
        return Err(format!(
            "device code request failed (HTTP {}): {}",
            start_status.as_u16(),
            String::from_utf8_lossy(&start_bytes)
        ));
    }

    let start_json: serde_json::Value =
        serde_json::from_slice(&start_bytes).map_err(|e| format!("parse device code JSON: {e}"))?;
    let device_auth_id = start_json
        .get("device_auth_id")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_string();
    let user_code = start_json
        .get("user_code")
        .or_else(|| start_json.get("usercode"))
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_string();
    if device_auth_id.is_empty() || user_code.is_empty() || user_code.contains(char::is_control) {
        return Err(
            "device code response missing or invalid device_auth_id or user_code".to_string(),
        );
    }
    let interval_secs = match start_json.get("interval") {
        Some(serde_json::Value::Number(n)) => n.as_u64().unwrap_or(5),
        Some(serde_json::Value::String(s)) => s.trim().parse::<u64>().unwrap_or(5),
        _ => 5,
    }
    .clamp(1, 60);

    Ok((device_auth_id, user_code, interval_secs))
}

async fn poll_device_authorization(
    pool: &StandaloneHttpClient,
    issuer: &str,
    device_auth_id: &str,
    user_code: &str,
    mut interval_secs: u64,
    opts: &LoginOptions,
) -> Result<(String, String), String> {
    let deadline = tokio::time::Instant::now() + DEVICE_AUTH_TTL;
    let poll_url = format!("{issuer}/api/accounts/deviceauth/token");
    let poll_payload = serde_json::json!({
        "device_auth_id": device_auth_id,
        "user_code": user_code,
    })
    .to_string();

    loop {
        tokio::time::sleep(Duration::from_secs(interval_secs)).await;
        if tokio::time::Instant::now() >= deadline {
            return Err("device code expired after 15 minutes".to_string());
        }
        let poll_spec = build_device_json_spec(poll_url.clone(), opts);
        let Ok(resp) = pool
            .execute(&poll_spec, Bytes::from(poll_payload.clone()))
            .await
        else {
            continue;
        };
        let st = resp.status();
        let body = read_decoded_body(resp).await.unwrap_or_default();
        if st == StatusCode::FORBIDDEN || st == StatusCode::NOT_FOUND {
            continue;
        }
        if st == StatusCode::TOO_MANY_REQUESTS {
            interval_secs = (interval_secs + 5).min(60);
            continue;
        }
        if !st.is_success() {
            return Err(format!(
                "device code polling failed (HTTP {}): {}",
                st.as_u16(),
                String::from_utf8_lossy(&body)
            ));
        }

        let approval: serde_json::Value = serde_json::from_slice(&body)
            .map_err(|e| format!("parse device approval JSON: {e}"))?;
        let auth_code = approval
            .get("authorization_code")
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim()
            .to_string();
        let code_verifier = approval
            .get("code_verifier")
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim()
            .to_string();
        if auth_code.is_empty() || code_verifier.is_empty() {
            return Err(
                "device approval response missing authorization_code or code_verifier".to_string(),
            );
        }
        return Ok((auth_code, code_verifier));
    }
}

pub async fn login_device_code<F>(
    pool: &StandaloneHttpClient,
    existing: Option<StoredAccount>,
    opts: &LoginOptions,
    mut on_prompt: F,
) -> Result<StoredAccount, String>
where
    F: FnMut(&str, &str),
{
    validate_optional_installation_id(opts.installation_id.as_deref())?;
    let issuer = opts.issuer.trim_end_matches('/');
    let (device_auth_id, user_code, interval_secs) =
        request_device_user_code(pool, issuer, opts).await?;

    let verification_url = format!("{issuer}/codex/device");
    on_prompt(&verification_url, &user_code);

    let (auth_code, code_verifier) = poll_device_authorization(
        pool,
        issuer,
        &device_auth_id,
        &user_code,
        interval_secs,
        opts,
    )
    .await?;

    let redirect_uri = format!("{issuer}/deviceauth/callback");
    let tr = exchange_authorization_code(
        pool,
        issuer,
        &auth_code,
        &code_verifier,
        &redirect_uri,
        opts.proxy.clone(),
        opts.allow_private,
    )
    .await?;
    apply_token_response(existing, tr, opts)
}
