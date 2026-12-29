use std::collections::HashMap;
use std::io::Write;
use std::net::{IpAddr, SocketAddr};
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
use crate::header_order::finalize_outbound_headers;
use crate::session_pool::{is_grok_sampling_endpoint, SessionPool, SessionPoolConfig};
use crate::tls::{
    cached_extra_ca, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    validate_url_policy,
};
use crate::zstd_frame::encode_zstd_frame;

const MAX_POOLED_CLIENTS: usize = 512;
const ZSTD_MIN_BYTES: usize = 64 * 1024;
const ZSTD_LEVEL: i32 = 3;
/// 2 MiB, the largest window `cli-chat-proxy.grok.com` decodes.
const ZSTD_WINDOW_LOG: u32 = 21;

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
    allow_private_upstream: bool,
    allowed_private_proxy_host: Option<String>,
}

fn extract_private_proxy_domain_host(
    proxy_url: Option<&str>,
    allow_private_proxy: bool,
) -> Option<String> {
    if !allow_private_proxy {
        return None;
    }
    let parsed = Url::parse(proxy_url?).ok()?;
    let host = parsed
        .host_str()?
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    if host.is_empty() || host.parse::<IpAddr>().is_ok() {
        return None;
    }
    Some(host.to_ascii_lowercase())
}

impl Resolve for GuardedDnsResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let host = name
            .as_str()
            .trim_start_matches('[')
            .trim_end_matches(']')
            .trim_end_matches('.')
            .to_string();
        let host_lower = host.to_ascii_lowercase();
        let allow_private = self.allow_private_upstream
            || self.allowed_private_proxy_host.as_deref() == Some(host_lower.as_str());
        Box::pin(async move {
            if let Ok(ip) = host.parse::<IpAddr>() {
                if !allow_private && !is_public_ip(ip) {
                    return Err(Box::new(std::io::Error::new(
                        std::io::ErrorKind::PermissionDenied,
                        "private or non-public upstream address is not allowed",
                    ))
                        as Box<dyn std::error::Error + Send + Sync>);
                }
                let iter: Addrs = Box::new(std::iter::once(SocketAddr::new(ip, 0)));
                return Ok(iter);
            }
            if !allow_private && is_blocked_hostname(&host_lower) {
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
/// - Strict HTTP/2 (`pool_max_idle_per_host(2)`, 90s idle timeout, `tcp_nodelay(true)`,
///   and 15s/5s HTTP/2 keepalive) with zero automatic HTTP/1.1 downgrade unless
///   `spec.force_http1` is explicitly requested
/// - Per-account/proxy/identity isolated connection pools and trusted HTTPS `grok.com` / `x.ai` cookie jars
/// - Optional Zstandard request body compression toward `cli-chat-proxy.grok.com`.
pub struct GrokHttpPool {
    cookies: Arc<GrokCookieStore>,
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
    session_pool: Arc<SessionPool>,
}

impl GrokHttpPool {
    pub fn new(cookies: Arc<GrokCookieStore>) -> Self {
        Self {
            cookies,
            clients: RwLock::new(HashMap::new()),
            session_pool: Arc::new(SessionPool::new()),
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

        let allowed_private_proxy_host =
            extract_private_proxy_domain_host(key.proxy.as_deref(), key.allow_private_proxy);
        let resolver = Arc::new(GuardedDnsResolver {
            allow_private_upstream: key.allow_private,
            allowed_private_proxy_host,
        });

        builder = match &key.proxy {
            Some(proxy_url) => {
                let proxy = reqwest::Proxy::all(proxy_url)
                    .map_err(|e| format!("invalid proxy URL: {e}"))?;
                builder.proxy(proxy).dns_resolver(resolver)
            }
            None => builder.no_proxy().dns_resolver(resolver),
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
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );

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
        let use_own_jar = !spec.ephemeral && !caller_keeps_cookies(spec);
        let resolved_cookie = if !use_own_jar {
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

        // Internal bridge-only session-pool config headers; always popped before sending upstream.
        let pool_cfg = SessionPoolConfig::take_from_headers(&mut header_map, spec.from_bridge);
        if !spec.ephemeral
            && method == Method::POST
            && pool_cfg.pool_size > 0
            && is_grok_sampling_endpoint(&parsed_url)
        {
            self.session_pool
                .rewrite_outbound_headers(&scope, &pool_cfg, &mut header_map);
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
            Bytes::from(compress_zstd(&body))
        } else {
            body
        };
        let header_map = finalize_outbound_headers(header_map, spec.from_bridge);

        let extra_ca = cached_extra_ca();
        let http_mode = if spec.force_http1 {
            HttpVersionMode::Http1Only
        } else {
            HttpVersionMode::Http2
        };
        let cache_client = !spec.ephemeral && http_mode == HttpVersionMode::Http2;
        let client = self.get_or_build_client(
            PoolKey {
                scope: scope.clone(),
                proxy,
                http_mode,
                custom_ca_hash: extra_ca.hash,
                follow_redirects: spec.follow_redirects,
                allow_private: spec.allow_private,
                allow_private_proxy: spec.allow_private_proxy,
            },
            &extra_ca.certs,
            cache_client,
        )?;

        let resp = client
            .request(method, parsed_url)
            .headers(header_map)
            .body(final_body)
            .send()
            .await
            .map_err(|err| format_reqwest_error(&err))?;

        if use_own_jar {
            self.cookies
                .record_from_headers(&scope, resp.url(), resp.headers());
        }
        Ok(resp)
    }
}

/// A Hub stores the cookies of its accounts itself and sends them with every call. A second
/// jar here would bring back cookies that the Hub has expired or purged.
const CALLER_COOKIES_HEADER: &str = "x-sub2api-grok-caller-cookies";

fn caller_keeps_cookies(spec: &HttpRequestSpec) -> bool {
    spec.headers
        .iter()
        .any(|(name, _)| name.trim().eq_ignore_ascii_case(CALLER_COOKIES_HEADER))
}

/// Compresses like `request_compression.rs` of `xai-org/grok-build`. The raw-block encoder
/// only steps in when libzstd fails.
fn compress_zstd(body: &[u8]) -> Vec<u8> {
    let compress = || -> std::io::Result<Vec<u8>> {
        let mut encoder = zstd::stream::write::Encoder::new(Vec::new(), ZSTD_LEVEL)?;
        encoder.window_log(ZSTD_WINDOW_LOG)?;
        encoder.write_all(body)?;
        encoder.finish()
    };
    compress().unwrap_or_else(|_| encode_zstd_frame(body))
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

    #[tokio::test]
    async fn guarded_dns_resolver_separates_proxy_from_target_ssrf_and_handles_ipv6_brackets() {
        assert_eq!(
            extract_private_proxy_domain_host(Some("socks5://127.0.0.1:1080"), true),
            None
        );
        assert_eq!(
            extract_private_proxy_domain_host(Some("socks5://[::1]:1080"), true),
            None
        );
        assert_eq!(
            extract_private_proxy_domain_host(Some("http://Grok-Proxy.Internal.:8080"), true),
            Some("grok-proxy.internal".to_string())
        );
        assert_eq!(
            extract_private_proxy_domain_host(Some("http://grok-proxy.internal:8080"), false),
            None
        );

        let resolver = GuardedDnsResolver {
            allow_private_upstream: false,
            allowed_private_proxy_host: Some("localhost".to_string()),
        };

        let pub_v6: Vec<_> = resolver
            .resolve("[2606:4700:4700::1111]".parse().unwrap())
            .await
            .unwrap()
            .collect();
        assert_eq!(pub_v6.len(), 1);
        assert_eq!(
            pub_v6[0].ip(),
            "2606:4700:4700::1111".parse::<IpAddr>().unwrap()
        );

        assert!(resolver.resolve("[::1]".parse().unwrap()).await.is_err());
        assert!(resolver
            .resolve("localhost.".parse().unwrap())
            .await
            .is_ok());
        assert!(resolver
            .resolve("api.localhost".parse().unwrap())
            .await
            .is_err());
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
    fn compressed_bodies_are_small_and_need_at_most_a_2_mib_window() {
        // Larger than the window and highly repetitive.
        let body = br#"{"role":"user","content":"hello grok"},"#.repeat(100_000);
        let packed = compress_zstd(&body);
        assert!(packed.len() < body.len() / 100, "{} bytes", packed.len());
        let mut decoder = zstd::stream::read::Decoder::new(&packed[..]).unwrap();
        decoder.window_log_max(ZSTD_WINDOW_LOG).unwrap();
        let mut out = Vec::new();
        std::io::Read::read_to_end(&mut decoder, &mut out).unwrap();
        assert!(out == body);
    }

    #[test]
    fn a_caller_can_keep_the_cookies_itself() {
        let mut spec = HttpRequestSpec::default();
        assert!(!caller_keeps_cookies(&spec));
        spec.headers
            .push(("X-Sub2api-Grok-Caller-Cookies".into(), "1".into()));
        assert!(caller_keeps_cookies(&spec));
    }

    #[tokio::test]
    async fn only_large_json_bodies_are_compressed_on_the_wire() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let mut seen = Vec::new();
            for _ in 0..2 {
                let (mut sock, _) = listener.accept().await.unwrap();
                let mut buf = Vec::new();
                let mut tmp = [0u8; 16384];
                let (head, body_at) = loop {
                    let n = sock.read(&mut tmp).await.unwrap();
                    assert!(n > 0);
                    buf.extend_from_slice(&tmp[..n]);
                    if let Some(i) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                        break (String::from_utf8(buf[..i].to_vec()).unwrap(), i + 4);
                    }
                };
                let length: usize = head
                    .lines()
                    .find_map(|l| l.strip_prefix("content-length: "))
                    .unwrap()
                    .parse()
                    .unwrap();
                while buf.len() < body_at + length {
                    let n = sock.read(&mut tmp).await.unwrap();
                    assert!(n > 0);
                    buf.extend_from_slice(&tmp[..n]);
                }
                sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                    .await
                    .unwrap();
                seen.push((head, buf[body_at..].to_vec()));
            }
            seen
        });

        let pool = GrokHttpPool::new(Arc::new(GrokCookieStore::new()));
        let large = format!(r#"{{"input":"{}"}}"#, "grok ".repeat(ZSTD_MIN_BYTES)).into_bytes();
        let small = br#"{"input":"hi"}"#.to_vec();
        for body in [&large, &small] {
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{addr}/v1/responses"),
                headers: vec![("content-type".into(), "application/json".into())],
                allow_private: true,
                compress_zstd: true,
                force_http1: true,
                from_bridge: true,
                ..Default::default()
            };
            pool.execute(&spec, Bytes::from(body.clone()))
                .await
                .unwrap();
        }
        let seen = server.await.unwrap();
        assert!(seen[0].0.contains("\r\ncontent-encoding: zstd\r\n"));
        assert!(seen[0].1.len() < large.len() / 50);
        assert!(zstd::stream::decode_all(&seen[0].1[..]).unwrap() == large);
        assert!(!seen[1].0.contains("content-encoding"));
        assert_eq!(seen[1].1, small);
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
