use std::collections::BTreeMap;
use std::env;
use std::fs;
use std::io::Write;
use std::net::SocketAddr;
use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use aws_lc_rs::digest::{digest, SHA256};
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use http::{header, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full};
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tokio::net::TcpListener;
use tokio::sync::{oneshot, Mutex};
use url::Url;

use crate::account_scope::hex_encode;
use crate::env_info::{
    resolve_client_identifier, resolve_client_version, resolve_user_agent, DEFAULT_OAUTH_REFERRER,
};
use crate::http_client::{GrokHttpPool, HttpRequestSpec};
use crate::response_body::read_decoded;
use crate::wire::{
    derive_agent_id_v5, new_agent_id_v5, parse_standard_uuid, DEFAULT_API_BASE_URL,
    DEFAULT_CLI_BASE_URL,
};

pub const DEFAULT_ISSUER: &str = "https://auth.x.ai";
pub const ACCOUNTS_BASE_URL: &str = "https://accounts.x.ai";
pub const GROK_CLIENT_ID: &str = "b1a00492-073a-47ea-816f-4c329264a828";
pub const GROK_DEFAULT_SCOPE: &str = "openid profile email offline_access grok-cli:access api:access conversations:read conversations:write workspaces:read workspaces:write";
pub const GROK_TEAM_SCOPE: &str = "profile offline_access grok-cli:access api:access team:read conversations:read conversations:write workspaces:read workspaces:write";
pub const DEFAULT_CALLBACK_PORT: u16 = 56121;
pub const AUTH_FILE_ENV: &str = "SUB2API_GROK_AUTH_FILE";
/// Overrides the agent ID, as in the official client.
pub const AGENT_ID_ENV: &str = "GROK_AGENT_ID";
pub const API_KEY_SCOPE_KEY: &str = "xai::api_key";

const PROACTIVE_REFRESH_WINDOW_SECS: i64 = 300;
const DEVICE_AUTH_TTL: Duration = Duration::from_secs(15 * 60);
const BROWSER_AUTH_TTL: Duration = Duration::from_secs(10 * 60);
const SSO_DEFAULT_UA: &str =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36";

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct StoredAccount {
    /// `"oidc"` (OAuth PKCE / Device / SSO-converted) or `"api_key"`.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub auth_mode: String,
    #[serde(default)]
    pub access_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub refresh_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id_token: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub api_key: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub user_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub email: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub principal_type: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub principal_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub team_id: String,
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub expires_at: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub issuer: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub client_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub base_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub client_version: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub client_identifier: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub user_agent: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy: String,
}

fn is_zero_i64(v: &i64) -> bool {
    *v <= 0
}

#[derive(Debug, Default)]
struct JwtClaims {
    sub: String,
    email: String,
    principal_type: String,
    principal_id: String,
    team_id: String,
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
    pub fn is_oauth(&self) -> bool {
        !self.auth_mode.eq_ignore_ascii_case("api_key")
            && (self.api_key.trim().is_empty() || !self.refresh_token.trim().is_empty())
    }

    pub fn effective_token(&self) -> &str {
        if !self.access_token.trim().is_empty() {
            self.access_token.trim()
        } else {
            self.api_key.trim()
        }
    }

    pub fn effective_base_url(&self, cli_override: Option<&str>) -> String {
        if let Some(u) = cli_override.map(str::trim).filter(|s| !s.is_empty()) {
            return u.trim_end_matches('/').to_string();
        }
        if !self.base_url.trim().is_empty() {
            return self.base_url.trim().trim_end_matches('/').to_string();
        }
        if self.is_oauth() {
            DEFAULT_CLI_BASE_URL.to_string()
        } else {
            DEFAULT_API_BASE_URL.to_string()
        }
    }

    pub fn user_id_opt(&self) -> Option<&str> {
        let s = self.user_id.trim();
        if s.is_empty() {
            None
        } else {
            Some(s)
        }
    }

    pub fn account_scope(&self) -> String {
        if !self.user_id.trim().is_empty() {
            return format!("user:{}", self.user_id.trim());
        }
        if !self.principal_id.trim().is_empty() {
            return format!("principal:{}", self.principal_id.trim());
        }
        if !self.email.trim().is_empty() {
            return format!("email:{}", self.email.trim().to_ascii_lowercase());
        }
        let tok = self.effective_token();
        if !tok.is_empty() {
            let d = digest(&SHA256, tok.as_bytes());
            return format!("auth:{}", hex_encode(&d.as_ref()[..12]));
        }
        "default".to_string()
    }

    pub fn normalize(&mut self) {
        self.auth_mode = self.auth_mode.trim().to_string();
        self.access_token = self.access_token.trim().to_string();
        self.refresh_token = self.refresh_token.trim().to_string();
        self.id_token = self.id_token.trim().to_string();
        self.api_key = self.api_key.trim().to_string();
        self.user_id = self.user_id.trim().to_string();
        self.email = self.email.trim().to_string();
        self.principal_type = self.principal_type.trim().to_string();
        self.principal_id = self.principal_id.trim().to_string();
        self.team_id = self.team_id.trim().to_string();
        self.issuer = self.issuer.trim().trim_end_matches('/').to_string();
        self.client_id = self.client_id.trim().to_string();
        self.base_url = self.base_url.trim().trim_end_matches('/').to_string();
        self.client_version = self.client_version.trim().to_string();
        self.client_identifier = self.client_identifier.trim().to_string();
        self.user_agent = self.user_agent.trim().to_string();
        self.proxy = self.proxy.trim().to_string();

        if self.access_token.is_empty() && !self.api_key.is_empty() {
            self.access_token = self.api_key.clone();
            if self.auth_mode.is_empty() {
                self.auth_mode = "api_key".to_string();
            }
        }
        if self.auth_mode.is_empty() {
            self.auth_mode = "oidc".to_string();
        }
        if self.issuer.is_empty() && self.is_oauth() {
            self.issuer = DEFAULT_ISSUER.to_string();
        }
        if self.client_id.is_empty() && self.is_oauth() {
            self.client_id = GROK_CLIENT_ID.to_string();
        }

        let id_claims = parse_jwt_claims(&self.id_token);
        let at_claims = parse_jwt_claims(&self.access_token);
        if self.user_id.is_empty() {
            self.user_id = if !id_claims.sub.is_empty() {
                id_claims.sub
            } else {
                at_claims.sub
            };
        }
        if self.email.is_empty() {
            self.email = if !id_claims.email.is_empty() {
                id_claims.email
            } else {
                at_claims.email
            };
        }
        if self.principal_type.is_empty() {
            self.principal_type = if !at_claims.principal_type.is_empty() {
                at_claims.principal_type
            } else {
                id_claims.principal_type
            };
        }
        if self.principal_id.is_empty() {
            self.principal_id = if !at_claims.principal_id.is_empty() {
                at_claims.principal_id
            } else {
                id_claims.principal_id
            };
        }
        if self.team_id.is_empty() {
            self.team_id = if !at_claims.team_id.is_empty() {
                at_claims.team_id
            } else {
                id_claims.team_id
            };
        }
        if self.expires_at <= 0 {
            self.expires_at = if at_claims.exp > 0 {
                at_claims.exp
            } else {
                id_claims.exp
            };
        }
    }
}

fn parse_jwt_claims(token: &str) -> JwtClaims {
    let mut parts = token.split('.');
    let Some(_) = parts.next() else {
        return JwtClaims::default();
    };
    let Some(payload_b64) = parts.next() else {
        return JwtClaims::default();
    };
    let Ok(bytes) = URL_SAFE_NO_PAD.decode(payload_b64) else {
        return JwtClaims::default();
    };
    let Ok(val) = serde_json::from_slice::<Value>(&bytes) else {
        return JwtClaims::default();
    };
    let get_str = |keys: &[&str]| -> String {
        for k in keys {
            if let Some(s) = val.get(*k).and_then(Value::as_str) {
                let t = s.trim();
                if !t.is_empty() {
                    return t.to_string();
                }
            }
        }
        String::new()
    };
    JwtClaims {
        sub: get_str(&["sub", "user_id"]),
        email: get_str(&["email"]),
        principal_type: get_str(&["principal_type", "principalType"]),
        principal_id: get_str(&["principal_id", "principalId"]),
        team_id: get_str(&["team_id", "teamId"]),
        exp: val.get("exp").and_then(Value::as_i64).unwrap_or(0),
    }
}

pub fn now_unix() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0)
}

pub fn mask_secret(s: &str) -> String {
    let trimmed = s.trim();
    if trimmed.is_empty() {
        return "<empty>".to_string();
    }
    if trimmed.len() <= 10 {
        return "******".to_string();
    }
    format!("{}...{}", &trimmed[..4], &trimmed[trimmed.len() - 4..])
}

pub fn resolve_auth_file_path(
    explicit: Option<&str>,
    profile: Option<&str>,
    for_write: bool,
) -> Result<PathBuf, String> {
    if let Some(p) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        return Ok(PathBuf::from(p));
    }
    if let Ok(env_p) = env::var(AUTH_FILE_ENV) {
        let trimmed = env_p.trim();
        if !trimmed.is_empty() {
            return Ok(PathBuf::from(trimmed));
        }
    }
    let home = home_dir().ok_or_else(|| "cannot determine home directory".to_string())?;
    if let Some(prof) = profile.map(str::trim).filter(|s| !s.is_empty()) {
        if !prof
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
        {
            return Err(format!("invalid profile name {prof:?}"));
        }
        return Ok(home
            .join(".sub2api-grok")
            .join("profiles")
            .join(format!("{prof}.json")));
    }
    let own = home.join(".sub2api-grok").join("auth.json");
    if !for_write && !own.exists() {
        let official = home.join(".grok").join("auth.json");
        if official.exists() {
            return Ok(official);
        }
    }
    Ok(own)
}

fn home_dir() -> Option<PathBuf> {
    if let Ok(h) = env::var("HOME") {
        if !h.trim().is_empty() {
            return Some(PathBuf::from(h));
        }
    }
    if let Ok(h) = env::var("USERPROFILE") {
        if !h.trim().is_empty() {
            return Some(PathBuf::from(h));
        }
    }
    None
}

/// Loads either a flat `StoredAccount` JSON (`~/.sub2api-grok/auth.json` or
/// `sub2api` credentials JSON) OR an official `~/.grok/auth.json` scope-keyed
/// map (`{"https://auth.x.ai::b1a00492-...": {"key": "...", ...}}`).
pub fn load_account_from_json_str(raw: &str) -> Result<StoredAccount, String> {
    let val: Value =
        serde_json::from_str(raw).map_err(|e| format!("parse credentials JSON: {e}"))?;
    if let Some(obj) = val.as_object() {
        if obj.contains_key("access_token") || obj.contains_key("api_key") {
            let mut acc: StoredAccount =
                serde_json::from_value(val).map_err(|e| format!("decode credentials: {e}"))?;
            acc.normalize();
            return Ok(acc);
        }
        // Official `~/.grok/auth.json` scope map.
        let default_scope_key = format!("{DEFAULT_ISSUER}::{GROK_CLIENT_ID}");
        let picked = obj
            .get(&default_scope_key)
            .or_else(|| obj.get(API_KEY_SCOPE_KEY))
            .or_else(|| obj.values().next());
        if let Some(entry) = picked {
            let mut acc = StoredAccount {
                auth_mode: entry
                    .get("auth_mode")
                    .and_then(Value::as_str)
                    .unwrap_or("oidc")
                    .to_string(),
                access_token: entry
                    .get("key")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                refresh_token: entry
                    .get("refresh_token")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                user_id: entry
                    .get("user_id")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                email: entry
                    .get("email")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                principal_type: entry
                    .get("principal_type")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                principal_id: entry
                    .get("principal_id")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                team_id: entry
                    .get("team_id")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string(),
                issuer: entry
                    .get("oidc_issuer")
                    .and_then(Value::as_str)
                    .unwrap_or(DEFAULT_ISSUER)
                    .to_string(),
                client_id: entry
                    .get("oidc_client_id")
                    .and_then(Value::as_str)
                    .unwrap_or(GROK_CLIENT_ID)
                    .to_string(),
                ..Default::default()
            };
            if acc.auth_mode.eq_ignore_ascii_case("api_key") {
                acc.api_key = acc.access_token.clone();
            }
            acc.normalize();
            return Ok(acc);
        }
    }
    Err("credentials JSON does not contain access_token, api_key, or official ~/.grok/auth.json entry".to_string())
}

pub fn load_account_from_file(path: &Path) -> Result<StoredAccount, String> {
    let raw =
        fs::read_to_string(path).map_err(|e| format!("read auth file {}: {e}", path.display()))?;
    load_account_from_json_str(&raw)
}

fn is_official_grok_auth_path(path: &Path) -> bool {
    path.file_name().and_then(|s| s.to_str()) == Some("auth.json")
        && path
            .parent()
            .and_then(|p| p.file_name())
            .and_then(|s| s.to_str())
            == Some(".grok")
}

fn encode_account_for_path(path: &Path, acc: &StoredAccount) -> Result<Vec<u8>, String> {
    let existing_scope_map = if path.exists() {
        fs::read_to_string(path)
            .ok()
            .and_then(|raw| serde_json::from_str::<Value>(&raw).ok())
            .and_then(|val| match val {
                Value::Object(map)
                    if !map.contains_key("access_token") && !map.contains_key("api_key") =>
                {
                    Some(map)
                }
                _ => None,
            })
    } else if is_official_grok_auth_path(path) {
        Some(serde_json::Map::new())
    } else {
        None
    };

    if let Some(mut root) = existing_scope_map {
        let issuer = if acc.issuer.trim().is_empty() {
            DEFAULT_ISSUER
        } else {
            acc.issuer.trim()
        };
        let client_id = if acc.client_id.trim().is_empty() {
            GROK_CLIENT_ID
        } else {
            acc.client_id.trim()
        };
        let scope_key = if acc.is_oauth() {
            format!("{issuer}::{client_id}")
        } else {
            API_KEY_SCOPE_KEY.to_string()
        };
        let mut entry = root
            .remove(&scope_key)
            .and_then(|v| match v {
                Value::Object(m) => Some(m),
                _ => None,
            })
            .unwrap_or_default();

        entry.insert(
            "key".to_string(),
            Value::String(acc.effective_token().to_string()),
        );
        entry.insert(
            "auth_mode".to_string(),
            Value::String(if acc.is_oauth() { "oidc" } else { "api_key" }.to_string()),
        );
        for (k, v) in [
            ("refresh_token", acc.refresh_token.as_str()),
            ("user_id", acc.user_id.as_str()),
            ("email", acc.email.as_str()),
            ("principal_type", acc.principal_type.as_str()),
            ("principal_id", acc.principal_id.as_str()),
            ("team_id", acc.team_id.as_str()),
        ] {
            if !v.trim().is_empty() {
                entry.insert(k.to_string(), Value::String(v.trim().to_string()));
            }
        }
        if acc.is_oauth() {
            entry.insert("oidc_issuer".to_string(), Value::String(issuer.to_string()));
            entry.insert(
                "oidc_client_id".to_string(),
                Value::String(client_id.to_string()),
            );
        }
        root.insert(scope_key, Value::Object(entry));
        return serde_json::to_vec_pretty(&Value::Object(root))
            .map_err(|e| format!("encode official auth json: {e}"));
    }

    serde_json::to_vec_pretty(acc).map_err(|e| format!("encode auth json: {e}"))
}

pub fn save_account_to_file(path: &Path, acc: &StoredAccount) -> Result<(), String> {
    write_private_file(path, &encode_account_for_path(path, acc)?)
}

/// The agent ID file of an auth file: `agent_id` next to `auth.json`, as in the official
/// `~/.grok`, and `<profile>.agent_id` next to any other name.
fn agent_id_path(auth_file: &Path) -> PathBuf {
    if auth_file.file_name().is_some_and(|n| n == "auth.json") {
        auth_file.with_file_name("agent_id")
    } else {
        auth_file.with_extension("agent_id")
    }
}

/// Returns the agent ID saved for `auth_file`, or creates and saves one. Without a file to
/// keep it in, the ID is derived from the account so that it is the same in every run.
fn resolve_or_create_agent_id(auth_file: Option<&Path>, account_scope: &str) -> String {
    let derived = || derive_agent_id_v5(format!("sub2api-grok-agent:{account_scope}").as_bytes());
    let Some(path) = auth_file.map(agent_id_path) else {
        return derived();
    };
    let saved = fs::read_to_string(&path).ok();
    if let Some(id) = saved.as_deref().and_then(parse_standard_uuid) {
        return id;
    }
    let id = new_agent_id_v5();
    match write_private_file(&path, id.as_bytes()) {
        Ok(()) => id,
        Err(err) => {
            eprintln!("sub2api-grok-cli: warning: cannot save the agent ID: {err}");
            derived()
        }
    }
}

/// Atomically writes a file that only its owner can read.
fn write_private_file(path: &Path, data: &[u8]) -> Result<(), String> {
    let parent = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    #[cfg(unix)]
    let parent_existed = parent.exists();
    fs::create_dir_all(parent).map_err(|e| format!("create dir {}: {e}", parent.display()))?;
    #[cfg(unix)]
    if !parent_existed {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(parent, fs::Permissions::from_mode(0o700));
    }

    let tmp_name = format!(
        ".{}.tmp.{}",
        path.file_name().and_then(|s| s.to_str()).unwrap_or("file"),
        std::process::id()
    );
    let tmp = parent.join(tmp_name);
    {
        let mut opts = fs::OpenOptions::new();
        opts.write(true).create(true).truncate(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        let mut f = opts
            .open(&tmp)
            .map_err(|e| format!("create temp file for {}: {e}", path.display()))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = f.set_permissions(fs::Permissions::from_mode(0o600));
        }
        f.write_all(data)
            .map_err(|e| format!("write temp file for {}: {e}", path.display()))?;
        f.sync_all()
            .map_err(|e| format!("sync temp file for {}: {e}", path.display()))?;
    }
    fs::rename(&tmp, path).map_err(|e| {
        let _ = fs::remove_file(&tmp);
        format!("replace {}: {e}", path.display())
    })
}

pub struct AuthSession {
    account: Mutex<StoredAccount>,
    file_path: Option<PathBuf>,
    agent_id: OnceLock<String>,
    pool: Arc<GrokHttpPool>,
    issuer_override: Option<String>,
    proxy_override: Option<String>,
    client_version_override: Option<String>,
    client_identifier_override: Option<String>,
    user_agent_override: Option<String>,
    allow_private: bool,
}

impl AuthSession {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        account: StoredAccount,
        file_path: Option<PathBuf>,
        pool: Arc<GrokHttpPool>,
        issuer_override: Option<String>,
        proxy_override: Option<String>,
        client_version_override: Option<String>,
        client_identifier_override: Option<String>,
        user_agent_override: Option<String>,
        allow_private: bool,
    ) -> Self {
        Self {
            account: Mutex::new(account),
            file_path,
            agent_id: OnceLock::new(),
            pool,
            issuer_override,
            proxy_override,
            client_version_override,
            client_identifier_override,
            user_agent_override,
            allow_private,
        }
    }

    /// The `x-grok-agent-id` of this login; stable across runs.
    pub fn agent_id(&self, snap: &StoredAccount) -> &str {
        self.agent_id.get_or_init(|| {
            env::var(AGENT_ID_ENV)
                .ok()
                .map(|id| id.trim().to_string())
                .filter(|id| !id.is_empty())
                .unwrap_or_else(|| {
                    resolve_or_create_agent_id(self.file_path.as_deref(), &snap.account_scope())
                })
        })
    }

    pub fn pool(&self) -> &Arc<GrokHttpPool> {
        &self.pool
    }

    pub fn allow_private(&self) -> bool {
        self.allow_private
    }

    pub fn effective_client_version<'a>(&'a self, snap: &'a StoredAccount) -> Option<&'a str> {
        self.client_version_override
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .or_else(|| (!snap.client_version.is_empty()).then_some(snap.client_version.as_str()))
    }

    pub fn effective_client_identifier<'a>(&'a self, snap: &'a StoredAccount) -> Option<&'a str> {
        self.client_identifier_override
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .or_else(|| {
                (!snap.client_identifier.is_empty()).then_some(snap.client_identifier.as_str())
            })
    }

    pub fn effective_user_agent<'a>(&'a self, snap: &'a StoredAccount) -> Option<&'a str> {
        self.user_agent_override
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .or_else(|| (!snap.user_agent.is_empty()).then_some(snap.user_agent.as_str()))
    }

    pub fn effective_proxy(&self, snap: &StoredAccount) -> Option<String> {
        self.proxy_override
            .as_deref()
            .or(if snap.proxy.is_empty() {
                None
            } else {
                Some(snap.proxy.as_str())
            })
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
    }

    pub async fn snapshot(&self) -> StoredAccount {
        self.account.lock().await.clone()
    }

    pub async fn ensure_fresh_snapshot(&self) -> Result<StoredAccount, String> {
        let mut guard = self.account.lock().await;
        let now = now_unix();
        if guard.is_oauth()
            && !guard.refresh_token.is_empty()
            && guard.expires_at > 0
            && guard.expires_at <= now + PROACTIVE_REFRESH_WINDOW_SECS
        {
            if let Err(err) = self.refresh_locked(&mut guard).await {
                if now >= guard.expires_at || guard.effective_token().is_empty() {
                    return Err(err);
                }
                // Proactive refresh failed while existing token is still unexpired (`now < expires_at`); degrade to existing token.
            }
        }
        Ok(guard.clone())
    }

    pub async fn force_refresh(&self) -> Result<StoredAccount, String> {
        let mut guard = self.account.lock().await;
        if !guard.is_oauth() || guard.refresh_token.is_empty() {
            return Err("account has no refresh_token".to_string());
        }
        self.refresh_locked(&mut guard).await?;
        Ok(guard.clone())
    }

    async fn refresh_locked(&self, acc: &mut StoredAccount) -> Result<(), String> {
        refresh_account_tokens(
            &self.pool,
            acc,
            self.issuer_override.as_deref(),
            self.effective_proxy(acc),
            self.effective_client_version(acc).map(ToString::to_string),
            self.effective_client_identifier(acc)
                .map(ToString::to_string),
            self.effective_user_agent(acc).map(ToString::to_string),
            self.allow_private,
        )
        .await?;
        if let Some(ref path) = self.file_path {
            let _ = save_account_to_file(path, acc);
        }
        Ok(())
    }
}

pub fn oauth_client_headers(
    client_version: Option<&str>,
    client_identifier: Option<&str>,
    user_agent: Option<&str>,
    surface: Option<&str>,
) -> Vec<(String, String)> {
    let ver = resolve_client_version(client_version);
    let ident = resolve_client_identifier(client_identifier);
    let ua = resolve_user_agent(user_agent, &ident, &ver);
    let mut headers = vec![
        ("Accept".to_string(), "application/json".to_string()),
        ("User-Agent".to_string(), ua),
        ("x-grok-client-version".to_string(), ver),
        ("x-grok-client-identifier".to_string(), ident),
    ];
    if let Some(s) = surface {
        headers.push(("x-grok-client-surface".to_string(), s.to_string()));
    }
    headers
}

#[allow(clippy::too_many_arguments)]
pub async fn refresh_account_tokens(
    pool: &GrokHttpPool,
    acc: &mut StoredAccount,
    issuer_override: Option<&str>,
    proxy: Option<String>,
    client_version: Option<String>,
    client_identifier: Option<String>,
    user_agent: Option<String>,
    allow_private: bool,
) -> Result<(), String> {
    let fallback_issuer = if acc.issuer.is_empty() {
        DEFAULT_ISSUER
    } else {
        acc.issuer.as_str()
    };
    let issuer = issuer_override
        .filter(|s| !s.trim().is_empty())
        .unwrap_or(fallback_issuer)
        .trim_end_matches('/');
    let client_id = if acc.client_id.is_empty() {
        GROK_CLIENT_ID
    } else {
        acc.client_id.as_str()
    };
    let token_url = format!("{issuer}/oauth2/token");
    let form = {
        let mut form_ser = url::form_urlencoded::Serializer::new(String::new());
        form_ser
            .append_pair("grant_type", "refresh_token")
            .append_pair("client_id", client_id)
            .append_pair("refresh_token", &acc.refresh_token);
        if !acc.principal_type.trim().is_empty() {
            form_ser.append_pair("principal_type", acc.principal_type.trim());
        }
        if !acc.principal_id.trim().is_empty() {
            form_ser.append_pair("principal_id", acc.principal_id.trim());
        }
        form_ser.finish()
    };

    let eff_ver = client_version
        .as_deref()
        .filter(|s| !s.trim().is_empty())
        .or_else(|| (!acc.client_version.is_empty()).then_some(acc.client_version.as_str()));
    let eff_ident = client_identifier
        .as_deref()
        .filter(|s| !s.trim().is_empty())
        .or_else(|| (!acc.client_identifier.is_empty()).then_some(acc.client_identifier.as_str()));
    let eff_ua = user_agent
        .as_deref()
        .filter(|s| !s.trim().is_empty())
        .or_else(|| (!acc.user_agent.is_empty()).then_some(acc.user_agent.as_str()));

    let mut headers = vec![(
        "Content-Type".to_string(),
        "application/x-www-form-urlencoded".to_string(),
    )];
    headers.extend(oauth_client_headers(eff_ver, eff_ident, eff_ua, None));

    let spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: token_url,
        headers,
        proxy,
        follow_redirects: false,
        allow_private,
        compress_zstd: false,
        force_http1: false,
        cookie_scope: Some(acc.account_scope()),
        ..Default::default()
    };

    let resp = pool.execute(&spec, Bytes::from(form)).await?;
    let status = resp.status();
    let body = read_decoded(resp)
        .await
        .map_err(|e| format!("read refresh response: {e}"))?;
    if !status.is_success() {
        let text = String::from_utf8_lossy(&body);
        return Err(format!(
            "refresh token failed (HTTP {}): {}",
            status.as_u16(),
            text
        ));
    }
    let parsed: TokenEndpointResponse =
        serde_json::from_slice(&body).map_err(|e| format!("parse refresh json: {e}"))?;
    if parsed.access_token.trim().is_empty() {
        return Err("refresh response missing access_token".to_string());
    }
    acc.access_token = parsed.access_token.trim().to_string();
    if !parsed.refresh_token.trim().is_empty() {
        acc.refresh_token = parsed.refresh_token.trim().to_string();
    }
    if !parsed.id_token.trim().is_empty() {
        acc.id_token = parsed.id_token.trim().to_string();
    }
    if parsed.expires_in > 0 {
        acc.expires_at = now_unix() + parsed.expires_in;
    } else {
        acc.expires_at = 0;
    }
    acc.normalize();
    Ok(())
}

#[derive(Default, Clone)]
pub struct LoginOptions {
    pub issuer: String,
    pub client_id: String,
    pub proxy: Option<String>,
    pub client_version: Option<String>,
    pub client_identifier: Option<String>,
    pub user_agent: Option<String>,
    pub allow_private: bool,
    pub team: bool,
    pub port: u16,
    pub no_browser: bool,
}

fn random_base64url(len: usize) -> Result<String, String> {
    let mut buf = vec![0u8; len];
    getrandom::fill(&mut buf).map_err(|e| format!("getrandom: {e}"))?;
    Ok(URL_SAFE_NO_PAD.encode(buf))
}

fn pkce_challenge(verifier: &str) -> String {
    let d = digest(&SHA256, verifier.as_bytes());
    URL_SAFE_NO_PAD.encode(d.as_ref())
}

pub fn try_open_browser(url: &str) {
    #[cfg(windows)]
    {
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
    #[cfg(all(unix, not(target_os = "macos")))]
    {
        let _ = std::process::Command::new("xdg-open")
            .arg(url)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
}

fn ephemeral_form_post_spec(
    url: String,
    mut extra_headers: Vec<(String, String)>,
    proxy: Option<String>,
    allow_private: bool,
    follow_redirects: bool,
) -> HttpRequestSpec {
    let mut headers = Vec::with_capacity(1 + extra_headers.len());
    headers.push((
        "Content-Type".to_string(),
        "application/x-www-form-urlencoded".to_string(),
    ));
    headers.append(&mut extra_headers);
    HttpRequestSpec {
        method: "POST".to_string(),
        url,
        headers,
        proxy,
        follow_redirects,
        allow_private,
        ephemeral: true,
        ..Default::default()
    }
}

fn callback_cors_response(
    status: StatusCode,
    content_type: Option<&str>,
    req_origin: Option<&str>,
    issuer_origin: &str,
    body: &'static str,
) -> Response<Full<Bytes>> {
    let allow_origin = match req_origin.map(str::trim).filter(|s| !s.is_empty()) {
        Some(o)
            if o.eq_ignore_ascii_case(ACCOUNTS_BASE_URL)
                || o.eq_ignore_ascii_case(DEFAULT_ISSUER)
                || o.eq_ignore_ascii_case(issuer_origin) =>
        {
            o
        }
        _ => ACCOUNTS_BASE_URL,
    };
    let mut builder = Response::builder()
        .status(status)
        .header(header::ACCESS_CONTROL_ALLOW_ORIGIN, allow_origin)
        .header(header::ACCESS_CONTROL_ALLOW_METHODS, "GET, POST, OPTIONS")
        .header(
            header::ACCESS_CONTROL_ALLOW_HEADERS,
            "Content-Type, Authorization",
        )
        .header("access-control-allow-private-network", "true")
        .header(header::VARY, "Origin");
    if let Some(ct) = content_type {
        builder = builder.header(header::CONTENT_TYPE, ct);
    }
    builder
        .body(Full::new(Bytes::from_static(body.as_bytes())))
        .unwrap()
}

/// Interactive browser OAuth 2.0 PKCE login aligned with `xai-org/grok-build`.
pub async fn login_browser_pkce(
    pool: &Arc<GrokHttpPool>,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let bind = SocketAddr::from(([127, 0, 0, 1], opts.port));
    let listener = TcpListener::bind(bind)
        .await
        .map_err(|e| format!("bind OAuth callback {bind}: {e}"))?;
    let actual_port = listener
        .local_addr()
        .map_err(|e| format!("read callback port: {e}"))?
        .port();
    let redirect_uri = format!("http://127.0.0.1:{actual_port}/callback");
    let verifier = random_base64url(32)?;
    let challenge = pkce_challenge(&verifier);
    let state = random_base64url(24)?;
    let nonce = random_base64url(24)?;
    let scope = if opts.team {
        GROK_TEAM_SCOPE
    } else {
        GROK_DEFAULT_SCOPE
    };

    let issuer = opts.issuer.trim_end_matches('/');
    let issuer_origin = Url::parse(issuer)
        .ok()
        .map(|u| u.origin().ascii_serialization())
        .unwrap_or_else(|| DEFAULT_ISSUER.to_string());
    let mut auth_url = Url::parse(&format!("{issuer}/oauth2/authorize"))
        .map_err(|e| format!("build authorize URL: {e}"))?;
    {
        let mut pairs = auth_url.query_pairs_mut();
        pairs
            .append_pair("response_type", "code")
            .append_pair("client_id", &opts.client_id)
            .append_pair("redirect_uri", &redirect_uri)
            .append_pair("scope", scope)
            .append_pair("code_challenge", &challenge)
            .append_pair("code_challenge_method", "S256")
            .append_pair("state", &state)
            .append_pair("nonce", &nonce)
            .append_pair("referrer", DEFAULT_OAUTH_REFERRER);
        if opts.team {
            pairs.append_pair("principal_type", "Team");
        }
    }

    eprintln!("Open this URL to sign in to xAI (Grok Build):\n  {auth_url}\n");
    if !opts.no_browser {
        try_open_browser(auth_url.as_str());
    }

    let (tx, rx) = oneshot::channel::<Result<(String, String), String>>();
    let tx_slot = Arc::new(Mutex::new(Some(tx)));
    let expected_state = state.clone();

    let server_task = tokio::spawn(async move {
        loop {
            let Ok((tcp, _)) = listener.accept().await else {
                break;
            };
            let tx_slot = tx_slot.clone();
            let expected_state = expected_state.clone();
            let issuer_origin = issuer_origin.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req: Request<Incoming>| {
                    let tx_slot = tx_slot.clone();
                    let expected_state = expected_state.clone();
                    let issuer_origin = issuer_origin.clone();
                    async move {
                        let req_origin = req
                            .headers()
                            .get(header::ORIGIN)
                            .and_then(|v| v.to_str().ok())
                            .map(ToString::to_string);
                        if req.method() == Method::OPTIONS {
                            return Ok::<_, std::convert::Infallible>(callback_cors_response(
                                StatusCode::NO_CONTENT,
                                None,
                                req_origin.as_deref(),
                                &issuer_origin,
                                "",
                            ));
                        }
                        let mut params: BTreeMap<String, String> = url::form_urlencoded::parse(
                            req.uri().query().unwrap_or_default().as_bytes(),
                        )
                        .into_owned()
                        .collect();
                        if !params.contains_key("code")
                            && !params.contains_key("error")
                            && req.method() == Method::POST
                        {
                            if let Ok(collected) = req.into_body().collect().await {
                                let body_bytes = collected.to_bytes();
                                if let Ok(Value::Object(obj)) =
                                    serde_json::from_slice::<Value>(&body_bytes)
                                {
                                    for k in ["code", "state", "error", "error_description"] {
                                        if let Some(s) = obj.get(k).and_then(Value::as_str) {
                                            params.insert(k.to_string(), s.to_string());
                                        }
                                    }
                                } else {
                                    for (k, v) in url::form_urlencoded::parse(&body_bytes) {
                                        params.insert(k.into_owned(), v.into_owned());
                                    }
                                }
                            }
                        }
                        if let Some(err) = params.get("error") {
                            let desc = params.get("error_description").cloned().unwrap_or_default();
                            if let Some(sender) = tx_slot.lock().await.take() {
                                let _ = sender.send(Err(format!("OAuth error: {err} {desc}")));
                            }
                            return Ok(callback_cors_response(
                                StatusCode::BAD_REQUEST,
                                Some("text/plain; charset=utf-8"),
                                req_origin.as_deref(),
                                &issuer_origin,
                                "Authorization failed. You may close this tab.",
                            ));
                        }
                        if let (Some(code), Some(got_state)) =
                            (params.get("code"), params.get("state"))
                        {
                            let outcome = if got_state != &expected_state {
                                Err("OAuth state mismatch".to_string())
                            } else {
                                Ok((code.clone(), got_state.clone()))
                            };
                            if let Some(sender) = tx_slot.lock().await.take() {
                                let _ = sender.send(outcome);
                            }
                            return Ok(callback_cors_response(
                                StatusCode::OK,
                                Some("text/html; charset=utf-8"),
                                req_origin.as_deref(),
                                &issuer_origin,
                                "<html><body><h3>Grok Build login complete.</h3><p>You may close this tab.</p></body></html>",
                            ));
                        }
                        Ok(callback_cors_response(
                            StatusCode::NOT_FOUND,
                            Some("text/plain; charset=utf-8"),
                            req_origin.as_deref(),
                            &issuer_origin,
                            "not found",
                        ))
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
        }
    });

    let (code, _) = tokio::time::timeout(BROWSER_AUTH_TTL, rx)
        .await
        .map_err(|_| "browser login timed out after 10 minutes".to_string())?
        .map_err(|_| "callback channel closed".to_string())??;
    server_task.abort();

    let form = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("grant_type", "authorization_code")
        .append_pair("client_id", &opts.client_id)
        .append_pair("code", &code)
        .append_pair("redirect_uri", &redirect_uri)
        .append_pair("code_verifier", &verifier)
        .finish();
    exchange_token(pool, issuer, opts, &form).await
}

/// RFC 8628 Device Authorization Grant aligned with `xai-org/grok-build`.
pub async fn login_device_code(
    pool: &Arc<GrokHttpPool>,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let issuer = opts.issuer.trim_end_matches('/');
    let scope = if opts.team {
        GROK_TEAM_SCOPE
    } else {
        GROK_DEFAULT_SCOPE
    };
    let form = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("client_id", &opts.client_id)
        .append_pair("scope", scope)
        .append_pair("referrer", DEFAULT_OAUTH_REFERRER)
        .finish();

    let cli_surface_headers = || {
        oauth_client_headers(
            opts.client_version.as_deref(),
            opts.client_identifier.as_deref(),
            opts.user_agent.as_deref(),
            Some("cli"),
        )
    };

    let spec = ephemeral_form_post_spec(
        format!("{issuer}/oauth2/device/code"),
        cli_surface_headers(),
        opts.proxy.clone(),
        opts.allow_private,
        false,
    );

    let resp = pool.execute(&spec, Bytes::from(form)).await?;
    let status = resp.status();
    let body = read_decoded(resp)
        .await
        .map_err(|e| format!("read device code response: {e}"))?;
    if !status.is_success() {
        return Err(format!(
            "device code request failed (HTTP {}): {}",
            status.as_u16(),
            String::from_utf8_lossy(&body)
        ));
    }
    #[derive(Deserialize)]
    struct DeviceResp {
        device_code: String,
        user_code: String,
        verification_uri: String,
        #[serde(default)]
        verification_uri_complete: Option<String>,
        #[serde(default)]
        interval: Option<u64>,
        #[serde(default)]
        expires_in: Option<u64>,
    }
    let dc: DeviceResp =
        serde_json::from_slice(&body).map_err(|e| format!("parse device code json: {e}"))?;

    eprintln!("Verify your Grok Build device code:");
    eprintln!("  Code: {}", dc.user_code);
    eprintln!(
        "  URL : {}",
        dc.verification_uri_complete
            .as_deref()
            .unwrap_or(&dc.verification_uri)
    );
    if !opts.no_browser {
        if let Some(ref u) = dc.verification_uri_complete {
            try_open_browser(u);
        }
    }

    let mut interval = dc.interval.unwrap_or(5).max(1);
    let ttl = Duration::from_secs(dc.expires_in.unwrap_or(900)).min(DEVICE_AUTH_TTL);
    let deadline = tokio::time::Instant::now() + ttl;

    while tokio::time::Instant::now() < deadline {
        tokio::time::sleep(Duration::from_secs(interval)).await;
        let poll_form = url::form_urlencoded::Serializer::new(String::new())
            .append_pair("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
            .append_pair("client_id", &opts.client_id)
            .append_pair("device_code", &dc.device_code)
            .finish();
        let poll_spec = ephemeral_form_post_spec(
            format!("{issuer}/oauth2/token"),
            cli_surface_headers(),
            opts.proxy.clone(),
            opts.allow_private,
            false,
        );
        let poll_resp = pool.execute(&poll_spec, Bytes::from(poll_form)).await?;
        let p_status = poll_resp.status();
        let p_body = read_decoded(poll_resp)
            .await
            .map_err(|e| format!("read device poll response: {e}"))?;
        if p_status.is_success() {
            return parse_token_to_account(&p_body, issuer, opts);
        }
        let val = serde_json::from_slice::<Value>(&p_body).unwrap_or_default();
        let err_code = val.get("error").and_then(Value::as_str).unwrap_or_default();
        match err_code {
            "authorization_pending" => continue,
            "slow_down" => {
                interval += 5;
                continue;
            }
            "expired_token" => return Err("device code expired".to_string()),
            "access_denied" => return Err("device authorization denied".to_string()),
            _ => {
                return Err(format!(
                    "device token poll failed (HTTP {}): {}",
                    p_status.as_u16(),
                    String::from_utf8_lossy(&p_body)
                ));
            }
        }
    }
    Err("device code login timed out".to_string())
}

/// Converts a Grok Web SSO cookie (`sso=<token>` or raw token) into a Grok Build
/// OAuth token bundle via the official device-consent flow (ephemeral: the SSO
/// cookie is never persisted).
pub async fn convert_sso_to_build(
    pool: &Arc<GrokHttpPool>,
    sso_token: &str,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let clean = sso_token
        .trim()
        .strip_prefix("sso=")
        .unwrap_or(sso_token.trim())
        .trim();
    if clean.is_empty() {
        return Err("empty SSO token".to_string());
    }
    let cookie_hdr = format!("sso={clean}; sso-rw={clean}");
    let issuer = opts.issuer.trim_end_matches('/');

    // 1. Validate SSO session on accounts.x.ai.
    let check_spec = HttpRequestSpec {
        method: "GET".to_string(),
        url: format!("{ACCOUNTS_BASE_URL}/"),
        headers: vec![
            ("User-Agent".to_string(), SSO_DEFAULT_UA.to_string()),
            ("Cookie".to_string(), cookie_hdr.clone()),
        ],
        proxy: opts.proxy.clone(),
        follow_redirects: false,
        allow_private: opts.allow_private,
        compress_zstd: false,
        force_http1: false,
        cookie_scope: None,
        ephemeral: true,
        ..Default::default()
    };
    let check_resp = pool.execute(&check_spec, Bytes::new()).await?;
    let loc = check_resp
        .headers()
        .get(header::LOCATION)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    if check_resp.status() == StatusCode::UNAUTHORIZED
        || loc.contains("sign-in")
        || loc.contains("sign-up")
    {
        return Err("Grok Web SSO cookie is invalid or expired".to_string());
    }

    let ver = resolve_client_version(opts.client_version.as_deref());
    let ident = resolve_client_identifier(opts.client_identifier.as_deref());

    // 2. Start device flow.
    let start_form = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("client_id", &opts.client_id)
        .append_pair("scope", GROK_DEFAULT_SCOPE)
        .append_pair("referrer", DEFAULT_OAUTH_REFERRER)
        .finish();
    let start_spec = ephemeral_form_post_spec(
        format!("{issuer}/oauth2/device/code"),
        vec![
            ("Accept".to_string(), "application/json".to_string()),
            ("User-Agent".to_string(), SSO_DEFAULT_UA.to_string()),
            ("x-grok-client-version".to_string(), ver.clone()),
            ("x-grok-client-identifier".to_string(), ident.clone()),
            ("Cookie".to_string(), cookie_hdr.clone()),
        ],
        opts.proxy.clone(),
        opts.allow_private,
        false,
    );
    let start_resp = pool.execute(&start_spec, Bytes::from(start_form)).await?;
    if !start_resp.status().is_success() {
        return Err(format!(
            "start device flow failed: HTTP {}",
            start_resp.status().as_u16()
        ));
    }
    let start_bytes = read_decoded(start_resp).await?;
    let dc: Value = serde_json::from_slice(&start_bytes).map_err(|e| e.to_string())?;
    let device_code = dc
        .get("device_code")
        .and_then(Value::as_str)
        .ok_or_else(|| "missing device_code".to_string())?;
    let user_code = dc
        .get("user_code")
        .and_then(Value::as_str)
        .ok_or_else(|| "missing user_code".to_string())?;

    // 3. Verify & approve device code with SSO cookie.
    let verify_form = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("user_code", user_code)
        .finish();
    let verify_spec = ephemeral_form_post_spec(
        format!("{issuer}/oauth2/device/verify"),
        vec![
            ("User-Agent".to_string(), SSO_DEFAULT_UA.to_string()),
            ("x-grok-client-version".to_string(), ver.clone()),
            ("x-grok-client-identifier".to_string(), ident.clone()),
            ("Cookie".to_string(), cookie_hdr.clone()),
        ],
        opts.proxy.clone(),
        opts.allow_private,
        true,
    );
    let verify_resp = pool.execute(&verify_spec, Bytes::from(verify_form)).await?;
    if verify_resp.status().as_u16() >= 400 {
        return Err(format!(
            "verify device code failed: HTTP {}",
            verify_resp.status().as_u16()
        ));
    }

    let approve_form = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("user_code", user_code)
        .append_pair("action", "allow")
        .append_pair("principal_type", "User")
        .append_pair("principal_id", "")
        .finish();
    let approve_spec = ephemeral_form_post_spec(
        format!("{issuer}/oauth2/device/approve"),
        vec![
            ("User-Agent".to_string(), SSO_DEFAULT_UA.to_string()),
            ("x-grok-client-version".to_string(), ver),
            ("x-grok-client-identifier".to_string(), ident),
            ("Cookie".to_string(), cookie_hdr),
        ],
        opts.proxy.clone(),
        opts.allow_private,
        true,
    );
    let approve_resp = pool
        .execute(&approve_spec, Bytes::from(approve_form))
        .await?;
    if approve_resp.status().as_u16() >= 400 {
        return Err(format!(
            "approve device code failed: HTTP {}",
            approve_resp.status().as_u16()
        ));
    }

    // 4. Poll token endpoint.
    let deadline = tokio::time::Instant::now() + Duration::from_secs(75);
    while tokio::time::Instant::now() < deadline {
        tokio::time::sleep(Duration::from_secs(2)).await;
        let poll_form = url::form_urlencoded::Serializer::new(String::new())
            .append_pair("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
            .append_pair("client_id", &opts.client_id)
            .append_pair("device_code", device_code)
            .finish();
        let poll_spec = ephemeral_form_post_spec(
            format!("{issuer}/oauth2/token"),
            oauth_client_headers(
                opts.client_version.as_deref(),
                opts.client_identifier.as_deref(),
                opts.user_agent.as_deref(),
                Some("cli"),
            ),
            opts.proxy.clone(),
            opts.allow_private,
            false,
        );
        let poll_resp = pool.execute(&poll_spec, Bytes::from(poll_form)).await?;
        let p_status = poll_resp.status();
        let p_body = read_decoded(poll_resp).await?;
        if p_status.is_success() {
            return parse_token_to_account(&p_body, issuer, opts);
        }
        let val = serde_json::from_slice::<Value>(&p_body).unwrap_or_default();
        if val.get("error").and_then(Value::as_str) == Some("authorization_pending") {
            continue;
        }
        return Err(format!(
            "SSO token poll failed (HTTP {}): {}",
            p_status.as_u16(),
            String::from_utf8_lossy(&p_body)
        ));
    }
    Err("SSO conversion timed out".to_string())
}

async fn exchange_token(
    pool: &Arc<GrokHttpPool>,
    issuer: &str,
    opts: &LoginOptions,
    form: &str,
) -> Result<StoredAccount, String> {
    let spec = ephemeral_form_post_spec(
        format!("{issuer}/oauth2/token"),
        oauth_client_headers(
            opts.client_version.as_deref(),
            opts.client_identifier.as_deref(),
            opts.user_agent.as_deref(),
            None,
        ),
        opts.proxy.clone(),
        opts.allow_private,
        false,
    );
    let resp = pool.execute(&spec, Bytes::from(form.to_string())).await?;
    let status = resp.status();
    let body = read_decoded(resp)
        .await
        .map_err(|e| format!("read token exchange response: {e}"))?;
    if !status.is_success() {
        return Err(format!(
            "token exchange failed (HTTP {}): {}",
            status.as_u16(),
            String::from_utf8_lossy(&body)
        ));
    }
    parse_token_to_account(&body, issuer, opts)
}

fn parse_token_to_account(
    body: &[u8],
    issuer: &str,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let parsed: TokenEndpointResponse =
        serde_json::from_slice(body).map_err(|e| format!("parse token json: {e}"))?;
    if parsed.access_token.trim().is_empty() {
        return Err("token response missing access_token".to_string());
    }
    let mut acc = StoredAccount {
        auth_mode: "oidc".to_string(),
        access_token: parsed.access_token.trim().to_string(),
        refresh_token: parsed.refresh_token.trim().to_string(),
        id_token: parsed.id_token.trim().to_string(),
        expires_at: if parsed.expires_in > 0 {
            now_unix() + parsed.expires_in
        } else {
            0
        },
        issuer: issuer.to_string(),
        client_id: opts.client_id.clone(),
        client_version: opts.client_version.clone().unwrap_or_default(),
        client_identifier: opts.client_identifier.clone().unwrap_or_default(),
        user_agent: opts.user_agent.clone().unwrap_or_default(),
        proxy: opts.proxy.clone().unwrap_or_default(),
        ..Default::default()
    };
    acc.normalize();
    Ok(acc)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn loads_official_grok_auth_json_format() {
        let raw = r#"{
            "https://auth.x.ai::b1a00492-073a-47ea-816f-4c329264a828": {
                "key": "at-123",
                "auth_mode": "oidc",
                "user_id": "u-42",
                "email": "dev@example.com",
                "refresh_token": "rt-456",
                "oidc_issuer": "https://auth.x.ai",
                "oidc_client_id": "b1a00492-073a-47ea-816f-4c329264a828"
            }
        }"#;
        let acc = load_account_from_json_str(raw).unwrap();
        assert_eq!(acc.access_token, "at-123");
        assert_eq!(acc.refresh_token, "rt-456");
        assert_eq!(acc.user_id, "u-42");
        assert!(acc.is_oauth());
    }

    #[test]
    fn save_preserves_official_scope_keyed_auth_json() {
        let dir = std::env::temp_dir().join(format!(
            "sub2api-grok-auth-test-{}-{}",
            std::process::id(),
            now_unix()
        ));
        let grok_dir = dir.join(".grok");
        fs::create_dir_all(&grok_dir).unwrap();
        let auth_path = grok_dir.join("auth.json");
        fs::write(
            &auth_path,
            r#"{
  "https://auth.x.ai::b1a00492-073a-47ea-816f-4c329264a828": {
    "key": "old-at",
    "auth_mode": "oidc",
    "refresh_token": "old-rt",
    "custom_field": "keep-me"
  },
  "xai::api_key": {
    "key": "xai-sibling-key",
    "auth_mode": "api_key"
  }
}"#,
        )
        .unwrap();

        let mut acc = load_account_from_file(&auth_path).unwrap();
        acc.access_token = "new-at".to_string();
        acc.refresh_token = "new-rt".to_string();
        acc.principal_type = "Team".to_string();
        acc.principal_id = "team-9".to_string();
        save_account_to_file(&auth_path, &acc).unwrap();

        let saved: Value = serde_json::from_str(&fs::read_to_string(&auth_path).unwrap()).unwrap();
        let _ = fs::remove_dir_all(&dir);

        assert!(saved.get("access_token").is_none());
        let entry = &saved["https://auth.x.ai::b1a00492-073a-47ea-816f-4c329264a828"];
        assert_eq!(entry["key"], "new-at");
        assert_eq!(entry["refresh_token"], "new-rt");
        assert_eq!(entry["principal_type"], "Team");
        assert_eq!(entry["principal_id"], "team-9");
        assert_eq!(entry["custom_field"], "keep-me");
        assert_eq!(saved["xai::api_key"]["key"], "xai-sibling-key");
    }

    #[test]
    fn callback_cors_includes_accounts_x_ai_and_private_network() {
        let resp = callback_cors_response(
            StatusCode::NO_CONTENT,
            None,
            Some("https://accounts.x.ai"),
            DEFAULT_ISSUER,
            "",
        );
        assert_eq!(
            resp.headers()
                .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
                .and_then(|v| v.to_str().ok()),
            Some("https://accounts.x.ai")
        );
        assert_eq!(
            resp.headers()
                .get("access-control-allow-private-network")
                .and_then(|v| v.to_str().ok()),
            Some("true")
        );
    }

    #[tokio::test]
    async fn proactive_refresh_failure_falls_back_when_token_unexpired() {
        let tmp_listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let closed_addr = tmp_listener.local_addr().unwrap();
        drop(tmp_listener);

        let pool = Arc::new(GrokHttpPool::new());
        let mut unexpired = StoredAccount {
            auth_mode: "oidc".to_string(),
            access_token: "still-valid-token".to_string(),
            refresh_token: "rt-1".to_string(),
            expires_at: now_unix() + 120, // Inside 300s proactive window, but > now
            issuer: format!("http://{closed_addr}"),
            ..Default::default()
        };
        unexpired.normalize();

        let session_ok = AuthSession::new(
            unexpired,
            None,
            pool.clone(),
            None,
            None,
            None,
            None,
            None,
            true,
        );
        let snap = session_ok.ensure_fresh_snapshot().await.unwrap();
        assert_eq!(snap.access_token, "still-valid-token");

        let mut expired = snap;
        expired.expires_at = now_unix() - 10;
        let session_exp = AuthSession::new(expired, None, pool, None, None, None, None, None, true);
        assert!(session_exp.ensure_fresh_snapshot().await.is_err());
    }

    #[tokio::test]
    async fn oauth_exchange_device_and_refresh_send_client_identity_and_update_jwt_exp_when_expires_in_zero(
    ) {
        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();

        let hdr_b64 = URL_SAFE_NO_PAD.encode(br#"{"alg":"none"}"#);
        let new_exp = 2_100_000_000i64;
        let jwt_payload = URL_SAFE_NO_PAD.encode(
            serde_json::json!({
                "sub": "u-refreshed-7",
                "email": "user7@x.ai",
                "exp": new_exp,
            })
            .to_string()
            .as_bytes(),
        );
        let fresh_jwt = format!("{hdr_b64}.{jwt_payload}.sig");
        let fresh_jwt_srv = fresh_jwt.clone();

        tokio::spawn(async move {
            while let Ok((tcp, _)) = up_listener.accept().await {
                let jwt_cl = fresh_jwt_srv.clone();
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let jwt_resp = jwt_cl.clone();
                        async move {
                            let path = req.uri().path().to_string();
                            let ua = req
                                .headers()
                                .get(header::USER_AGENT)
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or_default()
                                .to_string();
                            let ident = req
                                .headers()
                                .get("x-grok-client-identifier")
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or_default()
                                .to_string();
                            let ver = req
                                .headers()
                                .get("x-grok-client-version")
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or_default()
                                .to_string();

                            assert_eq!(ident, "grok-pager");
                            assert_eq!(ver, "2.0.0");
                            assert!(
                                ua.starts_with("grok-pager/2.0.0 grok-shell/1.0.45 ("),
                                "unexpected OAuth User-Agent: {ua}"
                            );

                            if path == "/oauth2/device/code" {
                                assert_eq!(
                                    req.headers()
                                        .get("x-grok-client-surface")
                                        .and_then(|v| v.to_str().ok()),
                                    Some("cli")
                                );
                                let b = serde_json::json!({
                                    "device_code": "dc-1",
                                    "user_code": "UC-1",
                                    "verification_uri": "https://auth.x.ai/device",
                                    "interval": 1,
                                    "expires_in": 60
                                })
                                .to_string();
                                return Ok::<_, std::convert::Infallible>(Response::new(
                                    Full::new(Bytes::from(b)),
                                ));
                            }

                            let b = serde_json::json!({
                                "access_token": jwt_resp,
                                "refresh_token": "rt-2",
                                "expires_in": 0
                            })
                            .to_string();
                            Ok(Response::new(Full::new(Bytes::from(b))))
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(io, svc)
                        .await;
                });
            }
        });

        let pool = Arc::new(GrokHttpPool::new());
        let issuer = format!("http://{up_addr}");
        let opts = LoginOptions {
            issuer: issuer.clone(),
            client_id: GROK_CLIENT_ID.to_string(),
            client_version: Some("2.0.0".to_string()),
            client_identifier: Some("grok-pager".to_string()),
            allow_private: true,
            no_browser: true,
            ..Default::default()
        };

        let exchanged = exchange_token(&pool, &issuer, &opts, "grant_type=authorization_code")
            .await
            .unwrap();
        assert_eq!(exchanged.expires_at, new_exp);
        assert_eq!(exchanged.client_identifier, "grok-pager");
        assert_eq!(exchanged.client_version, "2.0.0");

        let dev_acc = login_device_code(&pool, &opts).await.unwrap();
        assert_eq!(dev_acc.expires_at, new_exp);

        let mut stale_acc = StoredAccount {
            auth_mode: "oidc".to_string(),
            access_token: "old-jwt".to_string(),
            refresh_token: "rt-1".to_string(),
            expires_at: 1_700_000_000, // Old non-zero expires_at!
            issuer: issuer.clone(),
            client_version: "2.0.0".to_string(),
            client_identifier: "grok-pager".to_string(),
            ..Default::default()
        };
        stale_acc.normalize();
        assert_eq!(stale_acc.expires_at, 1_700_000_000);

        refresh_account_tokens(&pool, &mut stale_acc, None, None, None, None, None, true)
            .await
            .unwrap();
        // Because `expires_in <= 0` resets `acc.expires_at = 0` before `normalize()`,
        // `stale_acc.expires_at` is updated to the new JWT's `exp`!
        assert_eq!(stale_acc.expires_at, new_exp);
        assert_eq!(stale_acc.access_token, fresh_jwt);
    }

    #[test]
    fn agent_id_is_created_once_and_existing_uuids_are_kept() {
        let dir = env::temp_dir().join(format!("sub2api-grok-agent-id-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let auth = dir.join("auth.json");
        let file = dir.join("agent_id");
        assert_eq!(agent_id_path(&auth), file);
        assert_eq!(
            agent_id_path(Path::new("/p/profiles/work.json")),
            Path::new("/p/profiles/work.agent_id")
        );

        let created = resolve_or_create_agent_id(Some(&auth), "user:1");
        assert_eq!(&created[14..15], "5");
        assert_eq!(fs::read_to_string(&file).unwrap(), created);
        assert_eq!(resolve_or_create_agent_id(Some(&auth), "user:1"), created);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            assert_eq!(
                fs::metadata(&file).unwrap().permissions().mode() & 0o777,
                0o600
            );
        }

        let v4 = "550e8400-e29b-41d4-a716-446655440000";
        fs::write(&file, format!("{v4}\n")).unwrap();
        assert_eq!(resolve_or_create_agent_id(Some(&auth), "user:1"), v4);
        fs::write(&file, "not a uuid").unwrap();
        let repaired = resolve_or_create_agent_id(Some(&auth), "user:1");
        assert_eq!(fs::read_to_string(&file).unwrap(), repaired);
        assert_eq!(&repaired[14..15], "5");
        let _ = fs::remove_dir_all(&dir);

        let derived = resolve_or_create_agent_id(None, "user:1");
        assert_eq!(derived, resolve_or_create_agent_id(None, "user:1"));
        assert_ne!(derived, resolve_or_create_agent_id(None, "user:2"));
    }
}
