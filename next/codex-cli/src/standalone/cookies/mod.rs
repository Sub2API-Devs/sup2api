//! Per-account ChatGPT Cloudflare and load-balancer affinity cookie store for standalone CLI.

#[cfg(test)]
mod tests;

use std::collections::{HashMap, HashSet};
use std::sync::RwLock;

use http::{header, HeaderMap, HeaderValue};
use url::Url;

#[cfg(test)]
pub use crate::scope::resolve_account_scope;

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
const ROUTING_AFFINITY_COOKIES: &[&str] = &["__oailb", "__cflb"];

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
