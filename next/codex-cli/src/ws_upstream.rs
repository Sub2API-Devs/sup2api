//! Upstream Responses WebSocket dialer aligned with codex-rs 4a7cc49
//! (`websocket-client/src/lib.rs`, `websocket-client/src/dialer.rs`,
//! `codex-api/src/endpoint/responses_websocket.rs` `connect_websocket`).
//!
//! Every connection builds a fresh rustls `ClientConfig` (aws-lc-rs, native
//! roots plus the custom CA, no ALPN), so no session ticket links two accounts.
//! The handshake headers are rebuilt in the official insertion order and handed
//! to the same tungstenite fork, which writes the five transport headers first
//! and the rest in `HeaderMap` order (after its `swap_remove`s).

use std::collections::VecDeque;
use std::future::Future;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use futures_util::stream::FuturesUnordered;
use futures_util::StreamExt;
use http::{header, HeaderMap, HeaderName, HeaderValue};
use rustls::pki_types::ServerName;
use rustls::{ClientConfig, RootCertStore};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::net::TcpStream;
use tokio::time::{sleep_until, Instant};
use tokio_rustls::TlsConnector;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::extensions::compression::deflate::DeflateConfig;
use tokio_tungstenite::tungstenite::extensions::ExtensionsConfig;
use tokio_tungstenite::tungstenite::proxy::ProxyConfig;
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;
use tokio_tungstenite::tungstenite::Error as WsError;
use tokio_tungstenite::{client_async_tls_with_config, Connector, MaybeTlsStream, WebSocketStream};
use url::Url;

use crate::cookies::{resolve_account_scope, ChatGptCookieStore};
use crate::http_client::{normalize_proxy_url, response_headers_vec, HttpRequestSpec, HttpResponseMeta};
use crate::session_pool::SessionPoolConfig;
use crate::tls::{
    cached_custom_ca, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    validate_url_policy,
};

/// `websocket-client/src/dialer.rs` `HAPPY_EYEBALLS_DELAY`.
const HAPPY_EYEBALLS_DELAY: Duration = Duration::from_millis(250);
/// `model-provider-info` default websocket connect timeout.
pub(crate) const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER: &str =
    "x-codex-websocket-max-message-bytes";
pub(crate) const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";

/// Async network I/O under the WebSocket (direct TCP, proxy tunnel or TLS to an
/// HTTPS proxy).
pub(crate) trait AsyncIo: AsyncRead + AsyncWrite + Send + Unpin {}
impl<T> AsyncIo for T where T: AsyncRead + AsyncWrite + Send + Unpin {}

pub(crate) type UpstreamSocket = WebSocketStream<MaybeTlsStream<Box<dyn AsyncIo>>>;

/// Insertion order of the official Responses WebSocket handshake headers.
///
/// Groups, as codex-rs builds them:
/// 1. provider headers (`model-provider-info/src/lib.rs:604-621`, workspace
///    routing, `with_default_stream_exclusions`);
/// 2. `build_websocket_headers` + `connect_websocket` extras
///    (`core/src/client.rs:1609-1641,1723-1760`): unknown headers keep their
///    relative order at the end of this group;
/// 3. `default_headers()` filled only when vacant
///    (`login/src/auth/default_client.rs:493-506`);
/// 4. auth (`model-provider/src/bearer_auth_provider.rs:35-50`);
/// 5. `cookie` from the cookie store (`websocket-client/src/lib.rs:221-226`).
pub(crate) const WS_HEADER_ORDER: &[&str] = &[
    // 1
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    // 2
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-codex-routing-hint",
    "x-oai-attestation",
    "openai-beta",
    "x-responsesapi-include-timing-metrics",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    // 3
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    // 4
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
];
/// Unknown headers go right after this entry (end of group 2).
const WS_UNKNOWN_AFTER: &str = "tracestate";

/// Headers the WebSocket transport owns or the official handshake never sends.
fn is_dropped_ws_header(name: &str) -> bool {
    matches!(
        name,
        "host"
            | "connection"
            | "upgrade"
            | "content-length"
            | "transfer-encoding"
            | "keep-alive"
            | "te"
            | "trailer"
            | "proxy-connection"
            | "proxy-authorization"
            | "cookie"
            | X_CODEX_TURN_STATE_HEADER
    ) || name.starts_with("sec-websocket-")
        || name.starts_with("x-sub2api-")
}

/// Orders `headers` by `order`; names missing from `order` keep their relative
/// order right after `unknown_after`. Values of one name stay in input order.
pub(crate) fn order_headers(
    headers: &HeaderMap,
    order: &[&str],
    unknown_after: &str,
) -> Vec<(HeaderName, HeaderValue)> {
    let unknown_rank = order
        .iter()
        .position(|n| *n == unknown_after)
        .map_or(order.len(), |i| i + 1);
    let mut ranked: Vec<(usize, usize, HeaderName, HeaderValue)> = headers
        .iter()
        .enumerate()
        .map(|(seq, (name, value))| {
            let rank = order
                .iter()
                .position(|n| *n == name.as_str())
                .map_or(unknown_rank * 2 + 1, |i| {
                    if i < unknown_rank {
                        i * 2
                    } else {
                        i * 2 + 2
                    }
                });
            (rank, seq, name.clone(), value.clone())
        })
        .collect();
    ranked.sort_by_key(|(rank, seq, _, _)| (*rank, *seq));
    ranked.into_iter().map(|(_, _, n, v)| (n, v)).collect()
}

/// Builds the handshake headers in the official insertion order, cookie last.
pub(crate) fn build_handshake_headers(
    headers: &HeaderMap,
    cookie: Option<HeaderValue>,
) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len() + 1);
    for (name, value) in order_headers(headers, WS_HEADER_ORDER, WS_UNKNOWN_AFTER) {
        if is_dropped_ws_header(name.as_str()) {
            continue;
        }
        out.append(name, value);
    }
    if let Some(cookie) = cookie {
        out.insert(header::COOKIE, cookie);
    }
    out
}

/// `responses_websocket.rs` `websocket_config`: defaults plus
/// `DeflateConfig::default()`.
pub(crate) fn websocket_config() -> WebSocketConfig {
    let mut extensions = ExtensionsConfig::default();
    extensions.permessage_deflate = Some(DeflateConfig::default());
    let mut config = WebSocketConfig::default();
    config.extensions = extensions;
    config
}

/// `http-client/src/custom_ca.rs` `build_rustls_client_config`: native roots
/// plus the custom CA, no client auth, every other field at its default (no
/// ALPN, SNI on, no early data). Built per connection.
pub(crate) fn build_rustls_client_config() -> Arc<ClientConfig> {
    ensure_rustls_crypto_provider();
    let mut roots = RootCertStore::empty();
    let native = rustls_native_certs::load_native_certs();
    let _ = roots.add_parsable_certificates(native.certs);
    for der in cached_custom_ca().ders.iter() {
        let _ = roots.add(der.clone());
    }
    Arc::new(
        ClientConfig::builder()
            .with_root_certificates(roots)
            .with_no_client_auth(),
    )
}

/// Pieces of a `/ws` bridge request the relay needs after the handshake.
pub(crate) struct PreparedUpstream {
    pub url: Url,
    pub scope: String,
    pub proxy: Option<String>,
    /// Plugin headers after the pool config was taken out and before pooling.
    pub logical_headers: HeaderMap,
    pub pool_cfg: SessionPoolConfig,
}

pub(crate) fn prepare(spec: &HttpRequestSpec) -> Result<PreparedUpstream, String> {
    let url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
    if !matches!(url.scheme(), "wss" | "ws") {
        return Err(format!("unsupported WebSocket scheme {}", url.scheme()));
    }
    if url.scheme() == "ws" && !spec.allow_private {
        return Err("plain ws:// upstreams are only allowed for private test targets".into());
    }
    validate_url_policy(&url, spec.allow_private, false)?;
    let proxy = match spec
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        Some(raw) => Some(normalize_proxy_url(
            raw,
            spec.allow_private,
            spec.allow_private_proxy,
        )?),
        None => None,
    };
    let scope = resolve_account_scope(
        spec.cookie_scope.as_deref(),
        proxy.as_deref(),
        &spec.headers,
    );
    let mut logical_headers = HeaderMap::with_capacity(spec.headers.len());
    for (name, value) in &spec.headers {
        let hn = HeaderName::from_bytes(name.trim().as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        let hv = HeaderValue::from_str(value)
            .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
        logical_headers.append(hn, hv);
    }
    let pool_cfg = SessionPoolConfig::take_from_headers(&mut logical_headers);
    Ok(PreparedUpstream {
        url,
        scope,
        proxy,
        logical_headers,
        pool_cfg,
    })
}

/// The URL the cookie store keys on (`wss` is stored as `https`).
pub(crate) fn cookie_url(url: &Url) -> Url {
    let mut u = url.clone();
    let scheme = match url.scheme() {
        "wss" => "https",
        "ws" => "http",
        other => other,
    };
    let _ = u.set_scheme(scheme);
    u
}

pub(crate) enum ConnectOutcome {
    Connected {
        socket: UpstreamSocket,
        meta: HttpResponseMeta,
        headers: HeaderMap,
    },
    Rejected {
        meta: HttpResponseMeta,
        body: Vec<u8>,
    },
}

/// Dials the upstream with `handshake_headers` (already pooled) and stores the
/// upgrade response cookies (accepted and rejected) in the account jar.
pub(crate) async fn connect(
    prepared: &PreparedUpstream,
    handshake_headers: &HeaderMap,
    spec: &HttpRequestSpec,
    cookies: &ChatGptCookieStore,
) -> Result<ConnectOutcome, String> {
    let jar_url = cookie_url(&prepared.url);
    let existing_cookie = handshake_headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join("; ");
    let existing_cookie = (!existing_cookie.is_empty()).then_some(existing_cookie);
    let cookie = if spec.ephemeral {
        existing_cookie
            .as_deref()
            .and_then(|s| HeaderValue::from_str(s).ok())
    } else {
        cookies.merged_cookie_header_for_url(&prepared.scope, &jar_url, existing_cookie.as_deref())
    };
    let headers = build_handshake_headers(handshake_headers, cookie);

    let mut request = prepared
        .url
        .as_str()
        .into_client_request()
        .map_err(|e| format!("build websocket request: {e}"))?;
    request.headers_mut().extend(headers);

    let dial = dial(
        request,
        prepared.proxy.as_deref(),
        spec.allow_private,
        spec.allow_private_proxy,
    );
    let result = match tokio::time::timeout(HANDSHAKE_TIMEOUT, dial).await {
        Ok(r) => r,
        Err(_) => return Err("connect failed: websocket handshake timed out".to_string()),
    };
    match result {
        Ok((socket, response)) => {
            if !spec.ephemeral {
                cookies.record_header_map(&prepared.scope, &jar_url, response.headers());
            }
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(response.headers()),
            };
            Ok(ConnectOutcome::Connected {
                socket,
                meta,
                headers: response.headers().clone(),
            })
        }
        Err(WsError::Http(response)) => {
            if !spec.ephemeral {
                cookies.record_header_map(&prepared.scope, &jar_url, response.headers());
            }
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(response.headers()),
            };
            let body = response.into_body().unwrap_or_default();
            Ok(ConnectOutcome::Rejected { meta, body })
        }
        Err(err) => Err(format_ws_error(&err)),
    }
}

/// Prefixes transport failures before the upgrade was written with
/// `"connect failed: "` (the core's pre-write classification, like HTTP).
fn format_ws_error(err: &WsError) -> String {
    match err {
        WsError::Io(_) | WsError::Tls(_) | WsError::Url(_) => format!("connect failed: {err}"),
        other => format!("websocket handshake failed: {other}"),
    }
}

/// `websocket-client/src/dialer.rs` `connect` for an explicit route: direct
/// (happy eyeballs, no TCP_NODELAY) or through an http / https / socks5(h)
/// proxy (tunnel via the fork's `connect_via_proxy`), then rustls and the
/// upgrade on the same stream.
async fn dial(
    request: http::Request<()>,
    proxy: Option<&str>,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<(UpstreamSocket, tokio_tungstenite::tungstenite::handshake::client::Response), WsError>
{
    let host = request
        .uri()
        .host()
        .ok_or(WsError::Url(
            tokio_tungstenite::tungstenite::error::UrlError::NoHostName,
        ))?
        .to_string();
    let port = request
        .uri()
        .port_u16()
        .or_else(|| match request.uri().scheme_str() {
            Some("ws") => Some(80),
            Some("wss") => Some(443),
            _ => None,
        })
        .ok_or(WsError::Url(
            tokio_tungstenite::tungstenite::error::UrlError::UnsupportedUrlScheme,
        ))?;
    let tls_config = build_rustls_client_config();

    let stream: Box<dyn AsyncIo> = match proxy {
        None => {
            let addrs = resolve_guarded(&host, port, allow_private).await?;
            Box::new(connect_happy_eyeballs(addrs, TcpStream::connect).await?)
        }
        Some(raw) => {
            let endpoint = ProxyEndpoint::parse(raw)?;
            let addrs = resolve_guarded(
                &endpoint.config.host,
                endpoint.config.port,
                allow_private || allow_private_proxy,
            )
            .await?;
            let tcp = connect_happy_eyeballs(addrs, TcpStream::connect).await?;
            let stream: Box<dyn AsyncIo> = if endpoint.tls {
                let server_name = ServerName::try_from(endpoint.config.host.clone())
                    .map_err(|_| {
                        WsError::Tls(tokio_tungstenite::tungstenite::error::TlsError::InvalidDnsName)
                    })?;
                let tls = TlsConnector::from(Arc::clone(&tls_config))
                    .connect(server_name, tcp)
                    .await
                    .map_err(WsError::Io)?;
                Box::new(tls)
            } else {
                Box::new(tcp)
            };
            tokio_tungstenite::proxy::connect_via_proxy(
                stream,
                &endpoint.config,
                host.trim_start_matches('[').trim_end_matches(']'),
                port,
            )
            .await?
        }
    };

    client_async_tls_with_config(
        request,
        stream,
        Some(websocket_config()),
        Some(Connector::Rustls(tls_config)),
    )
    .await
}

/// `dialer.rs` `ProxyEndpoint`: an `https://` proxy is reached over TLS and
/// then spoken to like an `http://` one.
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct ProxyEndpoint {
    pub config: ProxyConfig,
    pub tls: bool,
}

impl ProxyEndpoint {
    pub(crate) fn parse(raw: &str) -> Result<Self, WsError> {
        let invalid = || {
            WsError::Url(
                tokio_tungstenite::tungstenite::error::UrlError::InvalidProxyConfig(
                    "<redacted>".to_string(),
                ),
            )
        };
        let mut parsed = Url::parse(raw).map_err(|_| invalid())?;
        let tls = parsed.scheme() == "https";
        if tls {
            let port = parsed.port_or_known_default().ok_or_else(invalid)?;
            parsed.set_scheme("http").map_err(|_| invalid())?;
            parsed.set_port(Some(port)).map_err(|_| invalid())?;
        }
        let config = ProxyConfig::parse(parsed.as_str()).map_err(|_| invalid())?;
        Ok(Self { config, tls })
    }
}

/// Resolves `host` locally (`tokio::net::lookup_host`, like the official
/// dialer) and refuses non-public addresses unless allowed.
async fn resolve_guarded(host: &str, port: u16, allow_private: bool) -> Result<Vec<SocketAddr>, WsError> {
    let clean = host
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    let denied = || {
        WsError::Io(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "private or non-public upstream address is not allowed",
        ))
    };
    if let Ok(ip) = clean.parse::<IpAddr>() {
        if !allow_private && !is_public_ip(ip) {
            return Err(denied());
        }
        return Ok(vec![SocketAddr::new(ip, port)]);
    }
    if !allow_private && is_blocked_hostname(&clean.to_ascii_lowercase()) {
        return Err(denied());
    }
    let addrs: Vec<SocketAddr> = tokio::net::lookup_host((clean, port))
        .await
        .map_err(WsError::Io)?
        .collect();
    if !allow_private && addrs.iter().any(|sa| !is_public_ip(sa.ip())) {
        return Err(denied());
    }
    Ok(addrs)
}

/// `dialer.rs` `connect_happy_eyeballs`: first address immediately, then the
/// next one (alternating families) every 250 ms or right after a failure.
pub(crate) async fn connect_happy_eyeballs<T, F, Fut>(
    addresses: Vec<SocketAddr>,
    mut connect: F,
) -> io::Result<T>
where
    F: FnMut(SocketAddr) -> Fut,
    Fut: Future<Output = io::Result<T>>,
{
    let mut addresses = addresses.into_iter();
    let Some(first_address) = addresses.next() else {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "could not resolve to any address",
        ));
    };

    let first_is_ipv4 = first_address.is_ipv4();
    let mut preferred = VecDeque::new();
    let mut alternate = VecDeque::new();
    for address in addresses {
        if address.is_ipv4() == first_is_ipv4 {
            preferred.push_back(address);
        } else {
            alternate.push_back(address);
        }
    }
    let mut addresses = VecDeque::new();
    while !preferred.is_empty() || !alternate.is_empty() {
        if let Some(address) = alternate.pop_front() {
            addresses.push_back(address);
        }
        if let Some(address) = preferred.pop_front() {
            addresses.push_back(address);
        }
    }

    let mut attempts = FuturesUnordered::new();
    attempts.push(connect(first_address));
    let mut next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
    let mut last_error = None;

    loop {
        if addresses.is_empty() {
            match attempts.next().await {
                Some(Ok(stream)) => return Ok(stream),
                Some(Err(error)) => {
                    if attempts.is_empty() {
                        return Err(error);
                    }
                    last_error = Some(error);
                }
                None => {
                    return Err(last_error.unwrap_or_else(|| {
                        io::Error::other("connection attempts ended without an error")
                    }));
                }
            }
            continue;
        }

        tokio::select! {
            result = attempts.next() => {
                match result {
                    Some(Ok(stream)) => return Ok(stream),
                    Some(Err(error)) => {
                        last_error = Some(error);
                        if let Some(address) = addresses.pop_front() {
                            attempts.push(connect(address));
                        }
                        next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
                    }
                    None => {
                        if let Some(address) = addresses.pop_front() {
                            attempts.push(connect(address));
                        }
                        next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
                    }
                }
            }
            _ = sleep_until(next_attempt_at) => {
                if let Some(address) = addresses.pop_front() {
                    attempts.push(connect(address));
                }
                next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
            }
        }
    }
}

/// Reads `x-codex-websocket-max-message-bytes` from the 101 response.
pub(crate) fn max_message_bytes(headers: &HeaderMap) -> Option<usize> {
    headers
        .get(X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.trim().parse::<usize>().ok())
}

/// Reads `x-codex-turn-state` from the 101 response.
pub(crate) fn handshake_turn_state(headers: &HeaderMap) -> Option<String> {
    headers
        .get(X_CODEX_TURN_STATE_HEADER)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}
