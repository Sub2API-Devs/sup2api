use std::borrow::Cow;
use std::collections::HashMap;
use std::io::{Cursor, Read};
use std::net::{IpAddr, SocketAddr};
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
use crate::reasoning_cache::{ReasoningCache, ReasoningStreamObserver};
use crate::session_pool::{SessionPool, SessionPoolConfig};
use crate::tls::{
    cached_custom_ca, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    validate_url_policy,
};
use crate::turn_state::{
    is_codex_responses_endpoint, scan_responses_turn, TurnStateStore, THREAD_ID_HEADER,
    X_CODEX_TURN_STATE_HEADER,
};

pub const ACCOUNTS_CHECK_PATH: &str = "/backend-api/wham/accounts/check";

const MAX_POOLED_CLIENTS: usize = 512;

/// True when `name` is an internal `x-sub2api-*` bridge/plugin header (ASCII
/// case-insensitive). Bridge requests strip every matching header before wire
/// serialization so internal metadata never leaks to any upstream host.
pub(crate) fn is_internal_sub2api_header(name: &str) -> bool {
    name.trim()
        .get(..10)
        .is_some_and(|prefix| prefix.eq_ignore_ascii_case("x-sub2api-"))
}

/// True when `name` is a non-Codex foreign client SDK header (`x-claude-*`,
/// `anthropic-*`, `x-stainless-*`, `x-goog-*`). Bridge requests strip these
/// before wire serialization as defense-in-depth so disguised cross-protocol
/// sessions can never leak third-party client headers to `chatgpt.com`.
pub(crate) fn is_foreign_client_sdk_header(name: &str) -> bool {
    let trimmed = name.trim();
    ["x-claude-", "anthropic-", "x-stainless-", "x-goog-"]
        .iter()
        .any(|p| {
            trimmed
                .get(..p.len())
                .is_some_and(|prefix| prefix.eq_ignore_ascii_case(p))
        })
}

/// What codex-rs' reqwest sends: tower-http `Decompression` with the `gzip`
/// and `zstd` features (`AcceptEncoding::to_header_value`), added only when the
/// request has no `accept-encoding`.
pub(crate) const OFFICIAL_ACCEPT_ENCODING: &str = "zstd,gzip";

/// Insertion order of an official `POST /backend-api/codex/responses` request
/// (codex-rs rust-v0.179.0): provider headers; `build_responses_options`
/// extras then routing hint, turn headers, `x-codex-installation-id` and trace
/// (`core/src/client.rs` `add_responses_installation_id`); session headers
/// (`codex-api/src/endpoint/responses.rs:104-111`); `accept` from
/// `stream_encoded`; `content-encoding` and `content-type` from
/// `prepare_encoded_json`; auth; reqwest default headers filled when vacant;
/// `accept-encoding` (tower-http) and `cookie` (cookie layer), in that order.
pub(crate) const HTTP_HEADER_ORDER: &[&str] = &[
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-codex-turn-state",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-oai-attestation",
    "x-openai-internal-codex-responses-lite",
    "x-codex-routing-hint",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "accept",
    "content-encoding",
    "content-type",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept-encoding",
    "cookie",
];

/// Rebuilds a codex Responses request's headers in the official order;
/// headers outside the table keep their relative order after `thread-id`.
pub(crate) fn order_codex_http_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in crate::ws_upstream::order_headers(&headers, HTTP_HEADER_ORDER, "thread-id")
    {
        out.append(name, value);
    }
    out
}

/// The ChatGPT backend's `/wham/*` endpoints of codex-rs `backend-client`
/// (usage, rate-limit reset credits and their consume).
const WHAM_PATH_PREFIX: &str = "/backend-api/wham/";

/// Insertion order of the official `/backend-api/wham/*` requests
/// (golden-0.174.0 codex-tui/ws-limit: `GET wham/usage` and
/// `GET wham/rate-limit-reset-credits`): `user-agent`, `authorization`,
/// `chatgpt-account-id`, `x-openai-codex-luna-reserve` (usage only), the
/// `content-type` reqwest's `.json()` adds to a POST, reqwest's default
/// `accept`, then `accept-encoding` (tower-http) and `cookie`; hyper writes
/// `content-length` and `host` last. `x-openai-fedramp` (a FedRAMP account)
/// follows the account id as on the Responses request.
pub(crate) const WHAM_HEADER_ORDER: &[&str] = &[
    "user-agent",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "x-openai-codex-luna-reserve",
    "cache-control",
    "content-type",
    "accept",
    "accept-encoding",
    "cookie",
];

/// Rebuilds a `/wham/*` request's headers in the official order; headers
/// outside the table keep their relative order before `content-type`.
pub(crate) fn order_wham_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in
        crate::ws_upstream::order_headers(&headers, WHAM_HEADER_ORDER, "cache-control")
    {
        out.append(name, value);
    }
    out
}

/// Whether the core asks for a `/wham/*` request (the plugin's usage query,
/// reset credits list and consume, bootstrap, settings, etc.) through the bridge:
/// its header order is the official one, not the order the core's map gave.
fn is_wham_request(spec: &HttpRequestSpec, url: &Url) -> bool {
    spec.from_bridge && url.path().starts_with(WHAM_PATH_PREFIX)
}

/// Official insertion order for `POST /backend-api/codex/analytics-events/events`
/// (`codex-rs/analytics/src/client.rs:1248-1296` + reqwest `default_headers()`).
pub(crate) const ANALYTICS_HEADER_ORDER: &[&str] = &[
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "content-type",
    "x-openai-product-sku",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_analytics_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in crate::ws_upstream::order_headers(
        &headers,
        ANALYTICS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    ) {
        out.append(name, value);
    }
    out
}

fn is_analytics_events_request(spec: &HttpRequestSpec, url: &Url) -> bool {
    spec.from_bridge
        && url
            .path()
            .trim_end_matches('/')
            .ends_with("/codex/analytics-events/events")
}

/// Official insertion order for `GET /backend-api/codex/models`
/// (`codex-rs/model-provider/src/models_endpoint.rs`). Only orders headers that
/// were actually supplied by the caller; never fabricates omitted headers.
pub(crate) const MODELS_HEADER_ORDER: &[&str] = &[
    "version",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_models_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in crate::ws_upstream::order_headers(
        &headers,
        MODELS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    ) {
        out.append(name, value);
    }
    out
}

fn is_models_request(spec: &HttpRequestSpec, url: &Url) -> bool {
    spec.from_bridge && url.path().trim_end_matches('/').ends_with("/codex/models")
}

/// Official insertion order for `POST https://ab.chatgpt.com/otlp/v1/metrics`
/// (`codex-rs/otel`).
pub(crate) const OTLP_METRICS_HEADER_ORDER: &[&str] = &[
    "statsig-api-key",
    "content-encoding",
    "content-type",
    "user-agent",
    "accept",
    "accept-encoding",
];

pub(crate) fn order_otlp_metrics_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in
        crate::ws_upstream::order_headers(&headers, OTLP_METRICS_HEADER_ORDER, "user-agent")
    {
        out.append(name, value);
    }
    out
}

pub(crate) fn is_otlp_metrics_endpoint(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/otlp/v1/metrics")
}

fn is_ab_chatgpt_v1_endpoint(url: &Url) -> bool {
    url.host_str()
        .is_some_and(|h| h.eq_ignore_ascii_case("ab.chatgpt.com"))
        && url.path().starts_with("/v1/")
}

/// Official insertion order for `POST https://ab.chatgpt.com/v1/rgstr`
/// (`oai-statsig-rust-client`).
pub(crate) const STATSIG_RGSTR_HEADER_ORDER: &[&str] = &[
    "statsig-api-key",
    "statsig-client-time",
    "statsig-sdk-type",
    "statsig-sdk-version",
    "content-type",
    "accept-encoding",
    "user-agent",
    "accept",
];

pub(crate) fn order_statsig_rgstr_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in crate::ws_upstream::order_headers(
        &headers,
        STATSIG_RGSTR_HEADER_ORDER,
        "statsig-sdk-version",
    ) {
        out.append(name, value);
    }
    out
}

/// Official insertion order for `auth.openai.com` OAuth and device-auth requests
/// (`codex-rs/login/src/oauth/client.rs` sets `content-type` first, then
/// `codex-rs/http-client/src/client.rs` appends `default_headers()`
/// `originator`, `user-agent`, `x-openai-internal-codex-residency` and trace
/// headers, followed by `accept`, `accept-encoding` and `cookie`).
pub(crate) const AUTH_HEADER_ORDER: &[&str] = &[
    "content-type",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "traceparent",
    "tracestate",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_auth_headers(headers: HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in
        crate::ws_upstream::order_headers(&headers, AUTH_HEADER_ORDER, "tracestate")
    {
        out.append(name, value);
    }
    out
}

fn is_auth_request(spec: &HttpRequestSpec, url: &Url) -> bool {
    if !spec.from_bridge {
        return false;
    }
    if url
        .host_str()
        .is_some_and(|h| h.eq_ignore_ascii_case("auth.openai.com"))
    {
        return true;
    }
    let p = url.path().trim_end_matches('/');
    matches!(p, "/oauth/token" | "/oauth/revoke") || p.starts_with("/api/accounts/deviceauth/")
}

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

/// Account- and route-aware HTTP client pool aligned with `codex-rs/http-client`.
/// Strictly uses static vendored OpenSSL (`TlsBackend::NativeDefault`) unless an
/// explicit custom CA bundle is configured — never falls back to `rustls` on error.
pub struct CodexHttpPool {
    cookies: Arc<ChatGptCookieStore>,
    turn_states: Arc<TurnStateStore>,
    reasoning_cache: Arc<ReasoningCache>,
    session_pool: Arc<SessionPool>,
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
}

impl CodexHttpPool {
    pub fn new(cookies: Arc<ChatGptCookieStore>) -> Self {
        Self {
            cookies,
            turn_states: Arc::new(TurnStateStore::new()),
            reasoning_cache: Arc::new(ReasoningCache::new()),
            session_pool: Arc::new(SessionPool::new()),
            clients: RwLock::new(HashMap::new()),
        }
    }

    pub fn maybe_stream_observer(
        &self,
        spec: &HttpRequestSpec,
        resp: &reqwest::Response,
    ) -> Option<ReasoningStreamObserver> {
        if spec.from_bridge || spec.ephemeral || !spec.method.trim().eq_ignore_ascii_case("POST") {
            return None;
        }
        let parsed_url = Url::parse(&spec.url).ok()?;
        if !is_codex_responses_endpoint(&parsed_url) || !resp.status().is_success() {
            return None;
        }
        let thread_id = spec
            .headers
            .iter()
            .find(|(k, _)| k.trim().eq_ignore_ascii_case(THREAD_ID_HEADER))
            .map(|(_, v)| v.trim().to_string())
            .filter(|s| !s.is_empty())?;
        let proxy = spec
            .proxy
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .and_then(|raw| {
                normalize_proxy_url(raw, spec.allow_private, spec.allow_private_proxy).ok()
            });
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );
        let ce = resp
            .headers()
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok());
        let ct = resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok());
        Some(ReasoningStreamObserver::new(
            scope,
            thread_id,
            ce,
            ct,
            self.reasoning_cache.clone(),
            self.turn_states.clone(),
            self.cookies.clone(),
        ))
    }

    fn select_tls_backend(has_custom_ca: bool) -> TlsBackend {
        if has_custom_ca {
            TlsBackend::Rustls
        } else {
            TlsBackend::NativeDefault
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
        custom_certs: &[reqwest::Certificate],
        cache_client: bool,
    ) -> Result<reqwest::Client, String> {
        if cache_client {
            if let Some(client) = self.lookup_cached_client(&key) {
                return Ok(client);
            }
        }

        let mut builder = reqwest::Client::builder()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
            ))
            .pool_idle_timeout(Duration::from_secs(90));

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

        if key.tls == TlsBackend::Rustls {
            ensure_rustls_crypto_provider();
            builder = builder.use_rustls_tls();
            for cert in custom_certs {
                builder = builder.add_root_certificate(cert.clone());
            }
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
        let mut incoming_encoding: Option<String> = None;
        let mut has_accept_encoding = false;
        let mut existing_cookies: Vec<String> = Vec::new();
        for (name, value) in &spec.headers {
            if spec.from_bridge
                && (is_internal_sub2api_header(name) || is_foreign_client_sdk_header(name))
            {
                continue;
            }
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            if hn == header::CONTENT_ENCODING {
                has_content_encoding = true;
                incoming_encoding = Some(value.trim().to_string());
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
                if is_ab_chatgpt_v1_endpoint(&parsed_url) {
                    HeaderValue::from_static("identity")
                } else {
                    HeaderValue::from_static(OFFICIAL_ACCEPT_ENCODING)
                }
            } else {
                HeaderValue::from_static("gzip")
            };
            header_map.insert(header::ACCEPT_ENCODING, ae);
        }

        let joined_existing_cookie =
            (!existing_cookies.is_empty()).then(|| existing_cookies.join("; "));
        let resolved_cookie = if spec.from_bridge || spec.ephemeral {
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

        let is_responses_post = method == Method::POST && is_codex_responses_endpoint(&parsed_url);
        let is_standalone_stateful_post = !spec.from_bridge && !spec.ephemeral && is_responses_post;

        let (final_body, turn_tracking) = if spec.from_bridge {
            // Bridge mode (`serve`): pure stateless wire fingerprint.
            // Pre-compressed zstd `/responses` bodies pass through zero-copy without
            // decompression/recompression; uncompressed `/responses` bodies only
            // shuffle `client_metadata` keys into Rust `HashMap` order if present.
            let maybe_reordered = if is_responses_post && !has_content_encoding {
                crate::ws_relay::http_client_metadata_in_hashmap_order(&body)
            } else {
                None
            };
            let out_body = if let Some(reordered) = maybe_reordered {
                if should_compress_zstd(spec, &method, &parsed_url, false, &reordered) {
                    header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                    let compressed = zstd::stream::encode_all(Cursor::new(&reordered), 3)
                        .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(&reordered));
                    Bytes::from(compressed)
                } else {
                    Bytes::from(reordered)
                }
            } else if should_compress_zstd(spec, &method, &parsed_url, has_content_encoding, &body)
            {
                header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                let compressed = zstd::stream::encode_all(Cursor::new(body.as_ref()), 3)
                    .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(&body));
                Bytes::from(compressed)
            } else {
                body
            };
            (out_body, None)
        } else {
            let mut rewritten_plain_json: Option<Vec<u8>> = None;
            let pool_cfg = SessionPoolConfig::take_from_headers(&mut header_map);
            let decoded_plain = if is_standalone_stateful_post {
                decode_request_json_cow(&body, incoming_encoding.as_deref())
            } else {
                None
            };

            let tracking = if is_standalone_stateful_post {
                if let Some(tid) = header_map
                    .get(THREAD_ID_HEADER)
                    .and_then(|v| v.to_str().ok())
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .map(str::to_string)
                {
                    if let Some(ref plain_json) = decoded_plain {
                        if let Some((patched_json, _count)) = self
                            .reasoning_cache
                            .backfill_request(&scope, &tid, plain_json)
                        {
                            let scan = scan_responses_turn(&patched_json);
                            rewritten_plain_json = Some(patched_json);
                            scan.map(|s| (tid, s))
                        } else {
                            scan_responses_turn(plain_json).map(|s| (tid, s))
                        }
                    } else {
                        None
                    }
                } else {
                    None
                }
            } else {
                None
            };

            if let Some((ref tid, ref scan)) = tracking {
                let cached_ts = self.turn_states.resolve_for_request(&scope, tid, scan);
                if !scan.is_tool_continuation {
                    header_map.remove(X_CODEX_TURN_STATE_HEADER);
                } else if !header_map.contains_key(X_CODEX_TURN_STATE_HEADER) {
                    if let Some(ts) = cached_ts {
                        header_map.insert(X_CODEX_TURN_STATE_HEADER, ts);
                    }
                }
            }

            if is_standalone_stateful_post
                && (pool_cfg.pool_size > 0 || pool_cfg.turn_pool_size > 0)
            {
                let active_plain = rewritten_plain_json.as_deref().or(decoded_plain.as_deref());
                if let Some(pooled_json) = self.session_pool.rewrite_outbound_request(
                    &scope,
                    &pool_cfg,
                    &mut header_map,
                    active_plain,
                ) {
                    rewritten_plain_json = Some(pooled_json);
                }
            }

            if is_standalone_stateful_post {
                let active_plain = rewritten_plain_json.as_deref().or(decoded_plain.as_deref());
                if let Some(reordered) =
                    active_plain.and_then(crate::ws_relay::http_client_metadata_in_hashmap_order)
                {
                    rewritten_plain_json = Some(reordered);
                }
            }

            let out_body = if let Some(patched) = rewritten_plain_json {
                let want_zstd = incoming_encoding
                    .as_deref()
                    .is_some_and(|s| s.eq_ignore_ascii_case("zstd"))
                    || should_compress_zstd(spec, &method, &parsed_url, false, &patched);
                if want_zstd {
                    header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                    let compressed = zstd::stream::encode_all(Cursor::new(&patched), 3)
                        .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(&patched));
                    Bytes::from(compressed)
                } else {
                    header_map.remove(header::CONTENT_ENCODING);
                    Bytes::from(patched)
                }
            } else if should_compress_zstd(spec, &method, &parsed_url, has_content_encoding, &body)
            {
                header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                let compressed = zstd::stream::encode_all(Cursor::new(body.as_ref()), 3)
                    .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(&body));
                Bytes::from(compressed)
            } else {
                body
            };
            (out_body, tracking)
        };

        let custom_ca = cached_custom_ca();
        let tls = Self::select_tls_backend(!custom_ca.is_empty());
        // codex-rs builds a new reqwest client for every Responses request
        // (model-provider request_setup.rs `http_transport`, per attempt) and
        // for the accounts check: a new connection each time, never a pooled
        // one. Other requests keep the cached client.
        let fresh_connection =
            is_responses_post || (spec.from_bridge && parsed_url.path() == ACCOUNTS_CHECK_PATH);
        let cache_client = !spec.ephemeral && !fresh_connection;
        let client = self.get_or_build_client(
            PoolKey {
                scope: scope.clone(),
                proxy,
                tls,
                custom_ca_hash: custom_ca.hash,
                follow_redirects: spec.follow_redirects,
                allow_private: spec.allow_private,
                allow_private_proxy: spec.allow_private_proxy,
            },
            &custom_ca.certs,
            cache_client,
        )?;

        // `accept-encoding` is only filled in when the caller sent none (above):
        // a caller's own value (such as `identity` on Statsig `/v1/rgstr`) stays.
        if is_responses_post {
            header_map = order_codex_http_headers(header_map);
        } else if is_wham_request(spec, &parsed_url) {
            header_map = order_wham_headers(header_map);
        } else if is_analytics_events_request(spec, &parsed_url) {
            header_map = order_analytics_headers(header_map);
        } else if is_models_request(spec, &parsed_url) {
            header_map = order_models_headers(header_map);
        } else if spec.from_bridge && is_otlp_metrics_endpoint(&parsed_url) {
            header_map = order_otlp_metrics_headers(header_map);
        } else if spec.from_bridge && is_ab_chatgpt_v1_endpoint(&parsed_url) {
            header_map = order_statsig_rgstr_headers(header_map);
        } else if is_auth_request(spec, &parsed_url) {
            header_map = order_auth_headers(header_map);
        }

        let resp = client
            .request(method, parsed_url)
            .headers(header_map)
            .body(final_body)
            .send()
            .await
            .map_err(|err| format_reqwest_error(&err))?;

        if !spec.from_bridge && !spec.ephemeral {
            self.cookies
                .record_header_map(&scope, resp.url(), resp.headers());
            if !resp.status().is_success() && is_standalone_stateful_post {
                self.cookies.evict_routing_affinity(&scope);
            }
            if let Some((ref tid, ref scan)) = turn_tracking {
                self.turn_states.record_from_response(
                    &scope,
                    tid,
                    scan,
                    resp.status().as_u16(),
                    resp.headers(),
                );
            }
        }
        Ok(resp)
    }
}

fn decode_request_json_cow<'a>(
    body: &'a [u8],
    content_encoding: Option<&str>,
) -> Option<Cow<'a, [u8]>> {
    if body.is_empty() {
        return None;
    }
    match content_encoding
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        None | Some("") | Some("identity") => Some(Cow::Borrowed(body)),
        Some("zstd") => zstd::stream::decode_all(Cursor::new(body))
            .ok()
            .map(Cow::Owned),
        Some("gzip") => {
            let mut dec = MultiGzDecoder::new(Cursor::new(body));
            let mut out = Vec::new();
            dec.read_to_end(&mut out).ok()?;
            Some(Cow::Owned(out))
        }
        _ => None,
    }
}

/// Reads an HTTP response body, transparently decoding `Content-Encoding: gzip`.
pub async fn read_decoded_body(resp: reqwest::Response) -> Result<Vec<u8>, String> {
    let is_gzip = resp
        .headers()
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|s| s.eq_ignore_ascii_case("gzip"));
    let raw = resp
        .bytes()
        .await
        .map_err(|e| format!("read upstream response body: {}", format_reqwest_error(&e)))?;
    if !is_gzip {
        return Ok(raw.to_vec());
    }
    let mut dec = MultiGzDecoder::new(Cursor::new(raw));
    let mut out = Vec::new();
    dec.read_to_end(&mut out)
        .map_err(|e| format!("gunzip upstream response: {e}"))?;
    Ok(out)
}

fn should_compress_zstd(
    spec: &HttpRequestSpec,
    method: &Method,
    url: &Url,
    has_content_encoding: bool,
    body: &[u8],
) -> bool {
    if has_content_encoding || body.is_empty() || *method != Method::POST {
        return false;
    }
    if is_otlp_metrics_endpoint(url) {
        return true;
    }
    if spec.from_bridge {
        return spec.compress_zstd;
    }
    spec.compress_zstd || url.path().ends_with("/backend-api/codex/responses")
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
    for (name, value) in headers {
        if is_hop_by_hop_header(name) {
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

        // Bridge requests strictly honor `spec.compress_zstd == false` (Go `clitransport`
        // already enforces `ZstdCompressionRule` with `JsonOnly: true`).
        let mut bridge_uncompressed = spec.clone();
        bridge_uncompressed.compress_zstd = false;
        assert!(!should_compress_zstd(
            &bridge_uncompressed,
            &Method::POST,
            &url,
            false,
            &body
        ));

        // Standalone CLI requests (`from_bridge == false`) still auto-compress `/backend-api/codex/responses`.
        let mut standalone = bridge_uncompressed;
        standalone.from_bridge = false;
        assert!(should_compress_zstd(
            &standalone,
            &Method::POST,
            &url,
            false,
            &body
        ));
    }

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
            extract_private_proxy_domain_host(Some("http://Warp-Proxy.Internal.:8080"), true),
            Some("warp-proxy.internal".to_string())
        );
        assert_eq!(
            extract_private_proxy_domain_host(Some("http://warp-proxy.internal:8080"), false),
            None
        );

        let resolver = GuardedDnsResolver {
            allow_private_upstream: false,
            allowed_private_proxy_host: Some("localhost".to_string()),
        };

        // Bracketed IPv6 public IP parses cleanly as IpAddr without DNS lookup.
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

        // Bracketed IPv6 loopback `[::1]` is blocked when `allow_private_upstream == false`.
        assert!(resolver.resolve("[::1]".parse().unwrap()).await.is_err());

        // Allowed private proxy domain (`localhost`) resolves, while non-proxy target (`api.localhost`) is blocked!
        assert!(resolver
            .resolve("localhost.".parse().unwrap())
            .await
            .is_ok());
        assert!(resolver
            .resolve("api.localhost".parse().unwrap())
            .await
            .is_err());

        // With `allow_private_upstream: true`, `[::1]` resolves cleanly to `::1`.
        let priv_resolver = GuardedDnsResolver {
            allow_private_upstream: true,
            allowed_private_proxy_host: None,
        };
        let loop_v6: Vec<_> = priv_resolver
            .resolve("[::1]".parse().unwrap())
            .await
            .unwrap()
            .collect();
        assert_eq!(loop_v6[0].ip(), "::1".parse::<IpAddr>().unwrap());
    }

    #[test]
    fn preserves_socks5_and_socks5h_and_rejects_bad_proxy_schemes() {
        assert_eq!(
            normalize_proxy_url("socks5://user:pass@127.0.0.1:1080", false, true).unwrap(),
            "socks5://user:pass@127.0.0.1:1080"
        );
        assert_eq!(
            normalize_proxy_url("SOCKS5://[::1]:1080", false, true).unwrap(),
            "socks5://[::1]:1080"
        );
        assert_eq!(
            normalize_proxy_url("SOCKS5H://user:pass@127.0.0.1:1080", false, true).unwrap(),
            "socks5h://user:pass@127.0.0.1:1080"
        );
        assert!(normalize_proxy_url("socks5://127.0.0.1:1080", false, false).is_err());
        assert!(normalize_proxy_url("socks4://1.1.1.1:1080", true, true).is_err());
        assert!(normalize_proxy_url("ftp://1.1.1.1:21", true, true).is_err());
    }

    #[test]
    fn response_headers_vec_strips_hop_by_hop_and_preserves_content_length() {
        let mut hm = HeaderMap::new();
        hm.insert(header::CONTENT_LENGTH, HeaderValue::from_static("42"));
        hm.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );
        for h in [
            "transfer-encoding",
            "connection",
            "keep-alive",
            "proxy-authenticate",
            "proxy-authorization",
            "te",
            "trailers",
            "upgrade",
        ] {
            hm.insert(
                HeaderName::from_bytes(h.as_bytes()).unwrap(),
                HeaderValue::from_static("drop"),
            );
        }
        let pairs = response_headers_vec(&hm);
        assert!(pairs
            .iter()
            .any(|(k, v)| k == "content-length" && v == "42"));
        assert!(pairs
            .iter()
            .any(|(k, v)| k == "content-type" && v == "application/json"));
        assert_eq!(pairs.len(), 2);
    }

    #[tokio::test]
    async fn format_reqwest_error_prefixes_connect_failed_and_includes_source_chain() {
        let tmp_listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let closed_addr = tmp_listener.local_addr().unwrap();
        drop(tmp_listener);

        let pool = CodexHttpPool::new(Arc::new(ChatGptCookieStore::new()));
        let spec = HttpRequestSpec {
            method: "GET".to_string(),
            url: format!("http://{closed_addr}/healthz"),
            allow_private: true,
            ..Default::default()
        };
        let err = pool.execute(&spec, Bytes::new()).await.unwrap_err();
        assert!(
            err.starts_with("connect failed: "),
            "expected 'connect failed: ' prefix, got: {err}"
        );
        assert!(
            err.matches(": ").count() >= 2,
            "expected causal chain in error, got: {err}"
        );
    }

    #[test]
    fn codex_http_headers_follow_the_official_insertion_order() {
        let shuffled = [
            ("cookie", "__cf_bm=1"),
            ("user-agent", "codex_cli_rs/0.179.0"),
            ("thread-id", "th"),
            ("authorization", "Bearer t"),
            ("content-type", "application/json"),
            ("accept-encoding", "zstd,gzip"),
            ("x-codex-turn-state", "ts"),
            ("x-codex-installation-id", "inst-1"),
            ("originator", "codex_cli_rs"),
            ("session-id", "se"),
            ("x-custom", "1"),
            ("accept", "text/event-stream"),
            ("content-encoding", "zstd"),
            ("version", "0.179.0"),
            ("chatgpt-account-id", "acct"),
            ("x-client-request-id", "th"),
            ("x-codex-window-id", "th:0"),
            ("x-codex-turn-metadata", "{}"),
            ("x-codex-exclude", "tools,usage.attribution"),
            ("x-codex-beta-features", "remote_compaction_v2"),
            ("x-codex-routing-hint", "model=gpt-6"),
            ("x-codex-exclude-stream-fields", "delta.sequence_number"),
        ];
        let mut map = HeaderMap::new();
        for (k, v) in shuffled {
            map.append(HeaderName::from_static(k), HeaderValue::from_static(v));
        }
        let ordered = order_codex_http_headers(map);
        let names: Vec<&str> = ordered.keys().map(HeaderName::as_str).collect();
        assert_eq!(
            names,
            [
                "version",
                "x-codex-exclude-stream-fields",
                "x-codex-exclude",
                "x-codex-beta-features",
                "x-codex-turn-state",
                "x-codex-window-id",
                "x-codex-turn-metadata",
                "x-codex-routing-hint",
                "x-codex-installation-id",
                "x-client-request-id",
                "session-id",
                "thread-id",
                "x-custom",
                "accept",
                "content-encoding",
                "content-type",
                "authorization",
                "chatgpt-account-id",
                "originator",
                "user-agent",
                "accept-encoding",
                "cookie",
            ]
        );
    }

    /// The request the upstream receives: header names in wire order, the
    /// `accept-encoding` and `content-encoding` values and the body bytes.
    async fn capture_one_request(
        spec_headers: Vec<(String, String)>,
        body: Vec<u8>,
        compress_zstd: bool,
    ) -> (Vec<String>, String, Vec<u8>) {
        capture_request(
            "POST",
            "/backend-api/codex/responses",
            spec_headers,
            body,
            compress_zstd,
        )
        .await
    }

    /// capture_one_request for any method and path.
    async fn capture_request(
        method: &str,
        path: &str,
        spec_headers: Vec<(String, String)>,
        body: Vec<u8>,
        compress_zstd: bool,
    ) -> (Vec<String>, String, Vec<u8>) {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = l.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut s, _) = l.accept().await.unwrap();
            let mut buf = Vec::new();
            let mut chunk = [0u8; 4096];
            let head_end = loop {
                let n = s.read(&mut chunk).await.unwrap();
                buf.extend_from_slice(&chunk[..n]);
                if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                    break p + 4;
                }
            };
            let head = String::from_utf8(buf[..head_end].to_vec()).unwrap();
            let len: usize = head
                .lines()
                .find_map(|l| l.strip_prefix("content-length: "))
                .map_or(0, |v| v.trim().parse().unwrap());
            while buf.len() < head_end + len {
                let n = s.read(&mut chunk).await.unwrap();
                buf.extend_from_slice(&chunk[..n]);
            }
            s.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                .await
                .unwrap();
            (head, buf[head_end..head_end + len].to_vec())
        });
        let spec = HttpRequestSpec {
            method: method.into(),
            url: format!("http://{addr}{path}"),
            headers: spec_headers,
            allow_private: true,
            compress_zstd,
            from_bridge: true,
            ..HttpRequestSpec::default()
        };
        let pool = CodexHttpPool::new(Arc::new(ChatGptCookieStore::new()));
        let resp = pool.execute(&spec, Bytes::from(body)).await.unwrap();
        assert_eq!(resp.status(), 200);
        let (head, body) = server.await.unwrap();
        let names = head
            .lines()
            .skip(1)
            .filter(|l| !l.is_empty())
            .map(|l| l.split(':').next().unwrap().to_string())
            .collect();
        (names, head, body)
    }

    #[tokio::test]
    async fn bridge_passes_precompressed_zstd_zero_copy_and_compresses_plain_when_requested() {
        let plain = br#"{"model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello hello hello hello"}]}]}"#.to_vec();
        // Pre-compressed zstd body from Core (`content-encoding: zstd`) must be
        // forwarded zero-copy without double decompression/recompression.
        let mut enc = zstd::stream::Encoder::new(Vec::new(), 19).unwrap();
        enc.include_checksum(true).unwrap();
        std::io::Write::write_all(&mut enc, &plain).unwrap();
        let precompressed = enc.finish().unwrap();
        let official = zstd::stream::encode_all(Cursor::new(&plain), 3).unwrap();
        assert_ne!(precompressed, official);

        let headers = vec![
            ("authorization".to_string(), "Bearer t".to_string()),
            ("content-encoding".to_string(), "zstd".to_string()),
            ("content-type".to_string(), "application/json".to_string()),
            ("accept-encoding".to_string(), "gzip, zstd".to_string()),
            ("thread-id".to_string(), "th".to_string()),
            ("version".to_string(), "0.179.0".to_string()),
            (
                "x-sub2api-codex-obs-ctx".to_string(),
                r#"{"account_id":42,"proxy_fp":"direct"}"#.to_string(),
            ),
            ("X-Sub2Api-Custom-Internal".to_string(), "drop".to_string()),
            ("cookie".to_string(), "__cf_bm=a".to_string()),
            ("cookie".to_string(), "__oailb=b".to_string()),
        ];
        let (names, head, body) = capture_one_request(headers, precompressed.clone(), false).await;
        assert_eq!(
            body, precompressed,
            "pre-compressed zstd body must be sent zero-copy"
        );
        assert!(
            !head.to_ascii_lowercase().contains("x-sub2api-"),
            "x-sub2api-* headers must never leak upstream: {head}"
        );
        assert!(
            head.contains("\r\ncookie: __cf_bm=a; __oailb=b\r\n"),
            "multiple cookie headers must be merged into one at the end: {head}"
        );
        assert!(
            head.contains("\r\naccept-encoding: gzip, zstd\r\n"),
            "{head}"
        );
        assert!(head.contains("\r\ncontent-encoding: zstd\r\n"));
        let pos = |n: &str| names.iter().position(|x| x == n).unwrap();
        assert!(pos("version") < pos("thread-id"));
        assert!(pos("thread-id") < pos("content-encoding"));
        assert!(pos("content-encoding") < pos("content-type"));
        assert!(pos("content-type") < pos("authorization"));
        assert!(pos("authorization") < pos("accept-encoding"));
        assert!(pos("accept-encoding") < pos("cookie"));

        // A plain body with compress_zstd is compressed with Rust zstd level 3.
        let headers = vec![("thread-id".to_string(), "th".to_string())];
        let (_, head, body) = capture_one_request(headers, plain.clone(), true).await;
        assert_eq!(body, official);
        assert!(
            head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
            "{head}"
        );
    }

    #[tokio::test]
    async fn analytics_models_otlp_and_statsig_endpoints_match_official_wire_fingerprints() {
        // 1. POST /backend-api/codex/analytics-events/events
        let analytics_shuffled = vec![
            ("cookie".into(), "__cf_bm=bm1".into()),
            ("accept".into(), "*/*".into()),
            ("chatgpt-account-id".into(), "acct-1".into()),
            ("authorization".into(), "Bearer tok".into()),
            ("content-type".into(), "application/json".into()),
            ("x-openai-product-sku".into(), "codex".into()),
            ("user-agent".into(), "codex-tui/0.179.0".into()),
            ("originator".into(), "codex-tui".into()),
            ("x-openai-fedramp".into(), "true".into()),
            ("x-openai-internal-codex-residency".into(), "us".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":1}"#.into(),
            ),
            ("x-claude-code-session-id".into(), "must-strip".into()),
            ("anthropic-beta".into(), "must-strip".into()),
            ("x-stainless-os".into(), "must-strip".into()),
            ("x-goog-api-client".into(), "must-strip".into()),
        ];
        let (names, head, body) = capture_request(
            "POST",
            "/backend-api/codex/analytics-events/events",
            analytics_shuffled,
            br#"{"events":[]}"#.to_vec(),
            false,
        )
        .await;
        assert_eq!(body, br#"{"events":[]}"#);
        assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
        assert!(!head.to_ascii_lowercase().contains("x-claude-"));
        assert!(!head.to_ascii_lowercase().contains("anthropic-"));
        assert!(!head.to_ascii_lowercase().contains("x-stainless-"));
        assert!(!head.to_ascii_lowercase().contains("x-goog-"));
        assert_eq!(
            names,
            [
                "authorization",
                "chatgpt-account-id",
                "x-openai-fedramp",
                "content-type",
                "x-openai-product-sku",
                "originator",
                "user-agent",
                "x-openai-internal-codex-residency",
                "accept",
                "accept-encoding",
                "cookie",
                "host",
                "content-length",
            ],
            "{head}"
        );

        // 2. GET /backend-api/codex/models?client_version=0.179.0 (only passed headers, no fabricated version)
        let models_shuffled = vec![
            ("cookie".into(), "__cf_bm=bm1".into()),
            ("accept".into(), "*/*".into()),
            ("user-agent".into(), "codex-tui/0.179.0".into()),
            ("originator".into(), "codex-tui".into()),
            ("chatgpt-account-id".into(), "acct-1".into()),
            ("authorization".into(), "Bearer tok".into()),
            ("x-sub2api-any".into(), "secret".into()),
        ];
        let (names, head, _) = capture_request(
            "GET",
            "/backend-api/codex/models?client_version=0.179.0",
            models_shuffled,
            Vec::new(),
            false,
        )
        .await;
        assert!(!head.to_ascii_lowercase().contains("version:"));
        assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
        assert_eq!(
            names,
            [
                "authorization",
                "chatgpt-account-id",
                "originator",
                "user-agent",
                "accept",
                "accept-encoding",
                "cookie",
                "host",
            ],
            "{head}"
        );

        // 3. POST /otlp/v1/metrics: auto-zstd level 3 when content-encoding is absent, exact header order
        let otlp_plain = br#"{"resourceMetrics":[{"scopeMetrics":[]}]}"#.to_vec();
        let expected_otlp_zstd = zstd::stream::encode_all(Cursor::new(&otlp_plain), 3).unwrap();
        let otlp_shuffled = vec![
            ("accept".into(), "*/*".into()),
            ("user-agent".into(), "OTel-OTLP-Exporter-Rust/0.31.0".into()),
            ("content-type".into(), "application/json".into()),
            ("statsig-api-key".into(), "client-key".into()),
            ("X-SUB2API-INTERNAL".into(), "never".into()),
        ];
        let (names, head, body) =
            capture_request("POST", "/otlp/v1/metrics", otlp_shuffled, otlp_plain, false).await;
        assert_eq!(body, expected_otlp_zstd);
        assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
        assert_eq!(
            names,
            [
                "statsig-api-key",
                "content-encoding",
                "content-type",
                "user-agent",
                "accept",
                "accept-encoding",
                "host",
                "content-length",
            ],
            "{head}"
        );
        assert!(head.contains("\r\ncontent-encoding: zstd\r\n"), "{head}");

        // 4. POST /v1/rgstr & /v1/initialize: strictly preserve `accept-encoding: identity`
        for statsig_path in ["/v1/rgstr?k=client-key", "/v1/initialize?k=client-key"] {
            let rgstr_headers = vec![
                ("content-type".into(), "application/json".into()),
                ("accept-encoding".into(), "identity".into()),
                ("accept".into(), "*/*".into()),
                ("x-sub2api-trace".into(), "strip-me".into()),
            ];
            let (_, head, body) = capture_request(
                "POST",
                statsig_path,
                rgstr_headers,
                br#"{"events":[]}"#.to_vec(),
                false,
            )
            .await;
            assert_eq!(body, br#"{"events":[]}"#);
            assert!(
                head.contains("\r\naccept-encoding: identity\r\n"),
                "must preserve accept-encoding: identity on {statsig_path}: {head}"
            );
            assert!(!head.contains("zstd,gzip"), "{head}");
            assert!(!head.to_ascii_lowercase().contains("x-sub2api-"), "{head}");
        }
    }
    /// The core's `/wham/*` requests arrive with their headers in map
    /// order; they leave with the official TUI's (golden-0.174.0
    /// codex-tui/ws-limit: user-agent, authorization, chatgpt-account-id,
    /// [x-openai-codex-luna-reserve], accept, accept-encoding, host).
    #[tokio::test]
    async fn wham_requests_have_the_official_header_order() {
        let shuffled = vec![
            ("accept".to_string(), "*/*".to_string()),
            ("x-openai-codex-luna-reserve".to_string(), "1".to_string()),
            ("chatgpt-account-id".to_string(), "acct".to_string()),
            ("authorization".to_string(), "Bearer t".to_string()),
            ("user-agent".to_string(), "codex-tui/0.179.0".to_string()),
        ];
        let (names, head, body) = capture_request(
            "GET",
            crate::wham::WHAM_USAGE_PATH,
            shuffled.clone(),
            Vec::new(),
            false,
        )
        .await;
        assert!(body.is_empty());
        assert!(
            head.starts_with("GET /backend-api/wham/usage HTTP/1.1\r\n"),
            "{head}"
        );
        assert_eq!(
            names,
            [
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "x-openai-codex-luna-reserve",
                "accept",
                "accept-encoding",
                "host",
            ],
            "{head}"
        );
        assert!(head.contains("\r\naccept: */*\r\n"), "{head}");
        assert!(
            head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
            "{head}"
        );
        // The reset credits list, as the golden GET.
        let list: Vec<_> = shuffled
            .iter()
            .filter(|(k, _)| k != "x-openai-codex-luna-reserve")
            .cloned()
            .collect();
        let (names, _, _) = capture_request(
            "GET",
            "/backend-api/wham/rate-limit-reset-credits",
            list.clone(),
            Vec::new(),
            false,
        )
        .await;
        assert_eq!(
            names,
            [
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "accept",
                "accept-encoding",
                "host",
            ]
        );
        // The consume POST: content-type from reqwest's .json() before accept.
        let mut consume = list.clone();
        consume.insert(
            0,
            ("content-type".to_string(), "application/json".to_string()),
        );
        let (names, _, body) = capture_request(
            "POST",
            "/backend-api/wham/rate-limit-reset-credits/consume",
            consume,
            br#"{"redeem_request_id":"x"}"#.to_vec(),
            false,
        )
        .await;
        assert_eq!(body, br#"{"redeem_request_id":"x"}"#);
        assert_eq!(
            &names[..6],
            [
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "content-type",
                "accept",
                "accept-encoding",
            ],
            "{names:?}"
        );
        // A path outside /wham/ keeps the order it was given.
        let (names, _, _) =
            capture_request("GET", "/backend-api/other", list, Vec::new(), false).await;
        assert_eq!(names[0], "accept", "{names:?}");

        // OAuth / device-auth endpoints follow AUTH_HEADER_ORDER regardless of Go map iteration.
        let auth_shuffled = vec![
            ("user-agent".into(), "codex-tui/0.179.0".into()),
            ("accept".into(), "application/json".into()),
            ("originator".into(), "codex-tui".into()),
            ("content-type".into(), "application/json".into()),
        ];
        let (auth_names, _, _) = capture_request(
            "POST",
            "/oauth/token",
            auth_shuffled,
            br#"{"grant_type":"refresh_token"}"#.to_vec(),
            false,
        )
        .await;
        assert_eq!(
            auth_names,
            [
                "content-type",
                "originator",
                "user-agent",
                "accept",
                "accept-encoding",
                "host",
                "content-length",
            ]
        );
    }
}
