//! Stored account credentials, JWT claim parsing, file persistence, and OAuth/PKCE/Device
//! authentication flows for standalone CLI (`codex-rs/login` `rust-v0.179.0`).

mod device;
mod pkce;
mod session;
mod storage;

use std::fs;
use std::path::Path;
use std::time::{SystemTime, UNIX_EPOCH};

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use serde::{Deserialize, Serialize};

pub use device::login_device_code;
#[cfg(test)]
pub use pkce::pkce_s256_challenge;
pub use pkce::{prepare_browser_pkce_login, try_open_browser, LoginOptions};
pub use session::AuthSession;
pub use storage::{
    load_account_from_file, load_account_from_json_str, mask_secret, resolve_auth_file_path,
    save_account_to_file,
};

use super::env_info::{resolve_originator, resolve_user_agent};

pub const DEFAULT_ISSUER: &str = "https://auth.openai.com";
pub const DEFAULT_CHATGPT_BASE: &str = "https://chatgpt.com";
pub const CODEX_CLIENT_ID: &str = "app_EMoamEEZ73f0CkXaXp7hrann";
pub const CODEX_SCOPE: &str =
    "openid profile email offline_access api.connectors.read api.connectors.invoke";
pub const DEFAULT_CALLBACK_PORT: u16 = 1455;
pub const FALLBACK_CALLBACK_PORT: u16 = 1457;
pub const AUTH_FILE_ENV: &str = "SUB2API_CODEX_AUTH_FILE";

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct OfficialTokenBundle {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub access_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub refresh_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub account_id: String,
}

/// Complete per-account credential and identity bundle.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct StoredAccount {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub auth_mode: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tokens: Option<OfficialTokenBundle>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_refresh: Option<String>,

    #[serde(default)]
    pub access_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub refresh_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub chatgpt_account_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub email: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub plan_type: String,
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub expires_at: i64,

    /// Persistent UUID v4 per account (never exposes hardware serials).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub installation_id: String,
    /// Optional per-account `User-Agent` override (empty uses 0.179.0 + real host OS).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub user_agent: String,
    /// Optional per-account `originator` override (empty uses `codex_cli_rs`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub originator: String,
    /// Optional per-account outbound proxy URL (`http://`, `https://`, `socks5://`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy: String,
    /// Optional issuer URL recorded during authorization.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub issuer: String,
}

fn is_zero_i64(v: &i64) -> bool {
    *v <= 0
}

#[derive(Debug, Default)]
struct JwtClaims {
    email: String,
    account_id: String,
    plan_type: String,
    is_fedramp: bool,
    exp: i64,
}

#[derive(Debug, Deserialize)]
pub(super) struct TokenEndpointResponse {
    #[serde(default)]
    pub(super) access_token: String,
    #[serde(default)]
    pub(super) refresh_token: String,
    #[serde(default)]
    pub(super) id_token: String,
    #[serde(default)]
    pub(super) expires_in: i64,
}

impl StoredAccount {
    pub fn normalize(&mut self, sibling_dir: Option<&Path>) -> Result<(), String> {
        if let Some(ref t) = self.tokens {
            if self.access_token.trim().is_empty() && !t.access_token.trim().is_empty() {
                self.access_token = t.access_token.trim().to_string();
            }
            if self.refresh_token.trim().is_empty() && !t.refresh_token.trim().is_empty() {
                self.refresh_token = t.refresh_token.trim().to_string();
            }
            if self.id_token.trim().is_empty() && !t.id_token.trim().is_empty() {
                self.id_token = t.id_token.trim().to_string();
            }
            if self.chatgpt_account_id.trim().is_empty() && !t.account_id.trim().is_empty() {
                self.chatgpt_account_id = t.account_id.trim().to_string();
            }
        }

        self.access_token = self.access_token.trim().to_string();
        self.refresh_token = self.refresh_token.trim().to_string();
        self.id_token = self.id_token.trim().to_string();
        self.chatgpt_account_id = self.chatgpt_account_id.trim().to_string();
        self.email = self.email.trim().to_string();
        self.plan_type = self.plan_type.trim().to_string();
        self.installation_id = self.installation_id.trim().to_string();
        self.user_agent = self.user_agent.trim().to_string();
        self.originator = self.originator.trim().to_string();
        self.proxy = self.proxy.trim().to_string();
        self.issuer = self.issuer.trim().trim_end_matches('/').to_string();

        let id_claims = parse_jwt_claims(&self.id_token);
        let at_claims = parse_jwt_claims(&self.access_token);

        if self.email.is_empty() {
            self.email = if !id_claims.email.is_empty() {
                id_claims.email
            } else {
                at_claims.email
            };
        }
        if self.chatgpt_account_id.is_empty() {
            self.chatgpt_account_id = if !id_claims.account_id.is_empty() {
                id_claims.account_id
            } else {
                at_claims.account_id
            };
        }
        if self.plan_type.is_empty() {
            self.plan_type = if !id_claims.plan_type.is_empty() {
                id_claims.plan_type
            } else {
                at_claims.plan_type
            };
        }
        if self.expires_at <= 0 {
            self.expires_at = if at_claims.exp > 0 {
                at_claims.exp
            } else {
                id_claims.exp
            };
        }

        if !self.installation_id.is_empty() && !is_uuid_v4(&self.installation_id) {
            self.installation_id.clear();
        }
        if self.installation_id.is_empty() {
            if let Some(dir) = sibling_dir {
                let inst_file = dir.join("installation_id");
                if let Ok(existing) = fs::read_to_string(&inst_file) {
                    let trimmed = existing.trim();
                    if is_uuid_v4(trimmed) {
                        self.installation_id = trimmed.to_string();
                    }
                }
            }
        }
        if self.installation_id.is_empty() {
            self.installation_id = generate_uuid_v4()?;
        }

        if self.auth_mode.is_empty() {
            self.auth_mode = "chatgpt".to_string();
        }
        self.tokens = Some(OfficialTokenBundle {
            id_token: self.id_token.clone(),
            access_token: self.access_token.clone(),
            refresh_token: self.refresh_token.clone(),
            account_id: self.chatgpt_account_id.clone(),
        });
        Ok(())
    }

    pub fn effective_originator(&self, cli_override: Option<&str>) -> String {
        let explicit = cli_override
            .filter(|s| !s.trim().is_empty())
            .or_else(|| (!self.originator.is_empty()).then_some(self.originator.as_str()));
        resolve_originator(explicit)
    }

    pub fn effective_user_agent(&self, cli_override: Option<&str>, originator: &str) -> String {
        let explicit = cli_override
            .filter(|s| !s.trim().is_empty())
            .or_else(|| (!self.user_agent.is_empty()).then_some(self.user_agent.as_str()));
        resolve_user_agent(explicit, originator)
    }

    pub fn effective_proxy(&self, cli_override: Option<&str>) -> Option<String> {
        cli_override
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string)
            .or_else(|| (!self.proxy.is_empty()).then(|| self.proxy.clone()))
    }

    pub fn effective_issuer(&self, cli_override: Option<&str>) -> String {
        cli_override
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(|s| s.trim_end_matches('/').to_string())
            .or_else(|| (!self.issuer.is_empty()).then(|| self.issuer.clone()))
            .unwrap_or_else(|| DEFAULT_ISSUER.to_string())
    }

    pub fn cookie_scope(&self) -> String {
        format!("inst:{}", self.installation_id)
    }

    pub fn is_fedramp(&self) -> bool {
        parse_jwt_claims(&self.id_token).is_fedramp
            || parse_jwt_claims(&self.access_token).is_fedramp
    }
}

pub fn generate_uuid_v4() -> Result<String, String> {
    let mut b = [0u8; 16];
    getrandom::fill(&mut b).map_err(|e| format!("generate UUIDv4: {e}"))?;
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    Ok(format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]
    ))
}

pub fn is_uuid_like(s: &str) -> bool {
    let bytes = s.as_bytes();
    if bytes.len() != 36 {
        return false;
    }
    for (i, &ch) in bytes.iter().enumerate() {
        if matches!(i, 8 | 13 | 18 | 23) {
            if ch != b'-' {
                return false;
            }
        } else if !ch.is_ascii_hexdigit() {
            return false;
        }
    }
    true
}

pub fn is_uuid_v4(s: &str) -> bool {
    if !is_uuid_like(s) {
        return false;
    }
    let b = s.as_bytes();
    b[14] == b'4' && matches!(b[19], b'8' | b'9' | b'a' | b'b' | b'A' | b'B')
}

pub(super) fn unix_now_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64
}

fn parse_jwt_claims(jwt: &str) -> JwtClaims {
    let mut parts = jwt.trim().split('.');
    let _hdr = parts.next();
    let Some(payload_b64) = parts.next() else {
        return JwtClaims::default();
    };
    if parts.next().is_none() {
        return JwtClaims::default();
    }
    let Ok(decoded) = URL_SAFE_NO_PAD.decode(payload_b64) else {
        return JwtClaims::default();
    };
    let Ok(val) = serde_json::from_slice::<serde_json::Value>(&decoded) else {
        return JwtClaims::default();
    };
    let profile_obj = val.get("https://api.openai.com/profile");
    let email = val
        .get("email")
        .and_then(|v| v.as_str())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .or_else(|| {
            profile_obj
                .and_then(|p| p.get("email"))
                .and_then(|v| v.as_str())
                .map(str::trim)
                .filter(|s| !s.is_empty())
        })
        .unwrap_or_default()
        .to_string();
    let exp = val.get("exp").and_then(|v| v.as_i64()).unwrap_or(0);
    let auth_obj = val.get("https://api.openai.com/auth");
    let account_id = auth_obj
        .and_then(|o| o.get("chatgpt_account_id"))
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_string();
    let plan_type = auth_obj
        .and_then(|o| o.get("chatgpt_plan_type"))
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_string();
    let is_fedramp = auth_obj
        .and_then(|o| o.get("chatgpt_account_is_fedramp"))
        .and_then(|v| v.as_bool())
        .unwrap_or(false);
    JwtClaims {
        email,
        account_id,
        plan_type,
        is_fedramp,
        exp,
    }
}
