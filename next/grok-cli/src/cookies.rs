use std::collections::{HashMap, HashSet};
use std::sync::RwLock;

use http::{header, HeaderMap, HeaderValue};
use ring::digest::{digest, SHA256};
use url::Url;

const MAX_SCOPES: usize = 512;
const MAX_COOKIES_PER_HOST: usize = 32;
const MAX_COOKIE_VALUE_BYTES: usize = 4096;

/// Account-scoped cookie jar for trusted HTTPS xAI / Grok domains (`grok.com`,
/// `*.grok.com`, `x.ai`, `*.x.ai`). Isolates Cloudflare / load-balancer
/// affinity cookies strictly per account scope.
pub struct GrokCookieStore {
    inner: RwLock<HashMap<(String, String), HashMap<String, String>>>,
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

fn parse_set_cookie_entry(raw: &str) -> Option<(String, Option<String>)> {
    let mut segments = raw.split(';');
    let first = segments.next()?.trim();
    let (name, value) = first.split_once('=')?;
    let name = name.trim();
    if name.is_empty() {
        return None;
    }
    let expired = segments.any(|seg| {
        seg.trim().split_once('=').is_some_and(|(k, v)| {
            k.trim().eq_ignore_ascii_case("max-age")
                && v.trim().parse::<i64>().is_ok_and(|n| n <= 0)
        })
    });
    if expired {
        return Some((name.to_string(), None));
    }
    let trimmed_val = value.trim();
    if trimmed_val.len() > MAX_COOKIE_VALUE_BYTES {
        return None;
    }
    let val_opt = (!trimmed_val.is_empty()).then(|| trimmed_val.to_string());
    Some((name.to_string(), val_opt))
}

impl GrokCookieStore {
    pub fn new() -> Self {
        Self {
            inner: RwLock::new(HashMap::new()),
        }
    }

    pub fn is_trusted_host(host: &str) -> bool {
        let h = host.trim().to_ascii_lowercase();
        h == "grok.com" || h.ends_with(".grok.com") || h == "x.ai" || h.ends_with(".x.ai")
    }

    pub fn is_trusted_grok_url(url: &Url) -> bool {
        url.scheme() == "https" && url.host_str().is_some_and(Self::is_trusted_host)
    }

    pub fn record_from_headers(&self, scope: &str, url: &Url, headers: &HeaderMap) {
        if !Self::is_trusted_grok_url(url) {
            return;
        }
        let Some(host) = url.host_str() else {
            return;
        };
        let updates: Vec<(String, Option<String>)> = headers
            .get_all(header::SET_COOKIE)
            .iter()
            .filter_map(|val| val.to_str().ok())
            .filter_map(parse_set_cookie_entry)
            .collect();
        if updates.is_empty() {
            return;
        }
        let Ok(mut guard) = self.inner.write() else {
            return;
        };
        let key = (scope.to_string(), host.to_ascii_lowercase());
        if !guard.contains_key(&key) && guard.len() >= MAX_SCOPES {
            if let Some(evict_key) = guard.keys().next().cloned() {
                guard.remove(&evict_key);
            }
        }
        let jar = guard.entry(key).or_default();
        for (name, value_opt) in updates {
            match value_opt {
                None => {
                    jar.remove(&name);
                }
                Some(value) if jar.contains_key(&name) || jar.len() < MAX_COOKIES_PER_HOST => {
                    jar.insert(name, value);
                }
                Some(_) => {}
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
        if !Self::is_trusted_grok_url(url) {
            return fallback();
        }
        let Some(host) = url.host_str().map(str::to_ascii_lowercase) else {
            return fallback();
        };
        let Ok(guard) = self.inner.read() else {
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

fn find_header_value<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

/// Resolves an account isolation scope from explicit `cookie_scope`,
/// `x-grok-user-id`, `SHA-256(authorization)`, or `"default"`.
pub fn resolve_account_scope(explicit: Option<&str>, headers: &[(String, String)]) -> String {
    if let Some(s) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        return s.to_string();
    }
    if let Some(uid) = find_header_value(headers, "x-grok-user-id") {
        return format!("user:{uid}");
    }
    if let Some(auth) = find_header_value(headers, "authorization") {
        let d = digest(&SHA256, auth.as_bytes());
        return format!("auth:{}", hex_encode(&d.as_ref()[..12]));
    }
    "default".to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn isolates_cookies_by_account_scope_requires_https_and_merges_existing() {
        let store = GrokCookieStore::new();
        let url = Url::parse("https://cli-chat-proxy.grok.com/v1/responses").unwrap();
        let mut h1 = HeaderMap::new();
        h1.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=tok1; Path=/; HttpOnly"),
        );
        h1.append(
            header::SET_COOKIE,
            HeaderValue::from_static("cf_clearance=clr1; Path=/"),
        );
        store.record_from_headers("account:1", &url, &h1);

        let mut h2 = HeaderMap::new();
        h2.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=tok2; Path=/; HttpOnly"),
        );
        store.record_from_headers("account:2", &url, &h2);

        assert_eq!(
            store
                .cookie_header_for_url("account:1", &url)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=tok1; cf_clearance=clr1"
        );
        assert_eq!(
            store
                .merged_cookie_header_for_url(
                    "account:1",
                    &url,
                    Some("__cf_bm=caller_override; custom=1")
                )
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=caller_override; custom=1; cf_clearance=clr1"
        );
        assert_eq!(
            store
                .cookie_header_for_url("account:2", &url)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=tok2"
        );

        // Plain HTTP is never trusted for recording or sending jar cookies.
        let insecure = Url::parse("http://cli-chat-proxy.grok.com/v1/responses").unwrap();
        assert!(store
            .cookie_header_for_url("account:1", &insecure)
            .is_none());
        store.record_from_headers("account:3", &insecure, &h1);
        assert!(store.cookie_header_for_url("account:3", &url).is_none());

        let untrusted = Url::parse("https://example.com/v1/responses").unwrap();
        assert!(store
            .cookie_header_for_url("account:1", &untrusted)
            .is_none());
    }
}
