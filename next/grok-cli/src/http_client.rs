use std::collections::{HashMap, HashSet};
use std::net::IpAddr;
use std::sync::{Arc, RwLock};
use std::time::Duration;

use bytes::Bytes;
use http::{header, HeaderMap, HeaderName, HeaderValue, Method};
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect::Policy;
use serde::{Deserialize, Serialize};
use tokio::net::lookup_host;
use url::Url;

use crate::cookies::{resolve_account_scope, GrokCookieStore};
use crate::tls::{
    check_and_resolve_url, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    load_custom_ca_pem,
};
use crate::zstd_frame::encode_zstd_frame;

const MAX_POOLED_CLIENTS: usize = 512;
const MAX_HTTP1_FALLBACK_ORIGINS: usize = 512;
const ZSTD_MIN_BYTES: usize = 1024;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum HttpVersionMode {
    Http2,
    Http1Only,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct PoolKey {
    scope: String,
    proxy: Option<String>,
    http_mode: HttpVersionMode,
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
    pub force_http1: bool,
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

/// Account- and route-aware HTTP client pool aligned with `xai-org/grok-build`:
/// - `reqwest 0.12.28` pinned to `rustls 0.23` (webpki + OS native roots + `GROK_EXTRA_CA_BUNDLE`)
/// - HTTP/2 with `pool_max_idle_per_host(2)`, 90s idle timeout, 10s connect timeout,
///   `tcp_nodelay(true)`, and 15s/5s HTTP/2 keepalive, with per-origin HTTP/1.1 fallback
/// - Per-account isolated connection pools and trusted `grok.com` / `x.ai` cookie jars
/// - Optional Zstandard request body compression toward `cli-chat-proxy.grok.com`.
pub struct GrokHttpPool {
    cookies: Arc<GrokCookieStore>,
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
    http1_origins: RwLock<HashSet<(String, Option<String>)>>,
}

impl GrokHttpPool {
    pub fn new(cookies: Arc<GrokCookieStore>) -> Self {
        Self {
            cookies,
            clients: RwLock::new(HashMap::new()),
            http1_origins: RwLock::new(HashSet::new()),
        }
    }

    #[allow(dead_code)]
    pub fn cookies(&self) -> &Arc<GrokCookieStore> {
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

    fn select_http_mode(
        &self,
        url: &Url,
        proxy: &Option<String>,
        force_http1: bool,
    ) -> HttpVersionMode {
        if force_http1 {
            return HttpVersionMode::Http1Only;
        }
        let key = (Self::origin_key(url), proxy.clone());
        if let Ok(guard) = self.http1_origins.read() {
            if guard.contains(&key) {
                return HttpVersionMode::Http1Only;
            }
        }
        HttpVersionMode::Http2
    }

    fn mark_http1_fallback(&self, url: &Url, proxy: &Option<String>) {
        if let Ok(mut guard) = self.http1_origins.write() {
            let key = (Self::origin_key(url), proxy.clone());
            if !guard.contains(&key) && guard.len() >= MAX_HTTP1_FALLBACK_ORIGINS {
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
        if cache_client && custom_ca.is_none() {
            if let Ok(guard) = self.clients.read() {
                if let Some(client) = guard.get(&key) {
                    return Ok(client.clone());
                }
            }
        }

        ensure_rustls_crypto_provider();

        let mut builder = reqwest::Client::builder()
            .use_rustls_tls()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
            ))
            .connect_timeout(Duration::from_secs(10))
            .tcp_nodelay(true);

        builder = match key.http_mode {
            HttpVersionMode::Http2 => builder
                .pool_max_idle_per_host(2)
                .pool_idle_timeout(Duration::from_secs(90))
                .http2_keep_alive_interval(Duration::from_secs(15))
                .http2_keep_alive_timeout(Duration::from_secs(5))
                .http2_keep_alive_while_idle(true),
            HttpVersionMode::Http1Only => builder
                .http1_only()
                .pool_max_idle_per_host(0)
                .pool_idle_timeout(Duration::from_secs(0)),
        };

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

        if let Some(pem) = custom_ca {
            let certs = reqwest::Certificate::from_pem_bundle(pem)
                .map_err(|e| format!("load custom CA PEM bundle: {e}"))?;
            for cert in certs {
                builder = builder.add_root_certificate(cert);
            }
        }

        let client = builder
            .build()
            .map_err(|e| format!("build reqwest client: {e}"))?;

        if cache_client && custom_ca.is_none() {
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
            if !matches!(
                proxy_parsed.scheme(),
                "http" | "https" | "socks5" | "socks5h"
            ) {
                return Err(format!(
                    "unsupported proxy scheme {}",
                    proxy_parsed.scheme()
                ));
            }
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
        let mut has_cookie = false;
        for (name, value) in &spec.headers {
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            if hn == header::CONTENT_ENCODING {
                has_content_encoding = true;
            } else if hn == header::ACCEPT_ENCODING {
                has_accept_encoding = true;
            } else if hn == header::COOKIE {
                has_cookie = true;
            }
            let hv = HeaderValue::from_str(value)
                .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
            header_map.append(hn, hv);
        }

        if !has_accept_encoding && spec.from_bridge {
            header_map.insert(header::ACCEPT_ENCODING, HeaderValue::from_static("gzip"));
        }
        if !has_cookie && !spec.ephemeral {
            if let Some(cookie_hv) = self.cookies.cookie_header_for_url(&scope, &parsed_url) {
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
        let initial_mode = self.select_http_mode(&parsed_url, &proxy, spec.force_http1);
        let cache_client = !spec.ephemeral;
        let client = self.get_or_build_client(
            PoolKey {
                scope: scope.clone(),
                proxy: proxy.clone(),
                http_mode: initial_mode,
                follow_redirects: spec.follow_redirects,
                allow_private: spec.allow_private,
            },
            custom_ca.as_deref(),
            cache_client,
        )?;

        let resp_res = client
            .request(method.clone(), parsed_url.clone())
            .headers(header_map.clone())
            .body(final_body.clone())
            .send()
            .await;

        let resp = match resp_res {
            Ok(r) => r,
            Err(err) if initial_mode == HttpVersionMode::Http2 && is_h2_transport_error(&err) => {
                self.mark_http1_fallback(&parsed_url, &proxy);
                let fb_client = self.get_or_build_client(
                    PoolKey {
                        scope: scope.clone(),
                        proxy,
                        http_mode: HttpVersionMode::Http1Only,
                        follow_redirects: spec.follow_redirects,
                        allow_private: spec.allow_private,
                    },
                    custom_ca.as_deref(),
                    cache_client,
                )?;
                fb_client
                    .request(method, parsed_url)
                    .headers(header_map)
                    .body(final_body)
                    .send()
                    .await
                    .map_err(|e| format!("http1 fallback request failed: {e}"))?
            }
            Err(err) => return Err(format!("request failed: {err}")),
        };

        if !spec.ephemeral {
            self.cookies
                .record_from_headers(&scope, resp.url(), resp.headers());
        }
        Ok(resp)
    }
}

fn should_compress_zstd(
    spec: &HttpRequestSpec,
    method: &Method,
    url: &Url,
    has_content_encoding: bool,
    body: &Bytes,
) -> bool {
    if !spec.compress_zstd || has_content_encoding || body.len() < ZSTD_MIN_BYTES {
        return false;
    }
    if *method != Method::POST {
        return false;
    }
    let host = url.host_str().unwrap_or_default().to_ascii_lowercase();
    host == "cli-chat-proxy.grok.com" || spec.allow_private
}

fn is_h2_transport_error(err: &reqwest::Error) -> bool {
    let msg = format!("{err:?}").to_ascii_lowercase();
    msg.contains("http2") || msg.contains("h2") || msg.contains("goaway")
}

pub fn response_headers_vec(headers: &HeaderMap) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(headers.len());
    for (k, v) in headers {
        if let Ok(s) = v.to_str() {
            out.push((k.as_str().to_string(), s.to_string()));
        }
    }
    out
}
