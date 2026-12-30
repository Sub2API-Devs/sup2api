use std::collections::HashMap;
use std::io::{self, Write};
use std::net::SocketAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, OnceLock, RwLock};
use std::time::Duration;

use bytes::Bytes;
use http::{header, HeaderMap, HeaderName, HeaderValue, Method};
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect::Policy;
use serde::{Deserialize, Serialize};
use subhub_net_policy::{
    check_lookup_host, check_proxied_target, check_resolved_addrs, clean_host,
    extract_private_proxy_domain_host, is_redirect_target_allowed, validate_url_policy,
    MAX_REDIRECTS,
};
use tokio::net::lookup_host;
use url::Url;

use crate::account_scope::resolve_account_scope;
use crate::header_order::finalize_outbound_headers;
use crate::session_pool::{header_str, SessionPool, SessionPoolConfig};
use crate::tls::{cached_extra_ca, ensure_rustls_crypto_provider};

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

/// The official client uses one HTTP client for model requests
/// (`xai-grok-sampler/src/shared_http.rs`) and another for everything else
/// (`xai-grok-http/src/lib.rs`), with different connection settings.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
enum ClientProfile {
    Sampling,
    General,
}

impl ClientProfile {
    fn for_url(url: &Url) -> Self {
        if is_grok_sampling_endpoint(url) {
            Self::Sampling
        } else {
            Self::General
        }
    }

    /// Only connecting is limited; a request as a whole never is (CONTRACTS §112.16).
    fn configure(
        self,
        builder: reqwest::ClientBuilder,
        http_mode: HttpVersionMode,
    ) -> reqwest::ClientBuilder {
        let secs = Duration::from_secs;
        let builder = match self {
            Self::Sampling => builder
                .connect_timeout(secs(10))
                .pool_max_idle_per_host(2)
                .pool_idle_timeout(secs(90))
                .http2_keep_alive_interval(secs(15))
                .http2_keep_alive_timeout(secs(5)),
            Self::General => builder
                .connect_timeout(secs(30))
                .pool_idle_timeout(secs(30))
                .http2_keep_alive_interval(secs(20))
                .http2_keep_alive_timeout(secs(10))
                .tcp_keepalive(secs(30)),
        }
        .http2_keep_alive_while_idle(true)
        .tcp_nodelay(true);
        match http_mode {
            HttpVersionMode::Http2 => builder,
            HttpVersionMode::Http1Only => builder
                .http1_only()
                .pool_max_idle_per_host(0)
                .pool_idle_timeout(Duration::ZERO),
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct PoolKey {
    profile: ClientProfile,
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
    /// Set by this CLI's own model calls to have `x-grok-turn-idx` counted. It holds the
    /// turn once counted, so a repeated attempt that shares it stays in the same turn.
    /// Bridge callers cannot set it: they count turns themselves.
    #[serde(skip)]
    pub turn: Option<Arc<OnceLock<u64>>>,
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

async fn resolve_guarded(host: &str, allow_private: bool) -> io::Result<Vec<SocketAddr>> {
    if let Some(ip) = check_lookup_host(host, allow_private)? {
        return Ok(vec![SocketAddr::new(ip, 0)]);
    }
    let addrs: Vec<_> = lookup_host((host, 0)).await?.collect();
    check_resolved_addrs(host, &addrs, allow_private)?;
    Ok(addrs)
}

impl Resolve for GuardedDnsResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let host = clean_host(name.as_str()).to_string();
        let allow_private = self.allow_private_upstream
            || self
                .allowed_private_proxy_host
                .as_deref()
                .is_some_and(|proxy| host.eq_ignore_ascii_case(proxy));
        Box::pin(async move {
            let addrs = resolve_guarded(&host, allow_private).await?;
            Ok(Box::new(addrs.into_iter()) as Addrs)
        })
    }
}

fn build_redirect_policy(
    follow_redirects: bool,
    allow_private: bool,
    allowed_private_proxy_host: Option<String>,
) -> Policy {
    if !follow_redirects {
        return Policy::none();
    }
    Policy::custom(move |attempt| {
        if attempt.previous().len() >= MAX_REDIRECTS {
            return attempt.error("too many redirects");
        }
        if let Err(msg) = is_redirect_target_allowed(
            attempt.url(),
            allow_private,
            allowed_private_proxy_host.as_deref(),
        ) {
            return attempt.error(msg);
        }
        attempt.follow()
    })
}

/// Validates a proxy URL and lowercases its scheme. `socks5` and `socks5h` are dialed as
/// configured, never turned into each other (CONTRACTS §143.1).
pub(crate) fn normalize_proxy_url(
    raw: &str,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<String, String> {
    subhub_net_policy::normalize_proxy_url(raw, allow_private || allow_private_proxy)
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

struct PooledClient {
    client: reqwest::Client,
    last_used: AtomicU64,
}

/// Account- and route-aware HTTP client pool aligned with `xai-org/grok-build`:
/// - `reqwest` on `rustls` (webpki + OS native roots + cached extra CAs)
/// - Connection settings per `ClientProfile`, without automatic HTTP/1.1 downgrade unless
///   `spec.force_http1` is explicitly requested
/// - Connection pools isolated per account, proxy and identity. Like the official client
///   it has no cookie jar: only a `cookie` header given by the caller is sent
/// - Optional Zstandard compression of model requests toward `cli-chat-proxy.grok.com`.
#[derive(Default)]
pub struct GrokHttpPool {
    clients: RwLock<HashMap<PoolKey, PooledClient>>,
    /// Counts client uses; orders `PooledClient::last_used`.
    clock: AtomicU64,
    session_pool: SessionPool,
}

impl GrokHttpPool {
    pub fn new() -> Self {
        Self::default()
    }

    fn tick(&self) -> u64 {
        self.clock.fetch_add(1, Ordering::Relaxed)
    }

    fn lookup_cached_client(&self, key: &PoolKey) -> Option<reqwest::Client> {
        let guard = self.clients.read().ok()?;
        let entry = guard.get(key)?;
        entry.last_used.store(self.tick(), Ordering::Relaxed);
        Some(entry.client.clone())
    }

    /// Caches `client`; a full cache drops its least recently used client.
    fn store_cached_client(&self, key: PoolKey, client: reqwest::Client) {
        let Ok(mut guard) = self.clients.write() else {
            return;
        };
        if !guard.contains_key(&key) && guard.len() >= MAX_POOLED_CLIENTS {
            let oldest = guard
                .iter()
                .min_by_key(|(_, c)| c.last_used.load(Ordering::Relaxed))
                .map(|(k, _)| k.clone());
            if let Some(oldest) = oldest {
                guard.remove(&oldest);
            }
        }
        let last_used = AtomicU64::new(self.tick());
        guard.insert(key, PooledClient { client, last_used });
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

        let allowed_private_proxy_host =
            extract_private_proxy_domain_host(key.proxy.as_deref(), key.allow_private_proxy);
        let mut builder =
            reqwest::Client::builder()
                .use_rustls_tls()
                .redirect(build_redirect_policy(
                    key.follow_redirects,
                    key.allow_private,
                    allowed_private_proxy_host.clone(),
                ));
        builder = key.profile.configure(builder, key.http_mode);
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
        if let Some(proxy) = &proxy {
            let host = parsed_url.host_str().unwrap_or_default();
            check_proxied_target(host, proxy, spec.allow_private)?;
        }

        let method = Method::from_bytes(spec.method.trim().as_bytes())
            .map_err(|e| format!("invalid HTTP method: {e}"))?;
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );

        let mut header_map = HeaderMap::new();
        for (name, value) in &spec.headers {
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            let hv = HeaderValue::from_str(value)
                .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
            header_map.append(hn, hv);
        }

        let pool_cfg = SessionPoolConfig::from_headers(&header_map, spec.from_bridge);
        if !spec.ephemeral
            && method == Method::POST
            && pool_cfg.pool_size > 0
            && is_grok_sampling_endpoint(&parsed_url)
        {
            self.session_pool
                .rewrite_outbound_headers(&scope, &pool_cfg, &mut header_map);
        }
        if let (Some(turn), Some(conv_id)) = (&spec.turn, header_str(&header_map, "x-grok-conv-id"))
        {
            let turn = *turn.get_or_init(|| self.session_pool.next_turn(&conv_id));
            header_map.insert("x-grok-turn-idx", HeaderValue::from(turn));
        }

        let final_body = if should_compress_zstd(spec, &method, &parsed_url, &header_map, &body) {
            compress_body(&mut header_map, body, compress_zstd)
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
                profile: ClientProfile::for_url(&parsed_url),
                scope,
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

        client
            .request(method, parsed_url)
            .headers(header_map)
            .body(final_body)
            .send()
            .await
            .map_err(|err| format_reqwest_error(&err))
    }
}

/// Reports whether `url` is a model request of the official `SamplingClient`.
pub(crate) fn is_grok_sampling_endpoint(url: &Url) -> bool {
    let path = url.path().trim_end_matches('/');
    ["/responses", "/chat/completions", "/messages"]
        .iter()
        .any(|suffix| path.ends_with(suffix))
}

/// Compresses like `request_compression.rs` of `xai-org/grok-build`.
fn compress_zstd(body: &[u8]) -> std::io::Result<Vec<u8>> {
    let mut encoder = zstd::stream::write::Encoder::new(Vec::new(), ZSTD_LEVEL)?;
    encoder.window_log(ZSTD_WINDOW_LOG)?;
    encoder.write_all(body)?;
    encoder.finish()
}

/// Compresses `body` and marks it in `headers`. If that fails the body goes out as it is, as
/// in the official client.
fn compress_body(
    headers: &mut HeaderMap,
    body: Bytes,
    compress: impl FnOnce(&[u8]) -> std::io::Result<Vec<u8>>,
) -> Bytes {
    match compress(&body) {
        Ok(packed) => {
            headers.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
            Bytes::from(packed)
        }
        Err(err) => {
            eprintln!("sub2api-grok-cli: warning: sending uncompressed, zstd failed: {err}");
            body
        }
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
    headers: &HeaderMap,
    body: &Bytes,
) -> bool {
    if !spec.compress_zstd
        || !is_grok_sampling_endpoint(url)
        || headers.contains_key(header::CONTENT_ENCODING)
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
            "2606:4700:4700::1111".parse::<std::net::IpAddr>().unwrap()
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
            &multipart_hdr,
            &big
        ));
    }

    #[test]
    fn compressed_bodies_are_small_and_need_at_most_a_2_mib_window() {
        // Larger than the window and highly repetitive.
        let body = br#"{"role":"user","content":"hello grok"},"#.repeat(100_000);
        let packed = compress_zstd(&body).unwrap();
        assert!(packed.len() < body.len() / 100, "{} bytes", packed.len());
        let mut decoder = zstd::stream::read::Decoder::new(&packed[..]).unwrap();
        decoder.window_log_max(ZSTD_WINDOW_LOG).unwrap();
        let mut out = Vec::new();
        std::io::Read::read_to_end(&mut decoder, &mut out).unwrap();
        assert!(out == body);
    }

    #[test]
    fn failed_compression_sends_the_plain_body() {
        let body = Bytes::from_static(b"{}");
        let mut headers = HeaderMap::new();
        let sent = compress_body(&mut headers, body.clone(), |_| {
            Err(std::io::Error::other("no memory"))
        });
        assert_eq!(sent, body);
        assert!(headers.is_empty());
    }

    #[test]
    fn only_model_endpoints_are_compressed() {
        let mut headers = HeaderMap::new();
        headers.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );
        let body = Bytes::from(vec![b' '; ZSTD_MIN_BYTES]);
        let compresses = |path: &str| {
            let spec = HttpRequestSpec {
                compress_zstd: true,
                ..Default::default()
            };
            let url = Url::parse(&format!("https://cli-chat-proxy.grok.com{path}")).unwrap();
            should_compress_zstd(&spec, &Method::POST, &url, &headers, &body)
        };
        for path in [
            "/v1/responses",
            "/v1/responses/",
            "/v1/responses?stream=true",
            "/v1/chat/completions",
            "/v1/messages",
        ] {
            assert!(compresses(path), "{path}");
        }
        for path in [
            "/v1/images/generations",
            "/v1/images/edits",
            "/v1/videos/generations",
            "/v1/tts",
            "/v1/stt",
            "/v1/responses/compact",
            "/v1/images/edits?next=/responses",
        ] {
            assert!(!compresses(path), "{path}");
        }
    }

    fn pool_key(profile: ClientProfile, scope: String) -> PoolKey {
        PoolKey {
            profile,
            scope,
            proxy: None,
            http_mode: HttpVersionMode::Http2,
            custom_ca_hash: 0,
            follow_redirects: false,
            allow_private: false,
            allow_private_proxy: false,
        }
    }

    #[test]
    fn model_requests_and_the_rest_use_separate_clients() {
        let profile = |url: &str| ClientProfile::for_url(&Url::parse(url).unwrap());
        for url in [
            "https://cli-chat-proxy.grok.com/v1/responses",
            "https://api.x.ai/v1/chat/completions",
            "https://api.x.ai/v1/messages",
        ] {
            assert_eq!(profile(url), ClientProfile::Sampling, "{url}");
        }
        for url in [
            "https://auth.x.ai/oauth2/token",
            "https://cli-chat-proxy.grok.com/v1/billing?format=credits",
            "https://cli-chat-proxy.grok.com/v1/models",
            "https://api.x.ai/v1/images/generations",
        ] {
            assert_eq!(profile(url), ClientProfile::General, "{url}");
        }

        let pool = GrokHttpPool::new();
        for profile in [ClientProfile::Sampling, ClientProfile::General] {
            for _ in 0..2 {
                let key = pool_key(profile, "account:1".into());
                pool.get_or_build_client(key, &[], true).unwrap();
            }
        }
        assert_eq!(pool.clients.read().unwrap().len(), 2);
    }

    #[test]
    fn a_full_client_cache_drops_only_the_least_recently_used_one() {
        ensure_rustls_crypto_provider();
        let pool = GrokHttpPool::new();
        let client = reqwest::Client::new();
        let key = |i: usize| pool_key(ClientProfile::Sampling, format!("account:{i}"));
        for i in 0..MAX_POOLED_CLIENTS {
            pool.store_cached_client(key(i), client.clone());
        }
        assert!(pool.lookup_cached_client(&key(0)).is_some());
        pool.store_cached_client(key(MAX_POOLED_CLIENTS), client);
        assert_eq!(pool.clients.read().unwrap().len(), MAX_POOLED_CLIENTS);
        assert!(pool.lookup_cached_client(&key(1)).is_none());
        for i in [0, 2, MAX_POOLED_CLIENTS] {
            assert!(pool.lookup_cached_client(&key(i)).is_some(), "client {i}");
        }
    }

    #[tokio::test]
    async fn cloud_metadata_is_refused_even_when_private_addresses_are_allowed() {
        let pool = GrokHttpPool::new();
        let request = |url: &str, proxy: Option<&str>| HttpRequestSpec {
            method: "GET".into(),
            url: url.into(),
            proxy: proxy.map(str::to_string),
            allow_private: true,
            allow_private_proxy: true,
            ..Default::default()
        };
        for spec in [
            request("http://169.254.169.254/latest/meta-data/", None),
            request("http://2852039166/latest/meta-data/", None),
            request("http://[::ffff:169.254.169.254]/", None),
            request("http://[fd00:ec2::254]/", None),
            request("http://127.0.0.1:1/", Some("http://169.254.169.254:80")),
            request("http://127.0.0.1:1/", Some("socks5://169.254.169.254:80")),
        ] {
            let err = pool.execute(&spec, Bytes::new()).await.unwrap_err();
            assert!(err.contains("is not allowed"), "{}: {err}", spec.url);
        }
        let resolver = GuardedDnsResolver {
            allow_private_upstream: true,
            allowed_private_proxy_host: None,
        };
        let name = |n: &str| n.parse().unwrap();
        assert!(resolver.resolve(name("169.254.169.254")).await.is_err());
        assert!(resolver.resolve(name("127.0.0.1")).await.is_ok());
    }

    #[tokio::test]
    async fn redirects_to_cloud_metadata_are_refused() {
        let (url, server) = one_shot_server(
            "HTTP/1.1 302 Found\r\nlocation: http://169.254.169.254/\r\ncontent-length: 0\r\n\r\n",
        )
        .await;
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url,
            allow_private: true,
            follow_redirects: true,
            ..Default::default()
        };
        let err = GrokHttpPool::new()
            .execute(&spec, Bytes::new())
            .await
            .unwrap_err();
        assert!(err.contains("is not allowed"), "{err}");
        server.await.unwrap();
    }

    /// Answers one request without a body and returns its head.
    async fn one_shot_server(answer: &'static str) -> (String, tokio::task::JoinHandle<String>) {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}/", listener.local_addr().unwrap());
        let server = tokio::spawn(async move {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut head = Vec::new();
            while !head.ends_with(b"\r\n\r\n") {
                head.push(sock.read_u8().await.unwrap());
            }
            sock.write_all(answer.as_bytes()).await.unwrap();
            String::from_utf8(head).unwrap()
        });
        (url, server)
    }

    #[tokio::test]
    async fn cookies_are_only_sent_when_the_caller_gives_them() {
        let pool = GrokHttpPool::new();
        for cookie in [None, Some("sso=x; sso-rw=x")] {
            let (url, server) = one_shot_server(
                "HTTP/1.1 200 OK\r\nset-cookie: __cf_bm=1\r\ncontent-length: 0\r\n\r\n",
            )
            .await;
            let spec = HttpRequestSpec {
                method: "GET".into(),
                url,
                headers: cookie
                    .map(|c| ("Cookie".to_string(), c.to_string()))
                    .into_iter()
                    .collect(),
                allow_private: true,
                cookie_scope: Some("account:1".into()),
                ..Default::default()
            };
            let resp = pool.execute(&spec, Bytes::new()).await.unwrap();
            // The caller still sees what the upstream sets.
            assert_eq!(resp.headers()["set-cookie"], "__cf_bm=1");
            let head = server.await.unwrap();
            let sent = head.lines().find_map(|l| l.strip_prefix("cookie: "));
            assert_eq!(sent, cookie);
        }
    }

    #[tokio::test]
    async fn own_model_calls_count_the_turns_of_their_conversation() {
        let pool = GrokHttpPool::new();
        let send = |conv: &'static str, turn: Option<Arc<OnceLock<u64>>>| {
            let pool = &pool;
            async move {
                let (url, server) =
                    one_shot_server("HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n").await;
                let headers = [("x-grok-conv-id", conv), ("x-grok-turn-idx", "1")]
                    .map(|(k, v)| (k.to_string(), v.to_string()))
                    .to_vec();
                let spec = HttpRequestSpec {
                    method: "POST".into(),
                    url: format!("{url}v1/responses"),
                    headers,
                    allow_private: true,
                    cookie_scope: Some("account:1".into()),
                    turn,
                    ..Default::default()
                };
                pool.execute(&spec, Bytes::new()).await.unwrap();
                let head = server.await.unwrap();
                head.lines()
                    .find_map(|l| l.strip_prefix("x-grok-turn-idx: "))
                    .unwrap()
                    .to_string()
            }
        };
        let new_turn = || Some(Arc::new(OnceLock::new()));
        assert_eq!(send("a", new_turn()).await, "1");
        let second = new_turn();
        assert_eq!(send("a", second.clone()).await, "2");
        assert_eq!(send("a", second).await, "2", "a retry is the same turn");
        assert_eq!(send("b", new_turn()).await, "1");
        assert_eq!(send("a", new_turn()).await, "3");
        // Without a counter the header goes out as given, as in bridge mode.
        assert_eq!(send("a", None).await, "1");
    }

    #[tokio::test]
    async fn only_large_model_requests_are_compressed_on_the_wire() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let mut seen = Vec::new();
            for _ in 0..4 {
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

        let pool = GrokHttpPool::new();
        let large = format!(r#"{{"input":"{}"}}"#, "grok ".repeat(ZSTD_MIN_BYTES)).into_bytes();
        let small = br#"{"input":"hi"}"#.to_vec();
        for (path, body) in [
            ("/v1/responses", &large),
            ("/v1/responses", &small),
            ("/v1/images/edits", &large),
            ("/v1/videos/generations", &large),
        ] {
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{addr}{path}"),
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
        // Magic number, no content size or checksum, 2 MiB window: as the official client.
        assert_eq!(seen[0].1[..6], [0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x58]);
        assert!(zstd::stream::decode_all(&seen[0].1[..]).unwrap() == large);
        for (i, plain) in [(1, &small), (2, &large), (3, &large)] {
            assert!(!seen[i].0.contains("content-encoding"), "request {i}");
            assert!(seen[i].1 == *plain, "request {i}");
        }
    }

    /// Returns the error of a request through `scheme`, and what the SOCKS5 proxy was asked to
    /// connect to: address type and address. `None` if the proxy was not dialed.
    async fn socks_request(scheme: &str, host: &str) -> (String, Option<(u8, Vec<u8>)>) {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy = format!("{scheme}://{}", listener.local_addr().unwrap());
        let server = tokio::spawn(async move {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut greeting = [0u8; 3];
            sock.read_exact(&mut greeting).await.unwrap();
            sock.write_all(&[5, 0]).await.unwrap();
            let mut head = [0u8; 4];
            sock.read_exact(&mut head).await.unwrap();
            let len = match head[3] {
                1 => 4,
                4 => 16,
                _ => sock.read_u8().await.unwrap() as usize,
            };
            let mut address = vec![0u8; len];
            sock.read_exact(&mut address).await.unwrap();
            (head[3], address)
        });
        let spec = HttpRequestSpec {
            method: "GET".to_string(),
            url: format!("https://{host}/v1/models"),
            proxy: Some(proxy),
            allow_private_proxy: true,
            from_bridge: true,
            ..Default::default()
        };
        let err = GrokHttpPool::new()
            .execute(&spec, Bytes::new())
            .await
            .unwrap_err();
        // A dialed proxy has read the whole request before the client can fail.
        let dialed = tokio::time::timeout(Duration::from_millis(200), server).await;
        (err, dialed.ok().map(|seen| seen.unwrap()))
    }

    #[tokio::test]
    async fn the_configured_socks_scheme_decides_who_resolves_the_target() {
        let canary = "zero-dns-canary.invalid";
        let (_, seen) = socks_request("socks5h", canary).await;
        assert_eq!(seen, Some((3, canary.as_bytes().to_vec())));
        // Resolved here, which fails before the proxy is dialed.
        let (err, seen) = socks_request("socks5", canary).await;
        assert_eq!(seen, None, "{err}");
        let (_, seen) = socks_request("socks5", "1.1.1.1").await;
        assert_eq!(seen, Some((1, vec![1, 1, 1, 1])));
    }

    #[tokio::test]
    async fn private_targets_are_refused_before_the_proxy_is_dialed() {
        for scheme in ["socks5", "socks5h", "http"] {
            for host in ["10.0.0.1", "valkey", "db.internal", "printer.local"] {
                let (err, seen) = socks_request(scheme, host).await;
                assert!(err.contains("not allowed"), "{scheme} {host}: {err}");
                assert_eq!(seen, None, "{scheme} {host}");
            }
        }
    }

    #[test]
    fn socks5_and_socks5h_schemes_are_preserved_as_configured_and_content_length_survives_without_hop_by_hop(
    ) {
        assert_eq!(
            normalize_proxy_url("socks5://127.0.0.1:1080", false, true).unwrap(),
            "socks5://127.0.0.1:1080"
        );
        assert_eq!(
            normalize_proxy_url("SOCKS5://user:p%40ss@127.0.0.1:1080", false, true).unwrap(),
            "socks5://user:p%40ss@127.0.0.1:1080"
        );
        assert_eq!(
            normalize_proxy_url("http://127.0.0.1:8080", false, true).unwrap(),
            "http://127.0.0.1:8080"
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

        let pool = GrokHttpPool::new();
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
