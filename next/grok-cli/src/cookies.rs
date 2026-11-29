use std::collections::HashMap;
use std::sync::RwLock;

use http::{header, HeaderMap, HeaderValue};
use ring::digest::{digest, SHA256};
use url::Url;

const MAX_SCOPES: usize = 512;
const MAX_COOKIES_PER_HOST: usize = 32;

/// Account-scoped cookie jar for trusted xAI / Grok domains (`grok.com`,
/// `*.grok.com`, `x.ai`, `*.x.ai`). Isolates Cloudflare / load-balancer
/// affinity cookies strictly per account scope.
pub struct GrokCookieStore {
    inner: RwLock<HashMap<(String, String), HashMap<String, String>>>,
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

    pub fn record_from_headers(&self, scope: &str, url: &Url, headers: &HeaderMap) {
        let Some(host) = url.host_str() else {
            return;
        };
        if !Self::is_trusted_host(host) {
            return;
        }
        let host_key = host.to_ascii_lowercase();
        let mut updates: Vec<(String, Option<String>)> = Vec::new();
        for val in headers.get_all(header::SET_COOKIE) {
            let Ok(raw) = val.to_str() else {
                continue;
            };
            let mut segments = raw.split(';');
            let first = segments.next().unwrap_or("").trim();
            let Some((name, value)) = first.split_once('=') else {
                continue;
            };
            let name = name.trim();
            if name.is_empty() {
                continue;
            }
            let expired = segments.any(|seg| {
                seg.trim().split_once('=').is_some_and(|(k, v)| {
                    k.trim().eq_ignore_ascii_case("max-age")
                        && v.trim().parse::<i64>().is_ok_and(|n| n <= 0)
                })
            });
            let trimmed_val = value.trim();
            if expired || trimmed_val.is_empty() {
                updates.push((name.to_string(), None));
            } else {
                updates.push((name.to_string(), Some(trimmed_val.to_string())));
            }
        }
        if updates.is_empty() {
            return;
        }
        if let Ok(mut guard) = self.inner.write() {
            let key = (scope.to_string(), host_key);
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
                    Some(value) => {
                        if !jar.contains_key(&name) && jar.len() >= MAX_COOKIES_PER_HOST {
                            continue;
                        }
                        jar.insert(name, value);
                    }
                }
            }
        }
    }

    pub fn cookie_header_for_url(&self, scope: &str, url: &Url) -> Option<HeaderValue> {
        let host = url.host_str()?;
        if !Self::is_trusted_host(host) {
            return None;
        }
        let key = (scope.to_string(), host.to_ascii_lowercase());
        let guard = self.inner.read().ok()?;
        let jar = guard.get(&key)?;
        if jar.is_empty() {
            return None;
        }
        let mut pairs: Vec<(&String, &String)> = jar.iter().collect();
        pairs.sort_by(|a, b| a.0.cmp(b.0));
        let joined = pairs
            .into_iter()
            .map(|(k, v)| format!("{k}={v}"))
            .collect::<Vec<_>>()
            .join("; ");
        HeaderValue::from_str(&joined).ok()
    }
}

/// Resolves an account isolation scope from explicit `cookie_scope`,
/// `x-grok-user-id`, `SHA-256(authorization)`, or `"default"`.
pub fn resolve_account_scope(explicit: Option<&str>, headers: &[(String, String)]) -> String {
    if let Some(s) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        return s.to_string();
    }
    for (k, v) in headers {
        if k.eq_ignore_ascii_case("x-grok-user-id") {
            let trimmed = v.trim();
            if !trimmed.is_empty() {
                return format!("user:{trimmed}");
            }
        }
    }
    for (k, v) in headers {
        if k.eq_ignore_ascii_case("authorization") {
            let trimmed = v.trim();
            if !trimmed.is_empty() {
                let d = digest(&SHA256, trimmed.as_bytes());
                let hex: String = d
                    .as_ref()
                    .iter()
                    .take(12)
                    .map(|b| format!("{b:02x}"))
                    .collect();
                return format!("auth:{hex}");
            }
        }
    }
    "default".to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn isolates_cookies_by_account_scope() {
        let store = GrokCookieStore::new();
        let url = Url::parse("https://cli-chat-proxy.grok.com/v1/responses").unwrap();
        let mut h1 = HeaderMap::new();
        h1.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=tok1; Path=/; HttpOnly"),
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
            "__cf_bm=tok1"
        );
        assert_eq!(
            store
                .cookie_header_for_url("account:2", &url)
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=tok2"
        );
        let untrusted = Url::parse("https://example.com/v1/responses").unwrap();
        assert!(store
            .cookie_header_for_url("account:1", &untrusted)
            .is_none());
    }
}
