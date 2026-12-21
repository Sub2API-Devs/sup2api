//! Upstream Responses WebSocket handshake preparation, per-account connection slots,
//! and TLS configuration aligned with `codex-rs` `rust-v0.179.0`.

mod dialer;

#[cfg(test)]
mod tests;

use std::io;
use std::sync::Arc;
use std::time::Duration;

use http::{header, HeaderMap, HeaderName, HeaderValue};
use rustls::{ClientConfig, RootCertStore};
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::extensions::compression::deflate::DeflateConfig;
use tokio_tungstenite::tungstenite::extensions::ExtensionsConfig;
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;
use tokio_tungstenite::tungstenite::Error as WsError;
use url::Url;

pub(crate) use dialer::UpstreamSocket;
#[cfg(test)]
pub(crate) use dialer::{connect_happy_eyeballs, tunnel, ProxyEndpoint, HAPPY_EYEBALLS_DELAY};

use crate::custom_ca::{cached_custom_ca, ensure_rustls_crypto_provider};
use crate::header_order::{
    is_foreign_client_sdk_header, is_internal_sub2api_header, order_headers, WS_HEADER_ORDER,
    WS_UNKNOWN_AFTER,
};
use crate::http_client::{response_headers_vec, HttpRequestSpec, HttpResponseMeta};
use crate::net_policy::{normalize_proxy_url, validate_url_policy};
use crate::scope::resolve_account_scope;

/// `model-provider-info` default websocket connect timeout.
pub(crate) const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER: &str =
    "x-codex-websocket-max-message-bytes";
pub(crate) const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";

/// Internal handshake header carrying the plugin's per-account connection cap.
pub(crate) const WS_MAX_CONNS_HEADER: &str = "x-sub2api-codex-ws-max-conns";
/// Upper bound of `ws_max_connections` (plugin setting range 1–1024).
const MAX_WS_CONNS_PER_ACCOUNT: usize = 1024;

/// Counts open upstream WebSockets per account; a slot is held from before
/// the dial until the relay ends.
#[derive(Default)]
pub(crate) struct AccountConns {
    open: std::sync::Mutex<std::collections::HashMap<String, usize>>,
}

pub(crate) struct AccountSlot {
    conns: Arc<AccountConns>,
    key: String,
}

impl AccountConns {
    pub(crate) fn acquire(
        self: &Arc<Self>,
        key: &str,
        limit: Option<usize>,
    ) -> Option<AccountSlot> {
        let mut open = self.open.lock().unwrap_or_else(|e| e.into_inner());
        let n = open.entry(key.to_string()).or_insert(0);
        if limit.is_some_and(|l| *n >= l) {
            if *n == 0 {
                open.remove(key);
            }
            return None;
        }
        *n += 1;
        Some(AccountSlot {
            conns: Arc::clone(self),
            key: key.to_string(),
        })
    }

    #[cfg(test)]
    pub(crate) fn open(&self, key: &str) -> usize {
        self.open
            .lock()
            .unwrap()
            .get(key)
            .copied()
            .unwrap_or_default()
    }
}

impl Drop for AccountSlot {
    fn drop(&mut self) {
        let mut open = self.conns.open.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(n) = open.get_mut(&self.key) {
            *n = n.saturating_sub(1);
            if *n == 0 {
                open.remove(&self.key);
            }
        }
    }
}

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
        || is_internal_sub2api_header(name)
        || is_foreign_client_sdk_header(name)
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
/// plus the custom CA, no client auth, every other field at its default.
pub(crate) fn build_rustls_client_config() -> Result<Arc<ClientConfig>, WsError> {
    ensure_rustls_crypto_provider();
    let custom_ca = cached_custom_ca()
        .map_err(|msg| WsError::Io(io::Error::new(io::ErrorKind::InvalidData, msg)))?;
    let mut roots = RootCertStore::empty();
    let native = rustls_native_certs::load_native_certs();
    let _ = roots.add_parsable_certificates(native.certs);
    for der in custom_ca.ders.iter() {
        let _ = roots.add(der.clone());
    }
    Ok(Arc::new(
        ClientConfig::builder()
            .with_root_certificates(roots)
            .with_no_client_auth(),
    ))
}

/// Pieces of a `/ws` bridge request the relay needs after the handshake.
pub(crate) struct PreparedUpstream {
    pub url: Url,
    pub proxy: Option<String>,
    /// Plugin headers after internal `x-sub2api-*` and foreign SDK headers were stripped.
    pub logical_headers: HeaderMap,
    /// Per-account cap on concurrent upstream WebSockets.
    pub max_conns: Option<usize>,
    /// The account the cap counts against: the core's cookie scope when given.
    pub account_key: String,
}

fn parse_ws_max_conns(raw: &str) -> Option<usize> {
    let trimmed = raw.trim();
    if trimmed.eq_ignore_ascii_case("exhausted") {
        return Some(0);
    }
    if let Ok(signed) = trimmed.parse::<i64>() {
        return match signed.cmp(&0) {
            std::cmp::Ordering::Less => Some(0),
            std::cmp::Ordering::Equal => None,
            std::cmp::Ordering::Greater => Some((signed as usize).min(MAX_WS_CONNS_PER_ACCOUNT)),
        };
    }
    trimmed
        .parse::<usize>()
        .ok()
        .filter(|&n| n > 0)
        .map(|n| n.min(MAX_WS_CONNS_PER_ACCOUNT))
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
    let mut max_conns: Option<usize> = None;
    let mut logical_headers = HeaderMap::with_capacity(spec.headers.len());
    for (name, value) in &spec.headers {
        let trimmed_name = name.trim();
        if trimmed_name.eq_ignore_ascii_case(WS_MAX_CONNS_HEADER) {
            max_conns = parse_ws_max_conns(value);
            continue;
        }
        if is_foreign_client_sdk_header(trimmed_name)
            || (spec.from_bridge && is_internal_sub2api_header(trimmed_name))
        {
            continue;
        }
        let hn = HeaderName::from_bytes(trimmed_name.as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        let hv = HeaderValue::from_str(value)
            .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
        logical_headers.append(hn, hv);
    }
    let account_key = spec
        .cookie_scope
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map_or(scope, str::to_string);
    Ok(PreparedUpstream {
        url,
        proxy,
        logical_headers,
        max_conns,
        account_key,
    })
}

pub(crate) enum ConnectOutcome {
    Connected {
        socket: Box<UpstreamSocket>,
        meta: HttpResponseMeta,
        headers: HeaderMap,
    },
    Rejected {
        meta: HttpResponseMeta,
        headers: HeaderMap,
        body: Vec<u8>,
    },
}

/// Dials the upstream with `handshake_headers`, merging any caller-supplied
/// `Cookie` headers into a single trailing `cookie` header in the official order.
pub(crate) async fn connect(
    prepared: &PreparedUpstream,
    handshake_headers: &HeaderMap,
    spec: &HttpRequestSpec,
) -> Result<ConnectOutcome, String> {
    let existing_cookie = handshake_headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join("; ");
    let cookie = (!existing_cookie.is_empty())
        .then(|| HeaderValue::from_str(&existing_cookie).ok())
        .flatten();
    let headers = build_handshake_headers(handshake_headers, cookie);

    let mut request = prepared
        .url
        .as_str()
        .into_client_request()
        .map_err(|e| format!("build websocket request: {e}"))?;
    request.headers_mut().extend(headers);

    let dial_fut = dialer::dial(
        request,
        prepared.proxy.as_deref(),
        spec.allow_private,
        spec.allow_private_proxy,
    );
    let result = match tokio::time::timeout(HANDSHAKE_TIMEOUT, dial_fut).await {
        Ok(r) => r,
        Err(_) => return Err("connect failed: websocket handshake timed out".to_string()),
    };
    match result {
        Ok((socket, response)) => {
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(response.headers()),
            };
            Ok(ConnectOutcome::Connected {
                socket: Box::new(socket),
                meta,
                headers: response.headers().clone(),
            })
        }
        Err(WsError::Http(response)) => {
            let resp_headers = response.headers().clone();
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(&resp_headers),
            };
            let body = response.into_body().unwrap_or_default();
            Ok(ConnectOutcome::Rejected {
                meta,
                headers: resp_headers,
                body,
            })
        }
        Err(err) => Err(dialer::format_ws_error(&err)),
    }
}

pub(crate) fn max_message_bytes(headers: &HeaderMap) -> Option<usize> {
    headers
        .get(X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.trim().parse::<usize>().ok())
}

pub(crate) fn handshake_turn_state(headers: &HeaderMap) -> Option<String> {
    headers
        .get(X_CODEX_TURN_STATE_HEADER)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

pub(crate) fn handshake_models_etag(headers: &HeaderMap) -> Option<String> {
    headers
        .get("x-models-etag")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}
