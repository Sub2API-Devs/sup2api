use std::collections::{HashMap, HashSet};
use std::sync::RwLock;

use http::{header, HeaderMap, HeaderValue};
use ring::digest::{digest, SHA256};
use url::Url;

const MAX_SCOPED_HOST_JARS: usize = 4096;
const MAX_COOKIES_PER_HOST: usize = 32;
const MAX_COOKIE_VALUE_BYTES: usize = 4096;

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

/// Load-balancer routing affinity cookies that pin requests to a specific upstream
/// backend replica (`codex-rs/http-client/src/chatgpt_routing_affinity.rs`).
/// Must be evicted on upstream overload/failure (`529`, `5xx`, `429`) while keeping
/// Cloudflare bot-management cookies (`__cf_bm`, `cf_clearance`) warm.
const ROUTING_AFFINITY_COOKIES: &[&str] = &["__oailb", "__cflb"];

fn find_header_value<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

fn extract_turn_installation_id(headers: &[(String, String)]) -> Option<String> {
    if let Some(direct) = find_header_value(headers, "x-codex-installation-id") {
        return Some(direct.to_string());
    }
    find_header_value(headers, "x-codex-turn-metadata")
        .and_then(|v| serde_json::from_str::<serde_json::Value>(v).ok())
        .and_then(|val| {
            val.get("installation_id")
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        })
}

pub(crate) fn proxy_fingerprint(proxy: Option<&str>) -> String {
    let Some(raw) = proxy.map(str::trim).filter(|s| !s.is_empty()) else {
        return "direct".to_string();
    };
    let normalized = match Url::parse(raw) {
        Ok(parsed) => format!("{}{}", parsed.scheme(), &raw[parsed.scheme().len()..]),
        Err(_) => raw.to_string(),
    };
    let sum = digest(&SHA256, normalized.as_bytes());
    hex_encode(&sum.as_ref()[..8])
}

/// Derives a partition-isolated scope key combining:
/// 1. Base scope (`explicit` e.g. `"account:<id>"` or standalone fallback);
/// 2. Normalized outbound `proxy` fingerprint (`"direct"` or 16-char hex SHA-256);
/// 3. Stable upstream account identity fingerprint (`installation_id` from
///    `x-codex-turn-metadata` and/or `chatgpt-account-id`, intentionally excluding
///    `authorization` when `explicit` scope is provided so hourly `access_token`
///    refreshes on the same account & proxy preserve warm Cloudflare cookies while
///    proxy switches or re-authorized accounts get a clean jar).
pub fn resolve_account_scope(
    explicit: Option<&str>,
    proxy: Option<&str>,
    headers: &[(String, String)],
) -> String {
    let inst = extract_turn_installation_id(headers);
    let acct = find_header_value(headers, "chatgpt-account-id");

    let base = if let Some(trimmed) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        trimmed.to_string()
    } else if let Some(ref i) = inst {
        format!("inst:{i}")
    } else if let Some(auth) = find_header_value(headers, "authorization") {
        let sum = digest(&SHA256, auth.as_bytes());
        format!("auth:{}", hex_encode(&sum.as_ref()[..16]))
    } else if let Some(a) = acct {
        format!("acct:{a}")
    } else {
        "default".to_string()
    };

    let proxy_fp = proxy_fingerprint(proxy);
    let id_fp = match (inst.as_deref(), acct) {
        (None, None) => "none".to_string(),
        (i, a) => {
            let seed = format!(
                "inst={}|acct={}",
                i.unwrap_or_default(),
                a.unwrap_or_default()
            );
            let sum = digest(&SHA256, seed.as_bytes());
            hex_encode(&sum.as_ref()[..8])
        }
    };
    format!("{base}|proxy:{proxy_fp}|id:{id_fp}")
}

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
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
        if url.scheme() != "https" {
            return false;
        }
        let Some(host) = url.host_str() else {
            return false;
        };
        let host = host.to_ascii_lowercase();
        if host == "ab.chatgpt.com" {
            return false;
        }
        host == "chatgpt.com"
            || host.ends_with(".chatgpt.com")
            || host == "chat.openai.com"
            || host.ends_with(".chat.openai.com")
    }

    pub fn record_header_map(&self, scope: &str, url: &Url, headers: &HeaderMap) {
        let mut iter = headers.get_all(header::SET_COOKIE).iter();
        self.set_cookies(scope, &mut iter, url);
    }

    /// Evicts sticky load-balancer affinity cookies (`__oailb`, `__cflb`) across
    /// all ChatGPT hosts for `scope` when an upstream worker returns an overload
    /// or non-2xx error (`529`, `5xx`, `429`), while preserving Cloudflare bot
    /// protection cookies (`__cf_bm`, `cf_clearance`, `cf_chl_*`).
    pub fn evict_routing_affinity(&self, scope: &str) {
        if scope.is_empty() {
            return;
        }
        let Ok(mut guard) = self.by_scope_host.write() else {
            return;
        };
        for ((s, _), jar) in guard.iter_mut() {
            if s == scope {
                for name in ROUTING_AFFINITY_COOKIES {
                    jar.remove(*name);
                }
            }
        }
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
        let updates: Vec<(String, String)> = cookie_headers
            .filter_map(|hv| hv.to_str().ok())
            .filter_map(parse_allowed_set_cookie)
            .collect();
        if updates.is_empty() {
            return;
        }
        let Ok(mut guard) = self.by_scope_host.write() else {
            return;
        };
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
            } else if jar.contains_key(&name) || jar.len() < MAX_COOKIES_PER_HOST {
                jar.insert(name, value);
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
        let fallback = || existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        if !Self::is_trusted_chatgpt_url(url) {
            return fallback();
        }
        let Some(host) = url.host_str().map(str::to_ascii_lowercase) else {
            return fallback();
        };
        let Ok(guard) = self.by_scope_host.read() else {
            return fallback();
        };
        let Some(jar) = guard
            .get(&(scope.to_string(), host))
            .filter(|j| !j.is_empty())
        else {
            return fallback();
        };

        let mut existing_names = HashSet::new();
        let mut joined = String::new();
        if let Some(ex) = existing_trimmed {
            for (k, _) in ex.split(';').filter_map(|pair| pair.split_once('=')) {
                existing_names.insert(k.trim().to_string());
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

fn parse_allowed_set_cookie(raw: &str) -> Option<(String, String)> {
    let mut segments = raw.split(';');
    let (name, value) = segments.next()?.split_once('=')?;
    let name = name.trim();
    if name.is_empty() || !ChatGptCookieStore::is_allowed_cookie_name(name) {
        return None;
    }
    let expired = segments.any(|attr| {
        attr.split_once('=')
            .filter(|(k, _)| k.trim().eq_ignore_ascii_case("max-age"))
            .and_then(|(_, v)| v.trim().parse::<i64>().ok())
            .is_some_and(|secs| secs <= 0)
    });
    if expired {
        return Some((name.to_string(), String::new()));
    }
    let trimmed_val = value.trim();
    if trimmed_val.len() > MAX_COOKIE_VALUE_BYTES {
        return None;
    }
    Some((name.to_string(), trimmed_val.to_string()))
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
            None,
            &[("chatgpt-account-id".to_string(), "acct-a".to_string())],
        );
        let scope_b = resolve_account_scope(
            None,
            None,
            &[("chatgpt-account-id".to_string(), "acct-b".to_string())],
        );
        let scope_c = resolve_account_scope(
            None,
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
        assert!(store.cookie_header_for_url(&scope_c, &chatgpt).is_none());
    }

    #[test]
    fn enforces_per_host_cookie_count_and_value_size_limits() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();

        let oversize = format!("__cf_bm={}; Path=/", "x".repeat(MAX_COOKIE_VALUE_BYTES + 1));
        let oversize_hv = [HeaderValue::from_str(&oversize).unwrap()];
        store.set_cookies("acct:1", &mut oversize_hv.iter(), &chatgpt);
        assert!(store.cookie_header_for_url("acct:1", &chatgpt).is_none());

        let many: Vec<HeaderValue> = (0..40)
            .map(|i| HeaderValue::from_str(&format!("cf_chl_{i}=v{i}; Path=/")).unwrap())
            .collect();
        store.set_cookies("acct:1", &mut many.iter(), &chatgpt);
        let hdr = store.cookie_header_for_url("acct:1", &chatgpt).unwrap();
        assert_eq!(
            hdr.to_str().unwrap().split("; ").count(),
            MAX_COOKIES_PER_HOST
        );

        // Existing cookie key can still be updated even at capacity.
        let update_hv = [HeaderValue::from_static("cf_chl_0=updated; Path=/")];
        store.set_cookies("acct:1", &mut update_hv.iter(), &chatgpt);
        let updated = store.cookie_header_for_url("acct:1", &chatgpt).unwrap();
        assert!(updated.to_str().unwrap().contains("cf_chl_0=updated"));
    }

    #[test]
    fn isolates_cookies_on_proxy_or_identity_change_and_preserves_across_token_refresh() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let set_cf = [
            HeaderValue::from_static("__cf_bm=bm_proxy_a_user_1; Path=/; HttpOnly"),
            HeaderValue::from_static("cf_clearance=clr_proxy_a_user_1; Path=/"),
            HeaderValue::from_static("__oailb=lb_proxy_a_user_1; Path=/"),
        ];

        let headers_tok_1 = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_initial = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_tok_1,
        );
        store.set_cookies(&scope_initial, &mut set_cf.iter(), &chatgpt);

        // (a) Switching proxy on "account:42" MUST NOT send Proxy A's __cf_bm cookie on Proxy B.
        let scope_proxy_b = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1081"),
            &headers_tok_1,
        );
        assert_ne!(scope_initial, scope_proxy_b);
        assert!(store
            .cookie_header_for_url(&scope_proxy_b, &chatgpt)
            .is_none());

        let scope_direct = resolve_account_scope(Some("account:42"), None, &headers_tok_1);
        assert_ne!(scope_initial, scope_direct);
        assert!(store
            .cookie_header_for_url(&scope_direct, &chatgpt)
            .is_none());

        // (b) Changing installation_id (or chatgpt-account-id) on "account:42" MUST NOT send old user's cookies.
        let headers_new_inst = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"660e8400-e29b-41d4-a716-446655440002"}"#.to_string(),
            ),
        ];
        let scope_new_inst = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_new_inst,
        );
        assert_ne!(scope_initial, scope_new_inst);
        assert!(store
            .cookie_header_for_url(&scope_new_inst, &chatgpt)
            .is_none());

        let headers_new_acct = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-2".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_new_acct = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_new_acct,
        );
        assert_ne!(scope_initial, scope_new_acct);
        assert!(store
            .cookie_header_for_url(&scope_new_acct, &chatgpt)
            .is_none());

        // (c) Rotating Authorization: Bearer <new_access_token> on SAME "account:42", SAME proxy,
        //     and SAME installation_id / chatgpt-account-id DOES preserve warm Cloudflare cookies!
        let headers_tok_2 = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-2-refreshed".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_rotated_tok = resolve_account_scope(
            Some("account:42"),
            Some("SOCKS5://127.0.0.1:1080"),
            &headers_tok_2,
        );
        assert_eq!(scope_initial, scope_rotated_tok);
        assert_eq!(
            store
                .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_proxy_a_user_1; __oailb=lb_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
        );

        // (d) Evicting routing affinity on 529/5xx clears `__oailb` / `__cflb` while keeping `__cf_bm` & `cf_clearance`!
        let set_cflb = [HeaderValue::from_static("__cflb=cflb_worker_9; Path=/")];
        store.set_cookies(&scope_rotated_tok, &mut set_cflb.iter(), &chatgpt);
        store.evict_routing_affinity(&scope_rotated_tok);
        assert_eq!(
            store
                .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
        );
    }
}
