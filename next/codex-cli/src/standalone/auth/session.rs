//! Thread-safe local credential session with proactive and 401 token refresh
//! (`codex-rs/login/src/auth/manager.rs`).

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use bytes::Bytes;
use tokio::sync::Mutex;

use super::{
    save_account_to_file, unix_now_secs, StoredAccount, TokenEndpointResponse, CODEX_CLIENT_ID,
};
use crate::http_client::{read_decoded_body, HttpRequestSpec};
use crate::standalone::http_client::StandaloneHttpClient;

const PROACTIVE_REFRESH_WINDOW_SECS: i64 = 300;

pub struct AuthSession {
    account: Mutex<StoredAccount>,
    auth_file: Option<PathBuf>,
    pool: Arc<StandaloneHttpClient>,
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
        pool: Arc<StandaloneHttpClient>,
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

    pub fn pool(&self) -> &Arc<StandaloneHttpClient> {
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
                Err(_) => {}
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
