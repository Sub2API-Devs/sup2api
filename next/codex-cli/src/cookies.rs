use std::collections::HashMap;
use std::sync::RwLock;

use http::{header, HeaderMap, HeaderValue};
use ring::digest::{digest, SHA256};
use url::Url;

const MAX_SCOPED_HOST_JARS: usize = 4096;

const EXACT_ALLOWED_COOKIES: &[&str] = &[
    "__cf_bm",
    "__cflb",
    "__cfruid",
    "__cfseq",
    "__cfwaitingroom",
    "__oailb",
    "_cfuvid",
    "cf_clearance",
    "cf_ob_info",
    "cf_use_ob",
];

const PREFIX_ALLOWED_COOKIE: &str = "cf_chl_";

/// Derives an account-isolated scope key so two different ChatGPT accounts
/// (even two seats in the same Team workspace sharing `chatgpt-account-id`)
/// never share Cloudflare / `__oailb` affinity cookies or HTTP/2 connections:
/// 1. Explicit `cookie_scope` if provided (e.g. `account:<id>` from Core or CLI profile);
/// 2. `installation_id` inside `x-codex-turn-metadata` if present;
/// 3. Truncated SHA-256 digest of `authorization` header if present;
/// 4. `chatgpt-account-id` request header if present;
/// 5. `"default"`.
pub fn resolve_account_scope(explicit: Option<&str>, headers: &[(String, String)]) -> String {
    if let Some(s) = explicit {
        let trimmed = s.trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
    }
    for (k, v) in headers {
        if k.trim().eq_ignore_ascii_case("x-codex-turn-metadata") {
            if let Ok(val) = serde_json::from_str::<serde_json::Value>(v) {
                if let Some(inst) = val
                    .get("installation_id")
                    .and_then(|x| x.as_str())
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    return format!("inst:{inst}");
                }
            }
        }
    }
    for (k, v) in headers {
        if k.trim().eq_ignore_ascii_case("authorization") {
            let trimmed = v.trim();
            if !trimmed.is_empty() {
                let sum = digest(&SHA256, trimmed.as_bytes());
                return format!("auth:{}", hex_encode(&sum.as_ref()[..16]));
            }
        }
    }
    for (k, v) in headers {
        if k.trim().eq_ignore_ascii_case("chatgpt-account-id") {
            let trimmed = v.trim();
            if !trimmed.is_empty() {
                return format!("acct:{trimmed}");
            }
        }
    }
    "default".to_string()
}

fn hex_encode(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

/// Per-account ChatGPT Cloudflare and load-balancer affinity cookie store
/// aligned with `codex-rs/http-client/src/chatgpt_cloudflare_cookies.rs` and
/// `chatgpt_routing_affinity.rs`.
#[derive(Debug, Default)]
pub struct ChatGptCookieStore {
    by_scope_host: RwLock<HashMap<(String, String), HashMap<String, String>>>,
}

impl ChatGptCookieStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn is_allowed_cookie_name(name: &str) -> bool {
        EXACT_ALLOWED_COOKIES.contains(&name) || name.starts_with(PREFIX_ALLOWED_COOKIE)
    }

    pub fn is_trusted_chatgpt_url(url: &Url) -> bool {
        if !matches!(url.scheme(), "https" | "wss") {
            return false;
        }
        let Some(host) = url.host_str() else {
            return false;
        };
        let host = host.to_ascii_lowercase();
        host == "chatgpt.com"
            || host.ends_with(".chatgpt.com")
            || host == "chat.openai.com"
            || host.ends_with(".chat.openai.com")
    }

    pub fn record_header_map(&self, scope: &str, url: &Url, headers: &HeaderMap) {
        let mut iter = headers.get_all(header::SET_COOKIE).iter();
        self.set_cookies(scope, &mut iter, url);
    }

    pub fn set_cookies(
        &self,
        scope: &str,
        cookie_headers: &mut dyn Iterator<Item = &HeaderValue>,
        url: &Url,
    ) {
        if !Self::is_trusted_chatgpt_url(url) {
            return;
        }
        let Some(host) = url.host_str().map(str::to_ascii_lowercase) else {
            return;
        };
        let mut updates = Vec::new();
        for hv in cookie_headers {
            let Ok(raw) = hv.to_str() else {
                continue;
            };
            let mut segments = raw.split(';');
            let Some(first_pair) = segments.next() else {
                continue;
            };
            let Some((name, value)) = first_pair.split_once('=') else {
                continue;
            };
            let name = name.trim();
            let value = value.trim();
            if name.is_empty() || !Self::is_allowed_cookie_name(name) {
                continue;
            }
            let expired_by_max_age = segments.any(|attr| {
                attr.split_once('=')
                    .filter(|(k, _)| k.trim().eq_ignore_ascii_case("max-age"))
                    .and_then(|(_, v)| v.trim().parse::<i64>().ok())
                    .is_some_and(|secs| secs <= 0)
            });
            if expired_by_max_age {
                updates.push((name.to_string(), String::new()));
            } else {
                updates.push((name.to_string(), value.to_string()));
            }
        }
        if updates.is_empty() {
            return;
        }
        if let Ok(mut guard) = self.by_scope_host.write() {
            let key = (scope.to_string(), host);
            if !guard.contains_key(&key) && guard.len() >= MAX_SCOPED_HOST_JARS {
                if let Some(victim) = guard.keys().next().cloned() {
                    guard.remove(&victim);
                }
            }
            let jar = guard.entry(key).or_default();
            for (name, value) in updates {
                if value.is_empty() {
                    jar.remove(&name);
                } else {
                    jar.insert(name, value);
                }
            }
        }
    }

    #[cfg(test)]
    pub fn cookie_header_for_url(&self, scope: &str, url: &Url) -> Option<HeaderValue> {
        self.merged_cookie_header_for_url(scope, url, None)
    }

    pub fn merged_cookie_header_for_url(
        &self,
        scope: &str,
        url: &Url,
        existing: Option<&str>,
    ) -> Option<HeaderValue> {
        let existing_trimmed = existing.map(str::trim).filter(|s| !s.is_empty());
        if !Self::is_trusted_chatgpt_url(url) {
            return existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        }
        let Some(host) = url.host_str().map(str::to_ascii_lowercase) else {
            return existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        };
        let Ok(guard) = self.by_scope_host.read() else {
            return existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        };
        let Some(jar) = guard.get(&(scope.to_string(), host)) else {
            return existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        };
        if jar.is_empty() {
            return existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        }

        let mut existing_names = std::collections::HashSet::new();
        let mut joined = String::new();
        if let Some(ex) = existing_trimmed {
            for pair in ex.split(';') {
                if let Some((k, _)) = pair.split_once('=') {
                    existing_names.insert(k.trim().to_string());
                }
            }
            joined.push_str(ex.trim_end_matches(';').trim_end());
        }

        let mut keys: Vec<&String> = jar
            .keys()
            .filter(|k| !existing_names.contains(k.as_str()))
            .collect();
        keys.sort();
        for k in keys {
            if !joined.is_empty() {
                joined.push_str("; ");
            }
            joined.push_str(k);
            joined.push('=');
            joined.push_str(&jar[k]);
        }
        HeaderValue::from_str(&joined).ok()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn filters_cookies_to_trusted_chatgpt_hosts_and_isolates_accounts() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let api = Url::parse("https://api.openai.com/v1/responses").unwrap();

        let headers_a = [
            HeaderValue::from_static("__cf_bm=bm_acct_a; Path=/; HttpOnly"),
            HeaderValue::from_static("__oailb=lb_acct_a; Path=/"),
            HeaderValue::from_static("cf_chl_2=chl3; Path=/"),
            HeaderValue::from_static("session_secret=drop_me; Path=/"),
        ];
        let headers_b = [
            HeaderValue::from_static("__cf_bm=bm_acct_b; Path=/; HttpOnly"),
            HeaderValue::from_static("__oailb=lb_acct_b; Path=/"),
        ];
        let scope_a = resolve_account_scope(
            None,
            &[("chatgpt-account-id".to_string(), "acct-a".to_string())],
        );
        let scope_b = resolve_account_scope(
            None,
            &[("chatgpt-account-id".to_string(), "acct-b".to_string())],
        );
        let scope_c = resolve_account_scope(
            None,
            &[("Authorization".to_string(), "Bearer tok-c".to_string())],
        );

        store.set_cookies(&scope_a, &mut headers_a.iter(), &chatgpt);
        store.set_cookies(&scope_a, &mut headers_a.iter(), &api);
        store.set_cookies(&scope_b, &mut headers_b.iter(), &chatgpt);

        assert!(store.cookie_header_for_url(&scope_a, &api).is_none());
        assert_eq!(
            store
                .cookie_header_for_url(&scope_a, &chatgpt)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_acct_a; __oailb=lb_acct_a; cf_chl_2=chl3"
        );
        assert_eq!(
            store
                .cookie_header_for_url(&scope_b, &chatgpt)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_acct_b; __oailb=lb_acct_b"
        );
        // Unrelated account C never sees account A or B cookies!
        assert!(store.cookie_header_for_url(&scope_c, &chatgpt).is_none());

        let wss = Url::parse("wss://chatgpt.com/backend-api/codex/responses").unwrap();
        assert_eq!(
            store
                .cookie_header_for_url(&scope_a, &wss)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_acct_a; __oailb=lb_acct_a; cf_chl_2=chl3"
        );
    }
}
