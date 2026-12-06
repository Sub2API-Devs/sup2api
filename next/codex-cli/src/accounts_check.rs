//! The official client's `GET /backend-api/wham/accounts/check` before it
//! talks to the Codex backend (codex-rs rust-v0.174.0
//! `backend-client/src/client.rs` `get_accounts_check`, called at app-server
//! start-up by `analytics_session.rs` and before workspace routing).
//!
//! The official TUI's long-lived background app server sends it when it
//! starts, before its first model request on either transport, so this helper
//! sends one before a new upstream WebSocket or a Responses POST at most once
//! per account and egress every 30–60 minutes (a fresh random interval each
//! time). It goes out on the native-tls HTTP client like the official one,
//! with the official headers (`user-agent`, `authorization`,
//! `chatgpt-account-id`, `accept: */*`, `accept-encoding: zstd,gzip`, then
//! `host`); the plugin opts in by naming the User-Agent in
//! `x-sub2api-codex-wham-ua` (the app server's own, before any client
//! initialized it: `codex_cli_rs/…` without a client suffix; golden-0.174.0
//! codex-tui/ws-direct). The answer is not used and a failure changes nothing
//! (CONTRACTS §157.10).

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use bytes::Bytes;
use url::Url;

use crate::cookies::resolve_account_scope;
use crate::http_client::{CodexHttpPool, HttpRequestSpec};

/// Bridge-only header carrying the User-Agent of the check; never sent upstream.
pub const WHAM_UA_HEADER: &str = "x-sub2api-codex-wham-ua";
pub const ACCOUNTS_CHECK_PATH: &str = "/backend-api/wham/accounts/check";
const MIN_INTERVAL: Duration = Duration::from_secs(30 * 60);
const MAX_INTERVAL: Duration = Duration::from_secs(60 * 60);
/// The official bootstrap GET's bound (`exec_bootstrap_get`).
const CHECK_TIMEOUT: Duration = Duration::from_secs(5);
const MAX_TRACKED: usize = 4096;

/// When each account and egress is next due.
#[derive(Default)]
pub struct AccountsCheck {
    next_due: Mutex<HashMap<String, Instant>>,
}

/// Removes the bridge-only header from `headers`, returning its value.
pub fn take_wham_ua(headers: &mut Vec<(String, String)>) -> Option<String> {
    let mut ua = None;
    headers.retain(|(k, v)| {
        if k.eq_ignore_ascii_case(WHAM_UA_HEADER) {
            let v = v.trim();
            if !v.is_empty() {
                ua = Some(v.to_string());
            }
            false
        } else {
            true
        }
    });
    ua
}

fn header<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

/// A random interval in [30, 60) minutes.
fn random_interval() -> Duration {
    let mut b = [0u8; 8];
    let span = (MAX_INTERVAL - MIN_INTERVAL).as_millis() as u64;
    let r = match getrandom::fill(&mut b) {
        Ok(()) => u64::from_le_bytes(b) % span,
        Err(_) => span / 2,
    };
    MIN_INTERVAL + Duration::from_millis(r)
}

/// The check's URL on the upstream's host (`wss` becomes `https`).
pub fn check_url(upstream: &str) -> Option<String> {
    let mut u = Url::parse(upstream).ok()?;
    let scheme = match u.scheme() {
        "wss" | "https" => "https",
        "ws" | "http" => "http",
        _ => return None,
    };
    u.set_scheme(scheme).ok()?;
    u.set_path(ACCOUNTS_CHECK_PATH);
    u.set_query(None);
    u.set_fragment(None);
    Some(u.to_string())
}

/// The check request for `spec` (a Codex Responses request carrying its
/// account's credentials), with the official header order; None without the
/// credentials or a usable URL.
pub fn check_spec(spec: &HttpRequestSpec, user_agent: &str) -> Option<HttpRequestSpec> {
    let url = check_url(&spec.url)?;
    let auth = header(&spec.headers, "authorization")?;
    let mut headers = vec![
        ("user-agent".to_string(), user_agent.to_string()),
        ("authorization".to_string(), auth.to_string()),
    ];
    if let Some(acct) = header(&spec.headers, "chatgpt-account-id") {
        headers.push(("chatgpt-account-id".to_string(), acct.to_string()));
    }
    // reqwest's default Accept, then the decompression layer's
    // Accept-Encoding (`from_bridge`), as the official client sends them.
    headers.push(("accept".to_string(), "*/*".to_string()));
    Some(HttpRequestSpec {
        method: "GET".to_string(),
        url,
        headers,
        proxy: spec.proxy.clone(),
        follow_redirects: false,
        allow_private: spec.allow_private,
        allow_private_proxy: spec.allow_private_proxy,
        compress_zstd: false,
        cookie_scope: spec.cookie_scope.clone(),
        ephemeral: false,
        from_bridge: true,
    })
}

impl AccountsCheck {
    /// Claims the check for `key` when it is due: records the next due time
    /// and returns true, so concurrent connections send it once.
    pub fn claim(&self, key: &str, now: Instant) -> bool {
        let mut due = self.next_due.lock().unwrap_or_else(|e| e.into_inner());
        if due.get(key).is_some_and(|t| now < *t) {
            return false;
        }
        if due.len() >= MAX_TRACKED {
            due.retain(|_, t| now < *t);
        }
        due.insert(key.to_string(), now + random_interval());
        true
    }

    /// When `spec`'s account and egress are due, sends the check (bounded,
    /// result ignored). `user_agent` is what take_wham_ua took from it.
    pub async fn before_upstream(
        &self,
        pool: &CodexHttpPool,
        spec: &HttpRequestSpec,
        user_agent: Option<&str>,
    ) {
        let Some(check) = user_agent.and_then(|ua| check_spec(spec, ua)) else {
            return;
        };
        let key = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            spec.proxy.as_deref(),
            &spec.headers,
        );
        if !self.claim(&key, Instant::now()) {
            return;
        }
        let run = async {
            if let Ok(resp) = pool.execute(&check, Bytes::new()).await {
                let _ = resp.bytes().await;
            }
        };
        let _ = tokio::time::timeout(CHECK_TIMEOUT, run).await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn spec(url: &str) -> HttpRequestSpec {
        HttpRequestSpec {
            method: "GET".into(),
            url: url.into(),
            headers: vec![
                ("chatgpt-account-id".into(), "acct-1".into()),
                ("authorization".into(), "Bearer at".into()),
                (
                    "user-agent".into(),
                    "codex-tui/0.174.0 (x) y (codex-tui; 0.174.0)".into(),
                ),
                (WHAM_UA_HEADER.into(), "codex_cli_rs/0.174.0 (x) y".into()),
            ],
            proxy: Some("socks5h://127.0.0.1:1080".into()),
            cookie_scope: Some("acct-scope".into()),
            ..Default::default()
        }
    }

    #[test]
    fn check_request_has_the_official_shape() {
        let mut s = spec("wss://chatgpt.com/backend-api/codex/responses?x=1");
        let ua = take_wham_ua(&mut s.headers).unwrap();
        assert_eq!(ua, "codex_cli_rs/0.174.0 (x) y");
        assert!(s.headers.iter().all(|(k, _)| k != WHAM_UA_HEADER));
        let c = check_spec(&s, &ua).unwrap();
        assert_eq!(c.url, "https://chatgpt.com/backend-api/wham/accounts/check");
        assert_eq!(c.method, "GET");
        let names: Vec<&str> = c.headers.iter().map(|(k, _)| k.as_str()).collect();
        assert_eq!(
            names,
            [
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "accept"
            ]
        );
        assert_eq!(c.headers[0].1, "codex_cli_rs/0.174.0 (x) y");
        assert_eq!(c.headers[3].1, "*/*");
        assert!(c.from_bridge && !c.compress_zstd && !c.follow_redirects);
        assert_eq!(c.proxy.as_deref(), Some("socks5h://127.0.0.1:1080"));
        assert_eq!(c.cookie_scope.as_deref(), Some("acct-scope"));

        let mut no_auth = spec("https://chatgpt.com/backend-api/codex/responses");
        no_auth.headers.retain(|(k, _)| k != "authorization");
        assert!(check_spec(&no_auth, "ua").is_none());
    }

    #[test]
    fn claim_is_once_per_interval_and_key() {
        let c = AccountsCheck::default();
        let t0 = Instant::now();
        assert!(c.claim("a", t0));
        assert!(!c.claim("a", t0 + Duration::from_secs(29 * 60)));
        assert!(c.claim("b", t0));
        assert!(c.claim("a", t0 + MAX_INTERVAL));
        for _ in 0..100 {
            let i = random_interval();
            assert!(i >= MIN_INTERVAL && i < MAX_INTERVAL);
        }
    }
}
