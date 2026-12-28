//! Happy-Eyeballs TCP dialer, buffered HTTP/SOCKS5 proxy tunneling, and TLS upgrade
//! for upstream Responses WebSockets (`websocket-client/src/dialer.rs` parity).

use std::collections::VecDeque;
use std::future::Future;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use futures_util::stream::FuturesUnordered;
use futures_util::StreamExt;
use rustls::pki_types::ServerName;
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::net::TcpStream;
use tokio::time::{sleep_until, Instant};
use tokio_rustls::TlsConnector;
use tokio_tungstenite::tungstenite::proxy::ProxyConfig;
use tokio_tungstenite::tungstenite::Error as WsError;
use tokio_tungstenite::{client_async_tls_with_config, Connector, MaybeTlsStream, WebSocketStream};
use url::Url;

use super::{build_rustls_client_config, websocket_config};
use crate::net_policy::{
    ensure_public_resolved_host, is_blocked_hostname, is_cloud_metadata_ip, is_metadata_hostname,
    is_public_ip,
};

/// `websocket-client/src/dialer.rs` `HAPPY_EYEBALLS_DELAY`.
pub(crate) const HAPPY_EYEBALLS_DELAY: Duration = Duration::from_millis(250);

/// Async network I/O under the WebSocket (direct TCP, proxy tunnel or TLS to an HTTPS proxy).
pub(crate) trait AsyncIo: AsyncRead + AsyncWrite + Send + Unpin {}
impl<T> AsyncIo for T where T: AsyncRead + AsyncWrite + Send + Unpin {}

pub(crate) type UpstreamSocket = WebSocketStream<MaybeTlsStream<Box<dyn AsyncIo>>>;

pub(crate) fn format_ws_error(err: &WsError) -> String {
    match err {
        WsError::Io(_) | WsError::Tls(_) | WsError::Url(_) => format!("connect failed: {err}"),
        other => format!("websocket handshake failed: {other}"),
    }
}

pub(crate) async fn dial(
    request: http::Request<()>,
    proxy: Option<&str>,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<
    (
        UpstreamSocket,
        tokio_tungstenite::tungstenite::handshake::client::Response,
    ),
    WsError,
> {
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
    let tls_config = build_rustls_client_config()?;

    let stream: Box<dyn AsyncIo> = match proxy {
        None => {
            let addrs = resolve_guarded(&host, port, allow_private).await?;
            Box::new(connect_happy_eyeballs(addrs, TcpStream::connect).await?)
        }
        Some(raw) => {
            let clean_target = host
                .trim_start_matches('[')
                .trim_end_matches(']')
                .trim_end_matches('.');
            if is_metadata_hostname(clean_target)
                || clean_target
                    .parse::<IpAddr>()
                    .is_ok_and(is_cloud_metadata_ip)
            {
                return Err(WsError::Io(io::Error::new(
                    io::ErrorKind::PermissionDenied,
                    "private or non-public upstream address is not allowed",
                )));
            }
            if !allow_private {
                ensure_public_resolved_host(clean_target)
                    .await
                    .map_err(|msg| {
                        WsError::Io(io::Error::new(io::ErrorKind::PermissionDenied, msg))
                    })?;
            }
            let endpoint = ProxyEndpoint::parse(raw)?;
            let addrs = resolve_guarded(
                &endpoint.config.host,
                endpoint.config.port,
                allow_private || allow_private_proxy,
            )
            .await?;
            let tcp = connect_happy_eyeballs(addrs, TcpStream::connect).await?;
            let stream: Box<dyn AsyncIo> = if endpoint.tls {
                let server_name =
                    ServerName::try_from(endpoint.config.host.clone()).map_err(|_| {
                        WsError::Tls(
                            tokio_tungstenite::tungstenite::error::TlsError::InvalidDnsName,
                        )
                    })?;
                let tls = TlsConnector::from(Arc::clone(&tls_config))
                    .connect(server_name, tcp)
                    .await
                    .map_err(WsError::Io)?;
                Box::new(tls)
            } else {
                Box::new(tcp)
            };
            tunnel(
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

/// Opens the proxy tunnel with the fork's `connect_via_proxy`, wrapping the
/// transport in a `BufWriter` so each SOCKS5 / HTTP CONNECT handshake message
/// leaves in a single write segment.
pub(crate) async fn tunnel<S>(
    stream: S,
    config: &ProxyConfig,
    host: &str,
    port: u16,
) -> Result<S, WsError>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let buffered = tokio_tungstenite::proxy::connect_via_proxy(
        tokio::io::BufWriter::new(stream),
        config,
        host,
        port,
    )
    .await?;
    debug_assert!(buffered.buffer().is_empty());
    Ok(buffered.into_inner())
}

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

async fn resolve_guarded(
    host: &str,
    port: u16,
    allow_private: bool,
) -> Result<Vec<SocketAddr>, WsError> {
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
    if is_metadata_hostname(clean) {
        return Err(denied());
    }
    if let Ok(ip) = clean.parse::<IpAddr>() {
        if is_cloud_metadata_ip(ip) || (!allow_private && !is_public_ip(ip)) {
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
    if addrs
        .iter()
        .any(|sa| is_cloud_metadata_ip(sa.ip()) || (!allow_private && !is_public_ip(sa.ip())))
    {
        return Err(denied());
    }
    Ok(addrs)
}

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
