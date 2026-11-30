use std::collections::HashMap;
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
    cached_extra_ca, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    validate_url_policy,
};
use crate::zstd_frame::encode_zstd_frame;

const MAX_POOLED_CLIENTS: usize = 512;
const ZSTD_MIN_BYTES: usize = 64 * 1024;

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
    custom_ca_hash: u64,
    follow_redirects: bool,
    allow_private: bool,
    allow_private_proxy: bool,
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
            if is_blocked_hostname(host) || host.parse::<IpAddr>().is_ok_and(|ip| !is_public_ip(ip))
            {
                return attempt.error("private or non-public upstream address is not allowed");
            }
        }
        attempt.follow()
    })
}

/// Validates proxy URL scheme (`http`, `https`, `socks5`, `socks5h`) and enforces
/// SSRF policy in memory while preserving `socks5` vs `socks5h` as configured.
pub(crate) fn normalize_proxy_url(
    raw: &str,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<String, String> {
    let trimmed = raw.trim();
    let parsed = Url::parse(trimmed).map_err(|e| format!("invalid proxy URL: {e}"))?;
    match parsed.scheme() {
        "http" | "https" | "socks5" | "socks5h" => {}
        other => return Err(format!("unsupported proxy scheme {other}")),
    }
    let normalized = format!("{}{}", parsed.scheme(), &trimmed[parsed.scheme().len()..]);
    let final_url = Url::parse(&normalized).map_err(|e| format!("invalid proxy URL: {e}"))?;
    validate_url_policy(&final_url, allow_private || allow_private_proxy, true)?;
    Ok(normalized)
}

/// Formats `reqwest::Error` with its full `std::error::Error::source` causal chain,
/// prefixing `"connect failed: "` when `err.is_connect()` so Go `clitransport`'s
/// `isPreWriteBridgeError` reliably classifies pre-write connection/proxy failures.
pub fn format_reqwest_error(err: &reqwest::Error) -> String {
    let mut out = String::new();
    if err.is_connect() {
        out.push_str("connect failed: ");
    }
    out.push_str(&err.to_string());
    let mut cur = std::error::Error::source(err);
    while let Some(src) = cur {
        let msg = src.to_string();
        if !msg.is_empty() && !out.contains(&msg) {
            out.push_str(": ");
            out.push_str(&msg);
        }
        cur = src.source();
    }
    out
}

/// Account- and route-aware HTTP client pool aligned with `xai-org/grok-build`:
/// - `reqwest 0.12.28` pinned to `rustls 0.23` (webpki + OS native roots + cached extra CAs)
/// - HTTP/2 with `pool_max_idle_per_host(2)`, 90s idle timeout, `tcp_nodelay(true)`,
///   and 15s/5s HTTP/2 keepalive, with per-request HTTP/1.1 retry on HTTP/2 transport
///   errors (next request automatically resumes HTTP/2)
/// - Per-account isolated connection pools and trusted HTTPS `grok.com` / `x.ai` cookie jars
/// - Optional Zstandard request body compression toward `cli-chat-proxy.grok.com`.
pub struct GrokHttpPool {
    cookies: Arc<GrokCookieStore>,
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
}

impl GrokHttpPool {
    pub fn new(cookies: Arc<GrokCookieStore>) -> Self {
        Self {
            cookies,
            clients: RwLock::new(HashMap::new()),
        }
    }

    fn lookup_cached_client(&self, key: &PoolKey) -> Option<reqwest::Client> {
        self.clients.read().ok()?.get(key).cloned()
    }

    fn store_cached_client(&self, key: PoolKey, client: reqwest::Client) {
        let Ok(mut guard) = self.clients.write() else {
            return;
        };
        if !guard.contains_key(&key) && guard.len() >= MAX_POOLED_CLIENTS {
            if let Some(victim) = guard.keys().next().cloned() {
                guard.remove(&victim);
            }
        }
        guard.insert(key, client);
    }

    fn get_or_build_client(
        &self,
        key: PoolKey,
        extra_certs: &[reqwest::Certificate],
        cache_client: bool,
    ) -> Result<reqwest::Client, String> {
        if cache_client {
            if let Some(client) = self.lookup_cached_client(&key) {
                return Ok(client);
            }
        }

        ensure_rustls_crypto_provider();

        let mut builder = reqwest::Client::builder()
            .use_rustls_tls()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
            ))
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
                builder
                    .proxy(proxy)
                    .dns_resolver(Arc::new(GuardedDnsResolver {
                        allow_private: key.allow_private || key.allow_private_proxy,
                    }))
            }
            None => builder
                .no_proxy()
                .dns_resolver(Arc::new(GuardedDnsResolver {
                    allow_private: key.allow_private,
                })),
        };

        for cert in extra_certs {
            builder = builder.add_root_certificate(cert.clone());
        }

        let client = builder
            .build()
            .map_err(|e| format!("build reqwest client: {e}"))?;

        if cache_client {
            self.store_cached_client(key, client.clone());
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
        let proxy = match spec
            .proxy
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            Some(raw_proxy) => Some(normalize_proxy_url(
                raw_proxy,
                spec.allow_private,
                spec.allow_private_proxy,
            )?),
            None => None,
        };
        validate_url_policy(&parsed_url, spec.allow_private, false)?;

        let method = Method::from_bytes(spec.method.trim().as_bytes())
            .map_err(|e| format!("invalid HTTP method: {e}"))?;
        let scope = resolve_account_scope(spec.cookie_scope.as_deref(), &spec.headers);

        let mut header_map = HeaderMap::new();
        let mut has_content_encoding = false;
        let mut existing_cookies: Vec<String> = Vec::new();
        for (name, value) in &spec.headers {
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            if hn == header::CONTENT_ENCODING {
                has_content_encoding = true;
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

        let joined_existing_cookie =
            (!existing_cookies.is_empty()).then(|| existing_cookies.join("; "));
        let resolved_cookie = if spec.ephemeral {
            joined_existing_cookie
                .as_deref()
                .and_then(|ex| HeaderValue::from_str(ex).ok())
        } else {
            self.cookies.merged_cookie_header_for_url(
                &scope,
                &parsed_url,
                joined_existing_cookie.as_deref(),
            )
        };
        if let Some(cookie_hv) = resolved_cookie {
            header_map.insert(header::COOKIE, cookie_hv);
        }

        let final_body = if should_compress_zstd(
            spec,
            &method,
            &parsed_url,
            has_content_encoding,
            &header_map,
            &body,
        ) {
            header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
            Bytes::from(encode_zstd_frame(&body))
        } else {
            body
        };

        let extra_ca = cached_extra_ca();
        let initial_mode = if spec.force_http1 {
            HttpVersionMode::Http1Only
        } else {
            HttpVersionMode::Http2
        };
        let cache_client = !spec.ephemeral && initial_mode == HttpVersionMode::Http2;
        let client = self.get_or_build_client(
            PoolKey {
                scope: scope.clone(),
                proxy: proxy.clone(),
                http_mode: initial_mode,
                custom_ca_hash: extra_ca.hash,
                follow_redirects: spec.follow_redirects,
                allow_private: spec.allow_private,
                allow_private_proxy: spec.allow_private_proxy,
            },
            &extra_ca.certs,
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
                // Retry this single request over an unpooled HTTP/1.1 client;
                // subsequent requests automatically try pooled HTTP/2 again.
                let fb_client = self.get_or_build_client(
                    PoolKey {
                        scope: scope.clone(),
                        proxy,
                        http_mode: HttpVersionMode::Http1Only,
                        custom_ca_hash: extra_ca.hash,
                        follow_redirects: spec.follow_redirects,
                        allow_private: spec.allow_private,
                        allow_private_proxy: spec.allow_private_proxy,
                    },
                    &extra_ca.certs,
                    false,
                )?;
                fb_client
                    .request(method, parsed_url)
                    .headers(header_map)
                    .body(final_body)
                    .send()
                    .await
                    .map_err(|e| format!("{} (after http1 fallback)", format_reqwest_error(&e)))?
            }
            Err(err) => return Err(format_reqwest_error(&err)),
        };

        if !spec.ephemeral {
            self.cookies
                .record_from_headers(&scope, resp.url(), resp.headers());
        }
        Ok(resp)
    }
}

fn is_json_content_type(headers: &HeaderMap) -> bool {
    headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .and_then(|ct| ct.split(';').next())
        .is_some_and(|media| media.trim().eq_ignore_ascii_case("application/json"))
}

fn should_compress_zstd(
    spec: &HttpRequestSpec,
    method: &Method,
    url: &Url,
    has_content_encoding: bool,
    headers: &HeaderMap,
    body: &Bytes,
) -> bool {
    if !spec.compress_zstd
        || has_content_encoding
        || body.len() < ZSTD_MIN_BYTES
        || *method != Method::POST
        || !is_json_content_type(headers)
    {
        return false;
    }
    let host = url.host_str().unwrap_or_default().to_ascii_lowercase();
    host == "cli-chat-proxy.grok.com" || spec.allow_private
}

fn matches_h2_transport_marker(text: &str) -> bool {
    let lower = text.to_ascii_lowercase();
    lower.contains("http2 error")
        || lower.contains("h2::")
        || lower.contains("http_1_1_required")
        || lower.contains("goaway")
}

fn has_h2_transport_source(err: &dyn std::error::Error) -> bool {
    let mut cur = err.source();
    while let Some(src) = cur {
        if matches_h2_transport_marker(&src.to_string())
            || matches_h2_transport_marker(&format!("{src:?}"))
        {
            return true;
        }
        cur = src.source();
    }
    false
}

fn is_h2_transport_error(err: &reqwest::Error) -> bool {
    has_h2_transport_source(err)
}

fn is_hop_by_hop_header(name: &HeaderName) -> bool {
    matches!(
        name.as_str(),
        "transfer-encoding"
            | "connection"
            | "keep-alive"
            | "proxy-authenticate"
            | "proxy-authorization"
            | "te"
            | "trailers"
            | "upgrade"
    )
}

pub fn response_headers_vec(headers: &HeaderMap) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(headers.len());
    for (k, v) in headers {
        if is_hop_by_hop_header(k) {
            continue;
        }
        if let Ok(s) = v.to_str() {
            out.push((k.as_str().to_string(), s.to_string()));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[derive(Debug)]
    struct OuterErr<'a> {
        msg: &'a str,
        inner: Option<Box<dyn std::error::Error + 'static>>,
    }

    impl std::fmt::Display for OuterErr<'_> {
        fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str(self.msg)
        }
    }

    impl std::error::Error for OuterErr<'_> {
        fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
            self.inner.as_deref()
        }
    }

    #[test]
    fn h2_transport_error_ignores_outer_url_and_matches_source_chain_only() {
        // Outer error contains `/oauth2/token` and `/h2/path`, but inner cause is plain TCP refusal.
        let non_h2 = OuterErr {
            msg: "error sending request for url (https://auth.x.ai/oauth2/h2/token)",
            inner: Some(Box::new(std::io::Error::new(
                std::io::ErrorKind::ConnectionRefused,
                "connection refused",
            ))),
        };
        assert!(!has_h2_transport_source(&non_h2));

        let real_h2 = OuterErr {
            msg: "error sending request",
            inner: Some(Box::new(std::io::Error::other(
                "http2 error: stream error received: HTTP_1_1_REQUIRED",
            ))),
        };
        assert!(has_h2_transport_source(&real_h2));
    }

    #[test]
    fn zstd_compression_requires_application_json_content_type() {
        let spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: "https://cli-chat-proxy.grok.com/v1/responses".to_string(),
            compress_zstd: true,
            ..Default::default()
        };
        let url = Url::parse(&spec.url).unwrap();
        let big = Bytes::from(vec![b'x'; ZSTD_MIN_BYTES]);

        let mut json_hdr = HeaderMap::new();
        json_hdr.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("application/json; charset=utf-8"),
        );
        assert!(should_compress_zstd(
            &spec,
            &Method::POST,
            &url,
            false,
            &json_hdr,
            &big
        ));

        let mut multipart_hdr = HeaderMap::new();
        multipart_hdr.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("multipart/form-data; boundary=abc"),
        );
        assert!(!should_compress_zstd(
            &spec,
            &Method::POST,
            &url,
            false,
            &multipart_hdr,
            &big
        ));
    }

    #[test]
    fn preserves_socks5_and_socks5h_and_preserves_content_length_without_hop_by_hop() {
        assert_eq!(
            normalize_proxy_url("socks5://127.0.0.1:1080", false, true).unwrap(),
            "socks5://127.0.0.1:1080"
        );
        assert_eq!(
            normalize_proxy_url("socks5h://127.0.0.1:1080", false, true).unwrap(),
            "socks5h://127.0.0.1:1080"
        );
        assert!(normalize_proxy_url("socks5://127.0.0.1:1080", false, false).is_err());
        assert!(normalize_proxy_url("ftp://1.1.1.1:21", true, true).is_err());

        let mut hm = HeaderMap::new();
        hm.insert(header::CONTENT_LENGTH, HeaderValue::from_static("1024"));
        hm.insert(
            header::TRANSFER_ENCODING,
            HeaderValue::from_static("chunked"),
        );
        hm.insert(header::CONNECTION, HeaderValue::from_static("keep-alive"));
        let pairs = response_headers_vec(&hm);
        assert_eq!(
            pairs,
            vec![("content-length".to_string(), "1024".to_string())]
        );
    }

    #[tokio::test]
    async fn connect_failure_does_not_misfire_h2_retry_on_oauth2_url_and_prefixes_connect_failed() {
        let tmp_listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let closed_addr = tmp_listener.local_addr().unwrap();
        drop(tmp_listener);

        let pool = GrokHttpPool::new(Arc::new(GrokCookieStore::new()));
        let spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("http://{closed_addr}/oauth2/token"),
            allow_private: true,
            ..Default::default()
        };
        let err = pool.execute(&spec, Bytes::new()).await.unwrap_err();
        assert!(
            err.starts_with("connect failed: "),
            "expected 'connect failed: ' prefix, got: {err}"
        );
        assert!(
            !err.contains("after http1 fallback"),
            "URL containing 'oauth2' must not trigger http1 fallback: {err}"
        );
    }
}
