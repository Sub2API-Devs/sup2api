use std::collections::{HashMap, HashSet};
use std::io::{Cursor, Read};
use std::net::IpAddr;
use std::sync::{Arc, RwLock};
use std::time::Duration;

use bytes::Bytes;
use flate2::read::MultiGzDecoder;
use http::{header, HeaderMap, HeaderName, HeaderValue, Method};
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect::Policy;
use serde::{Deserialize, Serialize};
use tokio::net::lookup_host;
use url::Url;

use crate::cookies::{resolve_account_scope, ChatGptCookieStore};
use crate::tls::{
    check_and_resolve_url, ensure_rustls_crypto_provider, hash_custom_ca, is_blocked_hostname,
    is_public_ip, is_tls_protocol_negotiation_error, load_custom_ca_pem,
};
use crate::zstd_frame::encode_zstd_frame;

const MAX_POOLED_CLIENTS: usize = 512;
const MAX_RUSTLS_FALLBACK_ORIGINS: usize = 512;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum TlsBackend {
    NativeDefault,
    Rustls,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct PoolKey {
    scope: String,
    proxy: Option<String>,
    tls: TlsBackend,
    custom_ca_hash: u64,
    follow_redirects: bool,
    allow_private: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct HttpRequestSpec {
    pub method: String,
    pub url: String,
    #[serde(default)]
    pub headers: Vec<(String, String)>,
    #[serde(default)]
    pub proxy: Option<String>,
    #[serde(default)]
    pub follow_redirects: bool,
    #[serde(default)]
    pub allow_private: bool,
    #[serde(default)]
    pub allow_private_proxy: bool,
    #[serde(default)]
    pub compress_zstd: bool,
    #[serde(default)]
    pub cookie_scope: Option<String>,
    #[serde(default)]
    pub ephemeral: bool,
    #[serde(default)]
    pub from_bridge: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HttpResponseMeta {
    pub status: u16,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub version: String,
    pub headers: Vec<(String, String)>,
}

struct GuardedDnsResolver {
    allow_private: bool,
}

impl Resolve for GuardedDnsResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let allow_private = self.allow_private;
        let host = name.as_str().trim_end_matches('.').to_string();
        Box::pin(async move {
            if !allow_private && is_blocked_hostname(&host) {
                return Err(Box::new(std::io::Error::new(
                    std::io::ErrorKind::PermissionDenied,
                    "private or non-public upstream address is not allowed",
                ))
                    as Box<dyn std::error::Error + Send + Sync>);
            }
            let addrs: Vec<_> = lookup_host((host.as_str(), 0)).await?.collect();
            if addrs.is_empty() {
                return Err(Box::new(std::io::Error::other(format!(
                    "resolve {host}: no addresses"
                ))));
            }
            if !allow_private && addrs.iter().any(|sa| !is_public_ip(sa.ip())) {
                return Err(Box::new(std::io::Error::new(
                    std::io::ErrorKind::PermissionDenied,
                    "private or non-public upstream address is not allowed",
                )));
            }
            let iter: Addrs = Box::new(addrs.into_iter());
            Ok(iter)
        })
    }
}

fn build_redirect_policy(follow_redirects: bool, allow_private: bool) -> Policy {
    if !follow_redirects {
        return Policy::none();
    }
    Policy::custom(move |attempt| {
        if attempt.previous().len() >= 10 {
            return attempt.error("too many redirects");
        }
        let u = attempt.url();
        if !matches!(u.scheme(), "http" | "https") {
            return attempt.error("unsupported redirect scheme");
        }
        if !u.username().is_empty() || u.password().is_some() {
            return attempt.error("invalid URL: embedded credentials are not allowed");
        }
        if !allow_private {
            let host = u
                .host_str()
                .unwrap_or_default()
                .trim_start_matches('[')
                .trim_end_matches(']')
                .trim_end_matches('.');
            if is_blocked_hostname(host) {
                return attempt.error("private or non-public upstream address is not allowed");
            }
            if let Ok(ip) = host.parse::<IpAddr>() {
                if !is_public_ip(ip) {
                    return attempt.error("private or non-public upstream address is not allowed");
                }
            }
        }
        attempt.follow()
    })
}

/// Account- and route-aware HTTP client pool aligned with `codex-rs/http-client`.
pub struct CodexHttpPool {
    cookies: Arc<ChatGptCookieStore>,
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
    rustls_origins: RwLock<HashSet<(String, Option<String>)>>,
}

impl CodexHttpPool {
    pub fn new(cookies: Arc<ChatGptCookieStore>) -> Self {
        Self {
            cookies,
            clients: RwLock::new(HashMap::new()),
            rustls_origins: RwLock::new(HashSet::new()),
        }
    }

    pub fn cookies(&self) -> &Arc<ChatGptCookieStore> {
        &self.cookies
    }

    fn origin_key(url: &Url) -> String {
        format!(
            "{}://{}:{}",
            url.scheme(),
            url.host_str().unwrap_or_default().to_ascii_lowercase(),
            url.port_or_known_default().unwrap_or(0)
        )
    }

    fn select_tls_backend(
        &self,
        url: &Url,
        proxy: &Option<String>,
        has_custom_ca: bool,
    ) -> TlsBackend {
        if has_custom_ca {
            return TlsBackend::Rustls;
        }
        let key = (Self::origin_key(url), proxy.clone());
        if let Ok(guard) = self.rustls_origins.read() {
            if guard.contains(&key) {
                return TlsBackend::Rustls;
            }
        }
        TlsBackend::NativeDefault
    }

    fn mark_rustls_fallback(&self, url: &Url, proxy: &Option<String>) {
        if let Ok(mut guard) = self.rustls_origins.write() {
            let key = (Self::origin_key(url), proxy.clone());
            if !guard.contains(&key) && guard.len() >= MAX_RUSTLS_FALLBACK_ORIGINS {
                if let Some(victim) = guard.iter().next().cloned() {
                    guard.remove(&victim);
                }
            }
            guard.insert(key);
        }
    }

    fn get_or_build_client(
        &self,
        key: PoolKey,
        custom_ca: Option<&[u8]>,
        cache_client: bool,
    ) -> Result<reqwest::Client, String> {
        if cache_client {
            if let Ok(guard) = self.clients.read() {
                if let Some(client) = guard.get(&key) {
                    return Ok(client.clone());
                }
            }
        }

        let mut builder = reqwest::Client::builder()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
            ))
            .pool_idle_timeout(Duration::from_secs(90));

        builder = match &key.proxy {
            Some(proxy_url) => {
                let proxy = reqwest::Proxy::all(proxy_url)
                    .map_err(|e| format!("invalid proxy URL: {e}"))?;
                builder.proxy(proxy)
            }
            None => builder
                .no_proxy()
                .dns_resolver(Arc::new(GuardedDnsResolver {
                    allow_private: key.allow_private,
                })),
        };

        if key.tls == TlsBackend::Rustls {
            ensure_rustls_crypto_provider();
            builder = builder.use_rustls_tls();
            if let Some(pem) = custom_ca {
                let certs = reqwest::Certificate::from_pem_bundle(pem)
                    .map_err(|e| format!("load custom CA PEM bundle: {e}"))?;
                for cert in certs {
                    builder = builder.add_root_certificate(cert);
                }
            }
        }

        let client = builder
            .build()
            .map_err(|e| format!("build reqwest client: {e}"))?;

        if cache_client {
            if let Ok(mut guard) = self.clients.write() {
                if !guard.contains_key(&key) && guard.len() >= MAX_POOLED_CLIENTS {
                    if let Some(victim) = guard.keys().next().cloned() {
                        guard.remove(&victim);
                    }
                }
                guard.insert(key, client.clone());
            }
        }
        Ok(client)
    }

    pub async fn execute(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
    ) -> Result<reqwest::Response, String> {
        let parsed_url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
        if !matches!(parsed_url.scheme(), "http" | "https") {
            return Err(format!("unsupported HTTP scheme {}", parsed_url.scheme()));
        }
        let proxy = spec
            .proxy
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToString::to_string);
        if let Some(ref p) = proxy {
            let proxy_parsed = Url::parse(p).map_err(|e| format!("invalid proxy URL: {e}"))?;
            check_and_resolve_url(
                &proxy_parsed,
                spec.allow_private || spec.allow_private_proxy,
                false,
                true,
            )
            .await?;
        }
        check_and_resolve_url(&parsed_url, spec.allow_private, proxy.is_some(), false).await?;

        let method = Method::from_bytes(spec.method.trim().as_bytes())
            .map_err(|e| format!("invalid HTTP method: {e}"))?;
        let scope = resolve_account_scope(spec.cookie_scope.as_deref(), &spec.headers);

        let mut header_map = HeaderMap::new();
        let mut has_content_encoding = false;
        let mut has_accept_encoding = false;
        let mut existing_cookies: Vec<String> = Vec::new();
        for (name, value) in &spec.headers {
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            if hn == header::CONTENT_ENCODING {
                has_content_encoding = true;
            } else if hn == header::ACCEPT_ENCODING {
                has_accept_encoding = true;
            } else if hn == header::COOKIE {
                let trimmed = value.trim();
                if !trimmed.is_empty() {
                    existing_cookies.push(trimmed.to_string());
                }
                continue;
            }
            let hv = HeaderValue::from_str(value)
                .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
            header_map.append(hn, hv);
        }

        if !has_accept_encoding {
            let ae = if spec.from_bridge {
                HeaderValue::from_static("gzip, zstd")
            } else {
                HeaderValue::from_static("gzip")
            };
            header_map.insert(header::ACCEPT_ENCODING, ae);
        }
        let joined_existing_cookie = if existing_cookies.is_empty() {
            None
        } else {
            Some(existing_cookies.join("; "))
        };
        if !spec.ephemeral {
            if let Some(cookie_hv) = self.cookies.merged_cookie_header_for_url(
                &scope,
                &parsed_url,
                joined_existing_cookie.as_deref(),
            ) {
                header_map.insert(header::COOKIE, cookie_hv);
            }
        } else if let Some(ref ex) = joined_existing_cookie {
            if let Ok(cookie_hv) = HeaderValue::from_str(ex) {
                header_map.insert(header::COOKIE, cookie_hv);
            }
        }

        let final_body =
            if should_compress_zstd(spec, &method, &parsed_url, has_content_encoding, &body) {
                let compressed = encode_zstd_frame(&body);
                header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                Bytes::from(compressed)
            } else {
                body
            };

        let custom_ca = load_custom_ca_pem()?;
        let ca_hash = hash_custom_ca(custom_ca.as_deref());
        let initial_tls = self.select_tls_backend(&parsed_url, &proxy, custom_ca.is_some());
        let cache_client = !spec.ephemeral;
        let client = self.get_or_build_client(
            PoolKey {
                scope: scope.clone(),
                proxy: proxy.clone(),
                tls: initial_tls,
                custom_ca_hash: ca_hash,
                follow_redirects: spec.follow_redirects,
                allow_private: spec.allow_private,
            },
            custom_ca.as_deref(),
            cache_client,
        )?;

        let send_once = |c: reqwest::Client| {
            let m = method.clone();
            let u = parsed_url.clone();
            let h = header_map.clone();
            let b = final_body.clone();
            async move { c.request(m, u).headers(h).body(b).send().await }
        };

        let resp = match send_once(client).await {
            Ok(resp) => resp,
            Err(err)
                if initial_tls == TlsBackend::NativeDefault
                    && err.is_connect()
                    && is_tls_protocol_negotiation_error(&format!("{err:?} {err}")) =>
            {
                self.mark_rustls_fallback(&parsed_url, &proxy);
                let fallback_client = self.get_or_build_client(
                    PoolKey {
                        scope: scope.clone(),
                        proxy,
                        tls: TlsBackend::Rustls,
                        custom_ca_hash: ca_hash,
                        follow_redirects: spec.follow_redirects,
                        allow_private: spec.allow_private,
                    },
                    custom_ca.as_deref(),
                    cache_client,
                )?;
                send_once(fallback_client)
                    .await
                    .map_err(|e| format!("upstream request failed after rustls fallback: {e}"))?
            }
            Err(err) => return Err(format!("upstream request failed: {err}")),
        };

        if !spec.ephemeral {
            self.cookies
                .record_header_map(&scope, resp.url(), resp.headers());
        }
        Ok(resp)
    }
}

/// Reads an HTTP response body, transparently decoding `Content-Encoding: gzip`.
pub async fn read_decoded_body(resp: reqwest::Response) -> Result<Vec<u8>, String> {
    let is_gzip = resp
        .headers()
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.eq_ignore_ascii_case("gzip"))
        .unwrap_or(false);
    let raw = resp
        .bytes()
        .await
        .map_err(|e| format!("read upstream response body: {e}"))?;
    if is_gzip {
        let mut dec = MultiGzDecoder::new(Cursor::new(raw));
        let mut out = Vec::new();
        dec.read_to_end(&mut out)
            .map_err(|e| format!("gunzip upstream response: {e}"))?;
        Ok(out)
    } else {
        Ok(raw.to_vec())
    }
}

fn should_compress_zstd(
    spec: &HttpRequestSpec,
    method: &Method,
    url: &Url,
    has_content_encoding: bool,
    body: &Bytes,
) -> bool {
    if has_content_encoding || body.is_empty() || *method != Method::POST {
        return false;
    }
    spec.compress_zstd || url.path().ends_with("/backend-api/codex/responses")
}

pub fn response_headers_vec(headers: &HeaderMap) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(headers.len());
    for (name, value) in headers {
        if matches!(
            *name,
            header::TRANSFER_ENCODING | header::CONTENT_LENGTH | header::CONNECTION
        ) {
            continue;
        }
        if let Ok(s) = value.to_str() {
            out.push((name.as_str().to_string(), s.to_string()));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn compresses_codex_responses_post_when_uncompressed() {
        let spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: "https://chatgpt.com/backend-api/codex/responses".to_string(),
            headers: vec![],
            proxy: None,
            follow_redirects: false,
            allow_private: false,
            allow_private_proxy: false,
            compress_zstd: true,
            cookie_scope: None,
            ephemeral: false,
            from_bridge: true,
        };
        let url = Url::parse(&spec.url).unwrap();
        let body =
            Bytes::from_static(br#"{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}"#);
        assert!(should_compress_zstd(
            &spec,
            &Method::POST,
            &url,
            false,
            &body
        ));
        assert!(!should_compress_zstd(
            &spec,
            &Method::POST,
            &url,
            true,
            &body
        ));
    }
}
