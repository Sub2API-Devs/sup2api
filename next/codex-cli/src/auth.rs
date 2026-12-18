use std::collections::BTreeMap;
use std::env;
use std::fs;
use std::io::Write;
use std::net::SocketAddr;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use http::{header, Method, Request, Response, StatusCode};
use http_body_util::Full;
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use ring::digest::{digest, SHA256};
use serde::{Deserialize, Serialize};
use tokio::net::TcpListener;
use tokio::sync::{oneshot, Mutex};
use url::Url;

use crate::env_info::{resolve_originator, resolve_user_agent};
use crate::http_client::{read_decoded_body, CodexHttpPool, HttpRequestSpec};

pub const DEFAULT_ISSUER: &str = "https://auth.openai.com";
pub const DEFAULT_CHATGPT_BASE: &str = "https://chatgpt.com";
pub const CODEX_CLIENT_ID: &str = "app_EMoamEEZ73f0CkXaXp7hrann";
pub const CODEX_SCOPE: &str =
    "openid profile email offline_access api.connectors.read api.connectors.invoke";
pub const DEFAULT_CALLBACK_PORT: u16 = 1455;
pub const FALLBACK_CALLBACK_PORT: u16 = 1457;
pub const AUTH_FILE_ENV: &str = "SUB2API_CODEX_AUTH_FILE";

const PROACTIVE_REFRESH_WINDOW_SECS: i64 = 300;
const DEVICE_AUTH_TTL: Duration = Duration::from_secs(15 * 60);
const BROWSER_AUTH_TTL: Duration = Duration::from_secs(15 * 60);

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
/// Compatible on read & write with BOTH official `~/.codex/auth.json` (`tokens.*`)
/// AND `sub2api` account credentials JSON (`access_token`, `installation_id`,
/// `user_agent`, `originator`, `proxy`, etc.).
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
    /// Optional per-account `User-Agent` override (empty uses 0.172.0 + real host OS).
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
struct TokenEndpointResponse {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    id_token: String,
    #[serde(default)]
    expires_in: i64,
}

impl StoredAccount {
    /// Normalizes fields across flat `sub2api` credentials and nested `tokens`
    /// (`~/.codex/auth.json`), extracts JWT claims, and guarantees a valid
    /// UUID v4 `installation_id`.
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

fn validate_optional_installation_id(raw: Option<&str>) -> Result<(), String> {
    if let Some(trimmed) = raw.map(str::trim).filter(|s| !s.is_empty()) {
        if !is_uuid_v4(trimmed) {
            return Err(format!(
                "--installation-id {trimmed:?} must be a valid UUID v4"
            ));
        }
    }
    Ok(())
}

fn unix_now_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64
}

fn rfc3339_now_utc() -> String {
    // Minimal UTC timestamp `YYYY-MM-DDTHH:MM:SSZ` from Unix epoch seconds (Howard Hinnant civil_from_days).
    let secs = unix_now_secs().max(0);
    let days = secs / 86_400;
    let rem = secs % 86_400;
    let z = days + 719_468;
    let era = if z >= 0 { z } else { z - 146_096 } / 146_097;
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = if m <= 2 { y + 1 } else { y };
    let hour = rem / 3600;
    let min = (rem % 3600) / 60;
    let sec = rem % 60;
    format!("{year:04}-{m:02}-{d:02}T{hour:02}:{min:02}:{sec:02}Z")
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

fn home_dir() -> Result<PathBuf, String> {
    if let Ok(h) = env::var("HOME") {
        if !h.trim().is_empty() {
            return Ok(PathBuf::from(h.trim()));
        }
    }
    if let Ok(up) = env::var("USERPROFILE") {
        if !up.trim().is_empty() {
            return Ok(PathBuf::from(up.trim()));
        }
    }
    Err(
        "cannot determine user home directory (set --auth-file or SUB2API_CODEX_AUTH_FILE)"
            .to_string(),
    )
}

pub fn default_codex_dir() -> Result<PathBuf, String> {
    Ok(home_dir()?.join(".sub2api-codex"))
}

/// Resolves the credential file path for reading or writing:
/// 1. Explicit `--auth-file <PATH>`
/// 2. Explicit `--profile <NAME>` -> `~/.sub2api-codex/accounts/<NAME>.json`
/// 3. `SUB2API_CODEX_AUTH_FILE` environment variable
/// 4. When reading (`for_write == false`) and `~/.sub2api-codex/auth.json` does not exist yet,
///    falls back to `$CODEX_HOME/auth.json` or `~/.codex/auth.json` if present!
/// 5. Default `~/.sub2api-codex/auth.json`.
pub fn resolve_auth_file_path(
    explicit_file: Option<&str>,
    profile: Option<&str>,
    for_write: bool,
) -> Result<PathBuf, String> {
    if let Some(p) = explicit_file.map(str::trim).filter(|s| !s.is_empty()) {
        return Ok(PathBuf::from(p));
    }
    if let Some(prof) = profile.map(str::trim).filter(|s| !s.is_empty()) {
        if !prof
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.'))
        {
            return Err(format!("invalid profile name {prof:?}; use [A-Za-z0-9._-]"));
        }
        return Ok(default_codex_dir()?
            .join("accounts")
            .join(format!("{prof}.json")));
    }
    if let Ok(env_path) = env::var(AUTH_FILE_ENV) {
        let trimmed = env_path.trim();
        if !trimmed.is_empty() {
            return Ok(PathBuf::from(trimmed));
        }
    }
    let primary = default_codex_dir()?.join("auth.json");
    if !for_write && !primary.exists() {
        if let Ok(codex_home) = env::var("CODEX_HOME") {
            let candidate = PathBuf::from(codex_home.trim()).join("auth.json");
            if candidate.exists() {
                return Ok(candidate);
            }
        }
        if let Ok(home) = home_dir() {
            let candidate = home.join(".codex").join("auth.json");
            if candidate.exists() {
                return Ok(candidate);
            }
        }
    }
    Ok(primary)
}

pub fn load_account_from_file(path: &Path) -> Result<StoredAccount, String> {
    let raw = fs::read_to_string(path)
        .map_err(|e| format!("read credentials file {}: {e}", path.display()))?;
    let mut acc: StoredAccount = serde_json::from_str(&raw)
        .map_err(|e| format!("parse credentials file {}: {e}", path.display()))?;
    let parent = path.parent();
    acc.normalize(parent)?;
    if acc.access_token.is_empty() {
        return Err(format!(
            "credentials file {} has no access_token; run `sub2api-codex-cli login` first",
            path.display()
        ));
    }
    Ok(acc)
}

pub fn load_account_from_json_str(raw: &str) -> Result<StoredAccount, String> {
    let mut acc: StoredAccount =
        serde_json::from_str(raw).map_err(|e| format!("parse credentials JSON: {e}"))?;
    acc.normalize(None)?;
    if acc.access_token.is_empty() {
        return Err("credentials JSON has no access_token".to_string());
    }
    Ok(acc)
}

pub fn save_account_to_file(path: &Path, acc: &mut StoredAccount) -> Result<(), String> {
    let parent = path
        .parent()
        .ok_or_else(|| format!("invalid credentials path {}", path.display()))?;
    fs::create_dir_all(parent)
        .map_err(|e| format!("create credentials directory {}: {e}", parent.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(parent, fs::Permissions::from_mode(0o700));
    }

    acc.last_refresh = Some(rfc3339_now_utc());
    acc.normalize(Some(parent))?;

    // If saving main `auth.json`, also persist sibling `installation_id` matching `$CODEX_HOME/installation_id`.
    if path.file_name().and_then(|n| n.to_str()) == Some("auth.json") {
        let inst_path = parent.join("installation_id");
        if !inst_path.exists() {
            let _ = fs::write(&inst_path, format!("{}\n", acc.installation_id));
        }
    }

    let mut serialized =
        serde_json::to_vec_pretty(acc).map_err(|e| format!("serialize credentials JSON: {e}"))?;
    serialized.push(b'\n');

    let tmp_name = format!(
        ".{}.tmp.{}",
        path.file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("auth.json"),
        std::process::id()
    );
    let tmp_path = parent.join(tmp_name);
    {
        let mut opts = fs::OpenOptions::new();
        opts.write(true).create(true).truncate(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        let mut f = opts
            .open(&tmp_path)
            .map_err(|e| format!("create temp credentials {}: {e}", tmp_path.display()))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = f.set_permissions(fs::Permissions::from_mode(0o600));
        }
        f.write_all(&serialized)
            .map_err(|e| format!("write temp credentials {}: {e}", tmp_path.display()))?;
        f.sync_all()
            .map_err(|e| format!("sync temp credentials {}: {e}", tmp_path.display()))?;
    }
    fs::rename(&tmp_path, path).map_err(|e| {
        let _ = fs::remove_file(&tmp_path);
        format!("persist credentials {}: {e}", path.display())
    })
}

fn random_base64url(len: usize) -> Result<String, String> {
    let mut raw = vec![0u8; len];
    getrandom::fill(&mut raw).map_err(|e| format!("generate random token: {e}"))?;
    Ok(URL_SAFE_NO_PAD.encode(&raw))
}

pub fn pkce_s256_challenge(verifier: &str) -> String {
    let sum = digest(&SHA256, verifier.as_bytes());
    URL_SAFE_NO_PAD.encode(sum.as_ref())
}

#[derive(Debug, Clone)]
pub struct LoginOptions {
    pub issuer: String,
    pub proxy: Option<String>,
    pub originator: Option<String>,
    pub user_agent: Option<String>,
    pub installation_id: Option<String>,
    pub port: Option<u16>,
    pub no_browser: bool,
    pub allow_private: bool,
}

impl Default for LoginOptions {
    fn default() -> Self {
        Self {
            issuer: DEFAULT_ISSUER.to_string(),
            proxy: None,
            originator: None,
            user_agent: None,
            installation_id: None,
            port: None,
            no_browser: false,
            allow_private: false,
        }
    }
}

fn apply_token_response(
    base: Option<StoredAccount>,
    tr: TokenEndpointResponse,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let access_token = tr.access_token.trim().to_string();
    if access_token.is_empty() {
        return Err("token endpoint response did not include an access_token".to_string());
    }
    let mut acc = base.unwrap_or_default();
    acc.access_token = access_token;
    if !tr.refresh_token.trim().is_empty() {
        acc.refresh_token = tr.refresh_token.trim().to_string();
    }
    if !tr.id_token.trim().is_empty() {
        acc.id_token = tr.id_token.trim().to_string();
    }
    acc.expires_at = if tr.expires_in > 0 {
        unix_now_secs() + tr.expires_in
    } else {
        0
    };
    // Re-extract fresh email / account_id / plan_type from the newly issued tokens.
    acc.email.clear();
    acc.chatgpt_account_id.clear();
    acc.plan_type.clear();

    if let Some(ref inst) = opts.installation_id {
        let trimmed = inst.trim();
        if !trimmed.is_empty() {
            if !is_uuid_v4(trimmed) {
                return Err(format!(
                    "--installation-id {trimmed:?} must be a valid UUID v4"
                ));
            }
            acc.installation_id = trimmed.to_string();
        }
    }
    if let Some(ref orig) = opts.originator {
        if !orig.trim().is_empty() {
            acc.originator = orig.trim().to_string();
        }
    }
    if let Some(ref ua) = opts.user_agent {
        if !ua.trim().is_empty() {
            acc.user_agent = ua.trim().to_string();
        }
    }
    if let Some(ref prx) = opts.proxy {
        if !prx.trim().is_empty() {
            acc.proxy = prx.trim().to_string();
        }
    }
    let clean_issuer = opts.issuer.trim().trim_end_matches('/');
    if !clean_issuer.is_empty() && clean_issuer != DEFAULT_ISSUER {
        acc.issuer = clean_issuer.to_string();
    }
    acc.normalize(None)?;
    Ok(acc)
}

#[allow(clippy::too_many_arguments)]
async fn exchange_authorization_code(
    pool: &CodexHttpPool,
    issuer: &str,
    code: &str,
    verifier: &str,
    redirect_uri: &str,
    originator: &str,
    user_agent: &str,
    proxy: Option<String>,
    allow_private: bool,
) -> Result<TokenEndpointResponse, String> {
    let token_url = format!("{}/oauth/token", issuer.trim_end_matches('/'));
    let form_body = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("grant_type", "authorization_code")
        .append_pair("client_id", CODEX_CLIENT_ID)
        .append_pair("code", code)
        .append_pair("redirect_uri", redirect_uri)
        .append_pair("code_verifier", verifier)
        .finish();

    // Matches `codex-rs/login/src/oauth/client.rs`: raw form-encoded token exchange without `version` header.
    let spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: token_url,
        headers: vec![
            (
                "content-type".to_string(),
                "application/x-www-form-urlencoded".to_string(),
            ),
            ("accept".to_string(), "application/json".to_string()),
            ("originator".to_string(), originator.to_string()),
            ("user-agent".to_string(), user_agent.to_string()),
        ],
        proxy,
        allow_private,
        cookie_scope: Some("oauth-login".to_string()),
        ephemeral: true,
        ..Default::default()
    };
    let resp = pool.execute(&spec, Bytes::from(form_body)).await?;
    let status = resp.status();
    let bytes = read_decoded_body(resp).await?;
    if !status.is_success() {
        return Err(format!(
            "OAuth token exchange failed (HTTP {}): {}",
            status.as_u16(),
            String::from_utf8_lossy(&bytes)
        ));
    }
    serde_json::from_slice(&bytes).map_err(|e| format!("decode OAuth token response: {e}"))
}

type CallbackSenderSlot = Arc<std::sync::Mutex<Option<oneshot::Sender<Result<String, String>>>>>;

fn spawn_callback_listener(
    listener: TcpListener,
    tx_slot: CallbackSenderSlot,
    expected_state: String,
) {
    tokio::spawn(async move {
        loop {
            let Ok((tcp, _)) = listener.accept().await else {
                break;
            };
            let tx_inner = tx_slot.clone();
            let exp_state = expected_state.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req: Request<Incoming>| {
                    let tx_req = tx_inner.clone();
                    let exp = exp_state.clone();
                    async move {
                        if req.method() != Method::GET || req.uri().path() != "/auth/callback" {
                            let mut r = Response::new(Full::new(Bytes::from_static(b"Not Found")));
                            *r.status_mut() = StatusCode::NOT_FOUND;
                            return Ok::<_, std::convert::Infallible>(r);
                        }
                        let query = req.uri().query().unwrap_or_default();
                        let params: std::collections::HashMap<String, String> =
                            url::form_urlencoded::parse(query.as_bytes())
                                .into_owned()
                                .collect();
                        let got_state = params.get("state").map(String::as_str).unwrap_or_default();
                        if got_state != exp {
                            return Ok(html_callback_response(
                                StatusCode::BAD_REQUEST,
                                "State mismatch — please return to the terminal and try again.",
                            ));
                        }
                        if let Some(err_code) = params.get("error") {
                            let desc = params.get("error_description").cloned().unwrap_or_default();
                            if let Ok(mut guard) = tx_req.lock() {
                                if let Some(sender) = guard.take() {
                                    let _ = sender.send(Err(format!(
                                        "OAuth authorization refused ({err_code}): {desc}"
                                    )));
                                }
                            }
                            return Ok(html_callback_response(
                                StatusCode::BAD_REQUEST,
                                "Authorization was declined. You may close this tab.",
                            ));
                        }
                        let Some(code) = params.get("code").filter(|c| !c.trim().is_empty()) else {
                            return Ok(html_callback_response(
                                StatusCode::BAD_REQUEST,
                                "Missing authorization code.",
                            ));
                        };
                        if let Ok(mut guard) = tx_req.lock() {
                            if let Some(sender) = guard.take() {
                                let _ = sender.send(Ok(code.trim().to_string()));
                            }
                        }
                        Ok(html_callback_response(
                            StatusCode::OK,
                            "Codex authorization succeeded! You can close this window and return to your terminal.",
                        ))
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
            if tx_slot.lock().map(|g| g.is_none()).unwrap_or(true) {
                break;
            }
        }
    });
}

/// Binds the local PKCE callback server (`127.0.0.1:1455`, fallback `1457`) and
/// prepares the authorization URL with `redirect_uri`
/// `http://127.0.0.1:<port>/auth/callback`, matching `codex-rs` 0.172.0
/// `login/src/server.rs` (`bind_server`, `run_login_server`).
pub struct PreparedPkceLogin {
    pub authorize_url: String,
    pub callback_addr: SocketAddr,
    redirect_uri: String,
    pub(crate) verifier: String,
    rx: oneshot::Receiver<Result<String, String>>,
}

pub async fn prepare_browser_pkce_login(opts: &LoginOptions) -> Result<PreparedPkceLogin, String> {
    validate_optional_installation_id(opts.installation_id.as_deref())?;
    let verifier = random_base64url(64)?; // 64 random bytes -> 86 base64url chars (`oauth/pkce.rs`)
    let challenge = pkce_s256_challenge(&verifier);
    let state = random_base64url(32)?; // 32 random bytes (`login/src/server.rs`)

    let listener = match opts.port {
        Some(p) => TcpListener::bind(("127.0.0.1", p))
            .await
            .map_err(|e| format!("bind OAuth callback 127.0.0.1:{p}: {e}"))?,
        None => match TcpListener::bind(("127.0.0.1", DEFAULT_CALLBACK_PORT)).await {
            Ok(l) => l,
            Err(_) => TcpListener::bind(("127.0.0.1", FALLBACK_CALLBACK_PORT))
                .await
                .map_err(|e| {
                    format!(
                        "bind OAuth callback on 127.0.0.1:{DEFAULT_CALLBACK_PORT} or {FALLBACK_CALLBACK_PORT}: {e}"
                    )
                })?,
        },
    };
    let callback_addr = listener
        .local_addr()
        .map_err(|e| format!("read OAuth callback addr: {e}"))?;
    let redirect_uri = format!("http://127.0.0.1:{}/auth/callback", callback_addr.port());
    let originator = resolve_originator(opts.originator.as_deref());

    let mut auth_url = Url::parse(&format!(
        "{}/oauth/authorize",
        opts.issuer.trim_end_matches('/')
    ))
    .map_err(|e| format!("invalid issuer URL: {e}"))?;
    auth_url
        .query_pairs_mut()
        .append_pair("response_type", "code")
        .append_pair("client_id", CODEX_CLIENT_ID)
        .append_pair("redirect_uri", &redirect_uri)
        .append_pair("code_challenge", &challenge)
        .append_pair("code_challenge_method", "S256")
        .append_pair("state", &state)
        .append_pair("scope", CODEX_SCOPE)
        .append_pair("id_token_add_organizations", "true")
        .append_pair("codex_cli_simplified_flow", "true")
        .append_pair("originator", &originator);

    let (tx, rx) = oneshot::channel::<Result<String, String>>();
    let tx_slot = Arc::new(std::sync::Mutex::new(Some(tx)));

    spawn_callback_listener(listener, tx_slot, state);

    Ok(PreparedPkceLogin {
        authorize_url: auth_url.to_string(),
        callback_addr,
        redirect_uri,
        verifier,
        rx,
    })
}

impl PreparedPkceLogin {
    pub async fn wait_and_exchange(
        self,
        pool: &CodexHttpPool,
        existing: Option<StoredAccount>,
        opts: &LoginOptions,
    ) -> Result<StoredAccount, String> {
        let code = tokio::time::timeout(BROWSER_AUTH_TTL, self.rx)
            .await
            .map_err(|_| "timed out waiting 15m for browser OAuth callback".to_string())?
            .map_err(|_| "OAuth callback channel closed unexpectedly".to_string())??;

        let originator = resolve_originator(opts.originator.as_deref());
        let user_agent = resolve_user_agent(opts.user_agent.as_deref(), &originator);
        let tr = exchange_authorization_code(
            pool,
            &opts.issuer,
            &code,
            &self.verifier,
            &self.redirect_uri,
            &originator,
            &user_agent,
            opts.proxy.clone(),
            opts.allow_private,
        )
        .await?;
        apply_token_response(existing, tr, opts)
    }
}

fn html_callback_response(status: StatusCode, message: &str) -> Response<Full<Bytes>> {
    let page = format!(
        "<!doctype html><html><head><meta charset=\"utf-8\"><title>Sub2API Codex Auth</title>\
         <style>body{{font-family:system-ui,sans-serif;padding:3rem;max-width:36rem;margin:0 auto;line-height:1.5}}</style>\
         </head><body><h2>Sub2API Codex CLI</h2><p>{message}</p></body></html>"
    );
    let mut resp = Response::new(Full::new(Bytes::from(page)));
    *resp.status_mut() = status;
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        http::HeaderValue::from_static("text/html; charset=utf-8"),
    );
    resp
}

pub fn try_open_browser(url: &str) {
    #[cfg(windows)]
    {
        // Quote empty window title and escape `&` for `cmd /c start`.
        let escaped = url.replace('&', "^&");
        let _ = std::process::Command::new("cmd")
            .args(["/C", "start", "", &escaped])
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
    #[cfg(target_os = "macos")]
    {
        let _ = std::process::Command::new("open")
            .arg(url)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
    #[cfg(target_os = "linux")]
    {
        let _ = std::process::Command::new("xdg-open")
            .arg(url)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
}

/// Runs the official Codex Device Code login flow (`login/src/device_code_auth.rs`).
pub async fn login_device_code<F>(
    pool: &CodexHttpPool,
    existing: Option<StoredAccount>,
    opts: &LoginOptions,
    mut on_prompt: F,
) -> Result<StoredAccount, String>
where
    F: FnMut(&str, &str),
{
    validate_optional_installation_id(opts.installation_id.as_deref())?;
    let issuer = opts.issuer.trim_end_matches('/');
    let originator = resolve_originator(opts.originator.as_deref());
    let user_agent = resolve_user_agent(opts.user_agent.as_deref(), &originator);
    let device_headers = vec![
        ("content-type".to_string(), "application/json".to_string()),
        ("accept".to_string(), "application/json".to_string()),
        ("originator".to_string(), originator.clone()),
        ("user-agent".to_string(), user_agent.clone()),
    ];
    let start_spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("{issuer}/api/accounts/deviceauth/usercode"),
        headers: device_headers.clone(),
        proxy: opts.proxy.clone(),
        allow_private: opts.allow_private,
        cookie_scope: Some("oauth-device".to_string()),
        ephemeral: true,
        ..Default::default()
    };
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
    let mut interval_secs = match start_json.get("interval") {
        Some(serde_json::Value::Number(n)) => n.as_u64().unwrap_or(5),
        Some(serde_json::Value::String(s)) => s.trim().parse::<u64>().unwrap_or(5),
        _ => 5,
    }
    .clamp(1, 60);

    let verification_url = format!("{issuer}/codex/device");
    on_prompt(&verification_url, &user_code);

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
        let poll_spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: poll_url.clone(),
            headers: device_headers.clone(),
            proxy: opts.proxy.clone(),
            allow_private: opts.allow_private,
            cookie_scope: Some("oauth-device".to_string()),
            ephemeral: true,
            ..Default::default()
        };
        let resp = match pool
            .execute(&poll_spec, Bytes::from(poll_payload.clone()))
            .await
        {
            Ok(r) => r,
            Err(_) => continue,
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
            .trim();
        let code_verifier = approval
            .get("code_verifier")
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim();
        if auth_code.is_empty() || code_verifier.is_empty() {
            return Err(
                "device approval response missing authorization_code or code_verifier".to_string(),
            );
        }

        let redirect_uri = format!("{issuer}/deviceauth/callback");
        let tr = exchange_authorization_code(
            pool,
            issuer,
            auth_code,
            code_verifier,
            &redirect_uri,
            &originator,
            &user_agent,
            opts.proxy.clone(),
            opts.allow_private,
        )
        .await?;
        return apply_token_response(existing, tr, opts);
    }
}

/// Thread-safe local credential session with automatic proactive and 401 token
/// refresh matching `codex-rs/login/src/auth/manager.rs`.
pub struct AuthSession {
    account: Mutex<StoredAccount>,
    auth_file: Option<PathBuf>,
    pool: Arc<CodexHttpPool>,
    cli_issuer: Option<String>,
    cli_proxy: Option<String>,
    cli_originator: Option<String>,
    cli_user_agent: Option<String>,
    allow_private: bool,
}

impl AuthSession {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        account: StoredAccount,
        auth_file: Option<PathBuf>,
        pool: Arc<CodexHttpPool>,
        cli_issuer: Option<String>,
        cli_proxy: Option<String>,
        cli_originator: Option<String>,
        cli_user_agent: Option<String>,
        allow_private: bool,
    ) -> Self {
        Self {
            account: Mutex::new(account),
            auth_file,
            pool,
            cli_issuer,
            cli_proxy,
            cli_originator,
            cli_user_agent,
            allow_private,
        }
    }

    pub fn pool(&self) -> &Arc<CodexHttpPool> {
        &self.pool
    }

    pub fn allow_private(&self) -> bool {
        self.allow_private
    }

    pub fn cli_originator(&self) -> Option<&str> {
        self.cli_originator.as_deref()
    }

    pub fn cli_user_agent(&self) -> Option<&str> {
        self.cli_user_agent.as_deref()
    }

    pub fn cli_proxy(&self) -> Option<&str> {
        self.cli_proxy.as_deref()
    }

    /// Returns a valid `StoredAccount`, refreshing via JSON `POST /oauth/token`
    /// when `force_reason` is `Some(...)` (e.g. `"unauthorized_recovery"`) or
    /// when within 300s of `expires_at` (`"proactive_expiry"`).
    pub async fn valid_account(&self, force_reason: Option<&str>) -> Result<StoredAccount, String> {
        let mut guard = self.account.lock().await;
        let now = unix_now_secs();
        let needs_proactive = guard.expires_at > 0
            && now + PROACTIVE_REFRESH_WINDOW_SECS >= guard.expires_at
            && !guard.refresh_token.is_empty();

        let reason = match force_reason {
            Some(r) => {
                if guard.refresh_token.is_empty() {
                    return Err(
                        "upstream returned 401 and stored credentials have no refresh_token"
                            .to_string(),
                    );
                }
                Some(r)
            }
            None if needs_proactive => Some("proactive_expiry"),
            None => None,
        };

        if let Some(refresh_reason) = reason {
            match self.refresh_locked(&mut guard, refresh_reason).await {
                Ok(()) => {}
                Err(err) if force_reason.is_some() || now >= guard.expires_at => {
                    return Err(err);
                }
                Err(_) => {
                    // Proactive refresh failed while current access_token has not yet expired; proceed with existing token.
                }
            }
        }
        Ok(guard.clone())
    }

    async fn refresh_locked(
        &self,
        acc: &mut StoredAccount,
        refresh_reason: &str,
    ) -> Result<(), String> {
        let issuer = acc.effective_issuer(self.cli_issuer.as_deref());
        let originator = acc.effective_originator(self.cli_originator.as_deref());
        let user_agent = acc.effective_user_agent(self.cli_user_agent.as_deref(), &originator);
        let proxy = acc.effective_proxy(self.cli_proxy.as_deref());

        // `BTreeMap` guarantees lexicographical JSON key order matching `codex-rs/login/src/oauth/client.rs`.
        let mut payload = BTreeMap::new();
        payload.insert("client_id", CODEX_CLIENT_ID);
        payload.insert("grant_type", "refresh_token");
        payload.insert("refresh_reason", refresh_reason);
        payload.insert("refresh_token", acc.refresh_token.as_str());
        let body_bytes =
            serde_json::to_vec(&payload).map_err(|e| format!("encode refresh JSON: {e}"))?;

        let spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("{issuer}/oauth/token"),
            headers: vec![
                ("content-type".to_string(), "application/json".to_string()),
                ("accept".to_string(), "application/json".to_string()),
                ("originator".to_string(), originator),
                ("user-agent".to_string(), user_agent),
            ],
            proxy,
            allow_private: self.allow_private,
            cookie_scope: Some(acc.cookie_scope()),
            ..Default::default()
        };

        let resp = self.pool.execute(&spec, Bytes::from(body_bytes)).await?;
        let status = resp.status();
        let bytes = read_decoded_body(resp).await?;
        if !status.is_success() {
            return Err(format!(
                "token refresh failed (HTTP {}): {}",
                status.as_u16(),
                String::from_utf8_lossy(&bytes)
            ));
        }
        let tr: TokenEndpointResponse =
            serde_json::from_slice(&bytes).map_err(|e| format!("parse refresh token JSON: {e}"))?;
        let new_at = tr.access_token.trim();
        if new_at.is_empty() {
            return Err("refresh response missing access_token".to_string());
        }
        acc.access_token = new_at.to_string();
        if !tr.refresh_token.trim().is_empty() {
            acc.refresh_token = tr.refresh_token.trim().to_string();
        }
        if !tr.id_token.trim().is_empty() {
            acc.id_token = tr.id_token.trim().to_string();
        }
        acc.expires_at = if tr.expires_in > 0 {
            unix_now_secs() + tr.expires_in
        } else {
            0
        };
        let parent = self.auth_file.as_deref().and_then(Path::parent);
        acc.normalize(parent)?;
        if let Some(ref path) = self.auth_file {
            save_account_to_file(path, acc)?;
        }
        Ok(())
    }

    pub async fn revoke(&self) -> Result<(), String> {
        let acc = self.account.lock().await.clone();
        let (tok, hint, with_client_id) = if !acc.refresh_token.is_empty() {
            (acc.refresh_token.as_str(), "refresh_token", true)
        } else if !acc.access_token.is_empty() {
            (acc.access_token.as_str(), "access_token", false)
        } else {
            return Ok(());
        };
        let issuer = acc.effective_issuer(self.cli_issuer.as_deref());
        let originator = acc.effective_originator(self.cli_originator.as_deref());
        let user_agent = acc.effective_user_agent(self.cli_user_agent.as_deref(), &originator);
        let proxy = acc.effective_proxy(self.cli_proxy.as_deref());

        let body = if with_client_id {
            serde_json::json!({
                "token": tok,
                "token_type_hint": hint,
                "client_id": CODEX_CLIENT_ID,
            })
        } else {
            serde_json::json!({
                "token": tok,
                "token_type_hint": hint,
            })
        };
        let spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("{issuer}/oauth/revoke"),
            headers: vec![
                ("content-type".to_string(), "application/json".to_string()),
                ("originator".to_string(), originator),
                ("user-agent".to_string(), user_agent),
            ],
            proxy,
            allow_private: self.allow_private,
            cookie_scope: Some(acc.cookie_scope()),
            ..Default::default()
        };
        let _ = self
            .pool
            .execute(&spec, Bytes::from(body.to_string()))
            .await?;
        Ok(())
    }
}

pub fn mask_secret(s: &str) -> String {
    let trimmed = s.trim();
    if trimmed.is_empty() {
        return "(none)".to_string();
    }
    if trimmed.len() <= 10 {
        return "******".to_string();
    }
    format!("{}...****", &trimmed[..6])
}
