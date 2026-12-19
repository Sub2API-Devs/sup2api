use std::convert::Infallible;
use std::io::Write;
use std::path::PathBuf;
use std::sync::Arc;

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde::Serialize;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite};
use tokio::net::TcpListener;
use tokio::task::JoinSet;

use crate::cookies::ChatGptCookieStore;
use crate::http_client::{
    is_internal_sub2api_header, response_headers_vec, CodexHttpPool, HttpRequestSpec,
    HttpResponseMeta,
};
use crate::{wire_tap, ws_relay, ws_upstream};
use tungstenite::handshake::derive_accept_key;

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_CODEX_BRIDGE_TOKEN";
pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";
pub const DEFAULT_SERVE_BIND: &str = "127.0.0.1:0";
/// Prefix of `X-Sub2api-Bridge-Error` when the helper refuses for its own
/// capacity (CONTRACTS §157.2): the core switches accounts without cooling.
pub const LOCAL_CAPACITY_PREFIX: &str = "local capacity: ";
/// Concurrent `/ws` relays one bridge process serves (design §6.5).
pub const MAX_WS_RELAYS: usize = 1024;

pub(crate) type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ServeListenTarget {
    Tcp(String),
    Unix(PathBuf),
}

pub fn parse_serve_args(args: &[String]) -> Result<ServeListenTarget, String> {
    let mut bind: Option<String> = None;
    let mut unix_path: Option<PathBuf> = None;
    let mut i = 0;

    while i < args.len() {
        match args[i].as_str() {
            "--bind" => {
                i += 1;
                let addr = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--bind requires an address".to_string())?;
                bind = Some(addr.to_string());
            }
            "--unix" => {
                i += 1;
                let raw = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--unix requires a socket path".to_string())?;
                unix_path = Some(PathBuf::from(raw));
            }
            other => return Err(format!("unknown serve flag {other:?}")),
        }
        i += 1;
    }

    match (unix_path, bind) {
        (Some(_), Some(_)) => Err("cannot specify both --unix and --bind".to_string()),
        (Some(path), None) => Ok(ServeListenTarget::Unix(path)),
        (None, Some(addr)) => Ok(ServeListenTarget::Tcp(addr)),
        (None, None) => Ok(ServeListenTarget::Tcp(DEFAULT_SERVE_BIND.to_string())),
    }
}

pub(crate) struct BridgeState {
    pub(crate) token: String,
    pub(crate) pool: CodexHttpPool,
    pub(crate) ws_permits: Arc<tokio::sync::Semaphore>,
    pub(crate) ws_accounts: Arc<ws_upstream::AccountConns>,
    pub(crate) wire_tap: wire_tap::WireTap,
}

impl BridgeState {
    pub(crate) fn new(token: String, pool: CodexHttpPool, wire_tap: wire_tap::WireTap) -> Self {
        Self {
            token,
            pool,
            ws_permits: Arc::new(tokio::sync::Semaphore::new(MAX_WS_RELAYS)),
            ws_accounts: Arc::new(ws_upstream::AccountConns::default()),
            wire_tap,
        }
    }
}

#[derive(Debug, Serialize)]
struct ReadyBanner<'a> {
    network: &'static str,
    addr: &'a str,
    version: &'static str,
}

pub(crate) fn format_ready_banner(network: &'static str, addr: &str) -> Result<String, String> {
    serde_json::to_string(&ReadyBanner {
        network,
        addr,
        version: env!("CARGO_PKG_VERSION"),
    })
    .map_err(|e| e.to_string())
}

fn write_ready_banner(network: &'static str, addr: &str) -> Result<(), String> {
    let banner = format_ready_banner(network, addr)?;
    let mut stdout = std::io::stdout().lock();
    writeln!(stdout, "{banner}").map_err(|e| format!("write ready banner: {e}"))?;
    stdout
        .flush()
        .map_err(|e| format!("flush ready banner: {e}"))
}

fn spawn_shutdown_watcher() -> tokio::sync::watch::Receiver<bool> {
    let (shutdown_tx, shutdown_rx) = tokio::sync::watch::channel(false);
    let stdin_tx = shutdown_tx.clone();
    tokio::spawn(async move {
        let mut stdin = tokio::io::stdin();
        let mut buf = [0u8; 64];
        loop {
            match stdin.read(&mut buf).await {
                Ok(0) | Err(_) => {
                    let _ = stdin_tx.send(true);
                    break;
                }
                Ok(_) => {}
            }
        }
    });
    tokio::spawn(async move {
        #[cfg(unix)]
        {
            use tokio::signal::unix::{signal, SignalKind};
            match signal(SignalKind::terminate()) {
                Ok(mut sigterm) => {
                    tokio::select! {
                        _ = tokio::signal::ctrl_c() => {}
                        _ = sigterm.recv() => {}
                    }
                }
                Err(_) => {
                    let _ = tokio::signal::ctrl_c().await;
                }
            }
        }
        #[cfg(not(unix))]
        {
            let _ = tokio::signal::ctrl_c().await;
        }
        let _ = shutdown_tx.send(true);
    });
    shutdown_rx
}

fn spawn_bridge_conn<IO>(conns: &mut JoinSet<()>, io: IO, state: Arc<BridgeState>)
where
    IO: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    conns.spawn(async move {
        let io = TokioIo::new(io);
        let svc = service_fn(move |req| {
            let st = state.clone();
            async move { Ok::<_, Infallible>(handle_request(st, req).await) }
        });
        let _ = ServerBuilder::new(TokioExecutor::new())
            .serve_connection_with_upgrades(io, svc)
            .await;
    });
}

trait BridgeAccept {
    type Stream: AsyncRead + AsyncWrite + Unpin + Send + 'static;
    async fn accept_stream(&self) -> std::io::Result<Self::Stream>;
}

impl BridgeAccept for TcpListener {
    type Stream = tokio::net::TcpStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (tcp, _) = self.accept().await?;
        let _ = tcp.set_nodelay(true);
        Ok(tcp)
    }
}

#[cfg(unix)]
impl BridgeAccept for tokio::net::UnixListener {
    type Stream = tokio::net::UnixStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (stream, _) = self.accept().await?;
        Ok(stream)
    }
}

async fn run_accept_loop<L: BridgeAccept>(listener: &L, state: Arc<BridgeState>) {
    let mut shutdown_rx = spawn_shutdown_watcher();
    let mut conns = JoinSet::new();

    loop {
        tokio::select! {
            changed = shutdown_rx.changed() => {
                if changed.is_err() || *shutdown_rx.borrow() {
                    break;
                }
            }
            Some(_) = conns.join_next(), if !conns.is_empty() => {}
            accepted = listener.accept_stream() => {
                if let Ok(stream) = accepted {
                    spawn_bridge_conn(&mut conns, stream, state.clone());
                }
            }
        }
    }
    conns.abort_all();
}

pub async fn run_serve(target: ServeListenTarget) -> Result<(), String> {
    #[cfg(not(unix))]
    if matches!(target, ServeListenTarget::Unix(_)) {
        return Err("--unix is only supported on unix platforms".to_string());
    }

    let token = std::env::var(BRIDGE_TOKEN_ENV).unwrap_or_default();
    if token.len() < 16 {
        return Err(format!(
            "{BRIDGE_TOKEN_ENV} must be set to at least 16 characters"
        ));
    }

    let cookies = Arc::new(ChatGptCookieStore::new());
    let pool = CodexHttpPool::new(cookies);

    match target {
        ServeListenTarget::Tcp(bind_addr) => serve_tcp(&bind_addr, token, pool).await,
        #[cfg(unix)]
        ServeListenTarget::Unix(path) => serve_unix(path, token, pool).await,
        #[cfg(not(unix))]
        ServeListenTarget::Unix(_) => unreachable!(),
    }
}

async fn bind_loopback_tcp(bind_addr: &str) -> Result<(TcpListener, std::net::SocketAddr), String> {
    let addrs: Vec<std::net::SocketAddr> = tokio::net::lookup_host(bind_addr)
        .await
        .map_err(|e| format!("resolve bind address {bind_addr}: {e}"))?
        .collect();
    if addrs.is_empty() {
        return Err(format!("bind {bind_addr}: resolved no socket addresses"));
    }
    if addrs.iter().any(|sa| !sa.ip().is_loopback()) {
        return Err(format!(
            "refusing non-loopback bind address {bind_addr:?}; bridge server must bind loopback"
        ));
    }
    let listener = TcpListener::bind(addrs.as_slice())
        .await
        .map_err(|e| format!("bind {bind_addr}: {e}"))?;
    let local_addr = listener
        .local_addr()
        .map_err(|e| format!("read local addr: {e}"))?;
    if !local_addr.ip().is_loopback() {
        return Err(format!(
            "refusing non-loopback bound address {local_addr}; bridge server must bind loopback"
        ));
    }
    Ok((listener, local_addr))
}

async fn serve_tcp(bind_addr: &str, token: String, pool: CodexHttpPool) -> Result<(), String> {
    let (listener, local_addr) = bind_loopback_tcp(bind_addr).await?;
    write_ready_banner("tcp", &local_addr.to_string())?;
    let wire_tap = wire_tap::WireTap::spawn_stdout();
    let state = Arc::new(BridgeState::new(token, pool, wire_tap));
    run_accept_loop(&listener, state).await;
    Ok(())
}

#[cfg(unix)]
struct UnixSocketGuard(PathBuf);

#[cfg(unix)]
impl Drop for UnixSocketGuard {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

#[cfg(unix)]
fn ensure_private_parent_dir(parent: &std::path::Path) -> Result<(), String> {
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};

    if parent.as_os_str().is_empty() || parent.exists() {
        return Ok(());
    }
    let mut missing = Vec::new();
    let mut cur = Some(parent);
    while let Some(dir) = cur {
        if dir.as_os_str().is_empty() || dir.exists() {
            break;
        }
        missing.push(dir.to_path_buf());
        cur = dir.parent();
    }
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(parent)
        .map_err(|e| format!("create socket parent dir {}: {e}", parent.display()))?;
    for dir in missing {
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700))
            .map_err(|e| format!("chmod 0700 {}: {e}", dir.display()))?;
    }
    Ok(())
}

#[cfg(unix)]
fn prepare_unix_listener(
    path: &std::path::Path,
) -> Result<(tokio::net::UnixListener, UnixSocketGuard), String> {
    use std::os::unix::fs::PermissionsExt;

    if let Some(parent) = path.parent().filter(|p| !p.as_os_str().is_empty()) {
        ensure_private_parent_dir(parent)?;
    }
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.is_dir() {
                return Err(format!("socket path {} is a directory", path.display()));
            }
            std::fs::remove_file(path)
                .map_err(|e| format!("remove stale socket {}: {e}", path.display()))?;
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("inspect socket path {}: {e}", path.display())),
    }

    let listener = tokio::net::UnixListener::bind(path)
        .map_err(|e| format!("bind unix socket {}: {e}", path.display()))?;
    let guard = UnixSocketGuard(path.to_path_buf());
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
        .map_err(|e| format!("chmod 0600 {}: {e}", path.display()))?;
    Ok((listener, guard))
}

#[cfg(unix)]
async fn serve_unix(path: PathBuf, token: String, pool: CodexHttpPool) -> Result<(), String> {
    let (listener, socket_guard) = prepare_unix_listener(&path)?;
    write_ready_banner("unix", &path.to_string_lossy())?;
    let wire_tap = wire_tap::WireTap::spawn_stdout();
    let state = Arc::new(BridgeState::new(token, pool, wire_tap));
    run_accept_loop(&listener, state).await;
    drop(listener);
    drop(socket_guard);
    Ok(())
}

pub(crate) fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

pub(crate) fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
    Full::new(bytes.into())
        .map_err(|never| match never {})
        .boxed()
}

pub(crate) fn sanitize_bridge_error_ascii(msg: &str) -> String {
    let mut out = String::with_capacity(msg.len());
    for c in msg.chars() {
        if !c.is_ascii() {
            use std::fmt::Write;
            let _ = write!(out, "\\u{{{:04x}}}", c as u32);
        } else if c.is_ascii_control() {
            out.push(' ');
        } else {
            out.push(c);
        }
    }
    out
}

pub(crate) fn error_response(status: StatusCode, msg: &str) -> Response<BoxBody> {
    let clean = sanitize_bridge_error_ascii(msg);
    let mut resp = Response::new(full_body(clean.clone()));
    *resp.status_mut() = status;
    if let Ok(hv) = HeaderValue::from_str(&clean) {
        resp.headers_mut().insert(HEADER_BRIDGE_ERROR, hv);
    }
    resp
}

pub(crate) fn decode_meta<T: serde::de::DeserializeOwned>(
    req: &Request<Incoming>,
) -> Result<T, String> {
    let raw = req
        .headers()
        .get(HEADER_BRIDGE_META)
        .and_then(|v| v.to_str().ok())
        .ok_or_else(|| "missing x-sub2api-bridge-meta header".to_string())?;
    let bytes = URL_SAFE_NO_PAD
        .decode(raw)
        .map_err(|e| format!("decode bridge meta base64: {e}"))?;
    serde_json::from_slice(&bytes).map_err(|e| format!("decode bridge meta json: {e}"))
}

pub(crate) fn encode_resp_meta(meta: &HttpResponseMeta) -> Result<HeaderValue, String> {
    let json = serde_json::to_vec(meta).map_err(|e| e.to_string())?;
    let b64 = URL_SAFE_NO_PAD.encode(json);
    HeaderValue::from_str(&b64).map_err(|e| e.to_string())
}

pub(crate) async fn handle_request(
    state: Arc<BridgeState>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    let given = req
        .headers()
        .get(HEADER_BRIDGE_TOKEN)
        .map(HeaderValue::as_bytes)
        .unwrap_or_default();
    if !constant_time_eq(given, state.token.as_bytes()) {
        return error_response(StatusCode::UNAUTHORIZED, "unauthorized bridge call");
    }

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/healthz") => Response::new(full_body("ok")),
        (&Method::POST, "/http") => handle_http_proxy(&state, req).await,
        (&Method::GET, "/ws") => handle_ws_proxy(state, req).await,
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

async fn handle_http_proxy(state: &BridgeState, req: Request<Incoming>) -> Response<BoxBody> {
    match proxy_http_inner(state, req).await {
        Ok(resp) => resp,
        Err((status, msg)) => {
            if status == StatusCode::BAD_GATEWAY {
                log_upstream_error("http", &msg);
            }
            error_response(status, &msg)
        }
    }
}

/// One stderr line per failed upstream call (it lands in the plugin's log),
/// so a transport failure is visible beyond the bridge error header. The
/// message never carries the token or headers; URL user info (a proxy's
/// credentials) is removed all the same.
fn log_upstream_error(transport: &str, msg: &str) {
    eprintln!(
        "sub2api-codex-cli: {transport} upstream error: {}",
        sanitize_bridge_error_ascii(&redact_url_userinfo(msg))
    );
}

/// `msg` with the user info of every `scheme://user:pass@` in it replaced.
pub(crate) fn redact_url_userinfo(msg: &str) -> String {
    let mut out = String::with_capacity(msg.len());
    let mut rest = msg;
    while let Some(i) = rest.find("://") {
        let (head, tail) = rest.split_at(i + 3);
        out.push_str(head);
        let authority_end = tail
            .find(|c: char| c.is_whitespace() || matches!(c, '/' | '?' | '#'))
            .unwrap_or(tail.len());
        match tail[..authority_end].rfind('@') {
            Some(at) => {
                out.push_str("***");
                rest = &tail[at..];
            }
            None => rest = tail,
        }
    }
    out.push_str(rest);
    out
}

/// `GET /ws`: dials the upstream Responses WebSocket with the official
/// fingerprint, then upgrades the core's loopback connection (no compression on
/// this hop) and relays (`ws_relay`). The upstream 101 headers go back in
/// `X-Sub2api-Bridge-Resp`; a rejected upgrade comes back as a plain response
/// with the upstream status, headers and body.
async fn handle_ws_proxy(state: Arc<BridgeState>, mut req: Request<Incoming>) -> Response<BoxBody> {
    let mut spec: HttpRequestSpec = match decode_meta(&req) {
        Ok(s) => s,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    spec.from_bridge = true;
    let obs_ctx = wire_tap::ObsCtx::from_spec(&spec);
    let upgrade_requested = req
        .headers()
        .get(header::UPGRADE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.eq_ignore_ascii_case("websocket"));
    let Some(accept_key) = req
        .headers()
        .get(header::SEC_WEBSOCKET_KEY)
        .map(|k| derive_accept_key(k.as_bytes()))
    else {
        return error_response(StatusCode::BAD_REQUEST, "missing Sec-WebSocket-Key");
    };
    if !upgrade_requested {
        return error_response(StatusCode::BAD_REQUEST, "missing Upgrade: websocket");
    }
    let Ok(permit) = state.ws_permits.clone().try_acquire_owned() else {
        return error_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &format!(
                "{LOCAL_CAPACITY_PREFIX}too many concurrent websocket relays ({MAX_WS_RELAYS})"
            ),
        );
    };

    let prepared = match ws_upstream::prepare(&spec) {
        Ok(p) => p,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    // Per-account cap (plugin `ws_max_connections`): a local error, so the
    // core treats it like a failed dial and may pick another account.
    let Some(account_slot) = state
        .ws_accounts
        .acquire(&prepared.account_key, prepared.max_conns)
    else {
        return error_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &format!(
                "{LOCAL_CAPACITY_PREFIX}websocket connection limit for this account reached ({})",
                prepared.max_conns.unwrap_or_default()
            ),
        );
    };

    let dial_started = std::time::Instant::now();
    let outcome = match ws_upstream::connect(&prepared, &prepared.logical_headers, &spec).await {
        Ok(o) => o,
        Err(e) => {
            log_upstream_error("websocket", &e);
            return error_response(StatusCode::BAD_GATEWAY, &e);
        }
    };
    let connect_ms = dial_started.elapsed().as_millis() as u64;

    match outcome {
        ws_upstream::ConnectOutcome::Rejected {
            meta,
            headers,
            body,
        } => {
            state
                .wire_tap
                .emit_headers("ws", &spec.url, meta.status, &obs_ctx, &headers);
            let mut resp = Response::new(full_body(body));
            *resp.status_mut() =
                StatusCode::from_u16(meta.status).unwrap_or(StatusCode::BAD_GATEWAY);
            for (k, v) in &meta.headers {
                if let (Ok(hn), Ok(hv)) = (
                    http::HeaderName::from_bytes(k.as_bytes()),
                    HeaderValue::from_str(v),
                ) {
                    if hn != header::CONTENT_LENGTH {
                        resp.headers_mut().append(hn, hv);
                    }
                }
            }
            if let Ok(hv) = encode_resp_meta(&meta) {
                resp.headers_mut().insert(HEADER_BRIDGE_RESP, hv);
            }
            resp
        }
        ws_upstream::ConnectOutcome::Connected {
            socket,
            meta,
            headers,
        } => {
            state
                .wire_tap
                .emit_headers("ws", &spec.url, meta.status, &obs_ctx, &headers);
            let meta_hv = match encode_resp_meta(&meta) {
                Ok(hv) => hv,
                Err(e) => return error_response(StatusCode::INTERNAL_SERVER_ERROR, &e),
            };
            let handshake_ts = ws_upstream::handshake_turn_state(&headers)
                .filter(|_| !ws_relay::opened_by_prewarm(&prepared.logical_headers));
            let conn = ws_relay::ConnState::new(
                state.wire_tap.clone(),
                obs_ctx,
                Some(connect_ms),
                ws_upstream::max_message_bytes(&headers),
                handshake_ts,
                ws_upstream::handshake_models_etag(&headers),
            );
            let on_upgrade = hyper::upgrade::on(&mut req);
            tokio::spawn(async move {
                let _permit = permit;
                let _account_slot = account_slot;
                let Ok(upgraded) = on_upgrade.await else {
                    return;
                };
                // The loopback hop never negotiates permessage-deflate.
                let local = tokio_tungstenite::WebSocketStream::from_raw_socket(
                    TokioIo::new(upgraded),
                    tungstenite::protocol::Role::Server,
                    None,
                )
                .await;
                ws_relay::run(local, socket, conn).await;
            });

            let mut resp = Response::new(full_body(Bytes::new()));
            *resp.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
            let h = resp.headers_mut();
            h.insert(header::UPGRADE, HeaderValue::from_static("websocket"));
            h.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
            if let Ok(hv) = HeaderValue::from_str(&accept_key) {
                h.insert(header::SEC_WEBSOCKET_ACCEPT, hv);
            }
            h.insert(HEADER_BRIDGE_RESP, meta_hv);
            resp
        }
    }
}

async fn proxy_http_inner(
    state: &BridgeState,
    req: Request<Incoming>,
) -> Result<Response<BoxBody>, (StatusCode, String)> {
    let mut spec: HttpRequestSpec = decode_meta(&req).map_err(|e| (StatusCode::BAD_REQUEST, e))?;
    spec.from_bridge = true;
    let obs_ctx = wire_tap::ObsCtx::from_spec(&spec);
    spec.headers.retain(|(k, _)| !is_internal_sub2api_header(k));

    let is_codex_post = spec.method.trim().eq_ignore_ascii_case("POST")
        && url::Url::parse(&spec.url)
            .is_ok_and(|u| crate::turn_state::is_codex_responses_endpoint(&u));
    let collected = req
        .into_body()
        .collect()
        .await
        .map_err(|e| (StatusCode::BAD_REQUEST, format!("read body: {e}")))?;

    let started_at = std::time::Instant::now();
    let upstream_resp = state
        .pool
        .execute(&spec, collected.to_bytes())
        .await
        .map_err(|e| (StatusCode::BAD_GATEWAY, e))?;
    let connect_ms = started_at.elapsed().as_millis() as u64;
    let status_u16 = upstream_resp.status().as_u16();

    // Immediately deliver the `"kind": "headers"` observation BEFORE returning
    // the response to Core so back-to-back requests see new Set-Cookie / ETag.
    state.wire_tap.emit_headers(
        "http",
        &spec.url,
        status_u16,
        &obs_ctx,
        upstream_resp.headers(),
    );

    let turn_tap = if is_codex_post {
        wire_tap::HttpTurnTap::new(
            state.wire_tap.clone(),
            status_u16,
            obs_ctx,
            started_at,
            connect_ms,
            upstream_resp.headers(),
        )
    } else {
        None
    };

    // codex-rs stops reading a Responses stream at its terminal event and
    // drops it (codex-api sse/responses.rs `process_sse`), so the connection
    // ends without reading the rest and without a TLS close_notify.
    let scanner = SseTerminal::for_response(is_codex_post, upstream_resp.headers());

    let meta = HttpResponseMeta {
        status: status_u16,
        version: format!("{:?}", upstream_resp.version()),
        headers: response_headers_vec(upstream_resp.headers()),
    };
    let meta_hv = encode_resp_meta(&meta).map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e))?;

    let stream = futures_util::stream::unfold(
        (
            Box::pin(upstream_resp.bytes_stream()),
            turn_tap,
            scanner,
            false,
        ),
        |(mut upstream, mut turn_tap, mut scanner, done)| async move {
            if done {
                return None;
            }
            match upstream.next().await {
                None => {
                    if let Some(ref mut tap) = turn_tap {
                        tap.finish(false);
                    }
                    None
                }
                Some(Err(err)) => {
                    if let Some(ref mut tap) = turn_tap {
                        tap.finish(true);
                    }
                    Some((
                        Err(std::io::Error::other(err)),
                        (upstream, turn_tap, scanner, true),
                    ))
                }
                Some(Ok(chunk)) => {
                    let end = scanner.as_mut().and_then(|s| s.feed(&chunk));
                    let chunk = match end {
                        Some(n) => chunk.slice(..n),
                        None => chunk,
                    };
                    if let Some(ref mut tap) = turn_tap {
                        tap.observe_chunk(&chunk);
                        if end.is_some() {
                            tap.finish(false);
                        }
                    }
                    Some((
                        Ok(Frame::data(chunk)),
                        (upstream, turn_tap, scanner, end.is_some()),
                    ))
                }
            }
        },
    );

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}

/// Finds the end of a Responses SSE stream's terminal event
/// (`response.completed`, `response.incomplete` or `response.failed`): the
/// events codex-rs stops reading at. Each byte is scanned once: `scanned`
/// is how far `pending` has been searched for an event's end.
#[derive(Default)]
pub(crate) struct SseTerminal {
    pending: Vec<u8>,
    scanned: usize,
    off: bool,
}

/// Events larger than this are not scanned (the stream is then read to its end).
const MAX_SSE_EVENT: usize = 32 << 20;

impl SseTerminal {
    /// The scanner of a Codex Responses stream relayed for the core
    /// (`relay`), None for another response or one with a content encoding:
    /// the core decodes that body itself (clitransport `upstreamResponse`),
    /// so it is passed on whole, to the end of its compressed frame (a cut
    /// cannot fall on the terminal event's end, and a truncated frame would
    /// fail the core's decoder).
    pub(crate) fn for_response(relay: bool, headers: &reqwest::header::HeaderMap) -> Option<Self> {
        let encoded = headers
            .get(reqwest::header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|v| {
                let v = v.trim();
                !v.is_empty() && !v.eq_ignore_ascii_case("identity")
            });
        (relay && !encoded).then(Self::default)
    }

    /// Feeds one chunk; returns how many of its bytes run through the end of
    /// the terminal event, once that event is complete.
    pub(crate) fn feed(&mut self, chunk: &[u8]) -> Option<usize> {
        if self.off {
            return None;
        }
        let base = self.pending.len();
        self.pending.extend_from_slice(chunk);
        let mut start = 0;
        loop {
            // A separator may straddle the last chunk boundary: back up by
            // its length less one.
            let from = start.max(self.scanned.saturating_sub(3));
            let Some((pos, sep)) = find_event_end(&self.pending[from..]) else {
                self.scanned = self.pending.len();
                break;
            };
            let pos = from + pos;
            let end = pos + sep;
            if is_terminal_event(&self.pending[start..pos]) {
                self.pending = Vec::new();
                self.off = true;
                return Some(end - base);
            }
            start = end;
            self.scanned = end;
        }
        self.pending.drain(..start);
        self.scanned -= start;
        if self.pending.len() > MAX_SSE_EVENT {
            self.pending = Vec::new();
            self.off = true;
        }
        None
    }
}

fn find_event_end(b: &[u8]) -> Option<(usize, usize)> {
    let lf = b.windows(2).position(|w| w == b"\n\n");
    let crlf = b.windows(4).position(|w| w == b"\r\n\r\n");
    match (lf, crlf) {
        (Some(a), Some(c)) if c < a => Some((c, 4)),
        (Some(a), _) => Some((a, 2)),
        (None, Some(c)) => Some((c, 4)),
        (None, None) => None,
    }
}

fn is_terminal_event(event: &[u8]) -> bool {
    let text = String::from_utf8_lossy(event);
    let mut data = String::new();
    for line in text.lines() {
        if let Some(d) = line.strip_prefix("data:") {
            if !data.is_empty() {
                data.push('\n');
            }
            data.push_str(d.strip_prefix(' ').unwrap_or(d));
        }
    }
    let kind = serde_json::from_str::<serde_json::Value>(&data)
        .ok()
        .and_then(|v| v.get("type").and_then(|t| t.as_str()).map(str::to_string));
    matches!(
        kind.as_deref(),
        Some("response.completed" | "response.incomplete" | "response.failed")
    )
}

#[cfg(test)]
mod tests {
    use tokio_tungstenite::tungstenite::client::IntoClientRequest;

    use super::*;

    #[test]
    fn sse_terminal_ends_after_the_terminal_event() {
        let mut t = SseTerminal::default();
        let a = b"event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":";
        assert_eq!(t.feed(a), None);
        let b = b"\"response.completed\",\"response\":{}}\n\ntrailing";
        assert_eq!(t.feed(b), Some(b.len() - "trailing".len()));
        assert_eq!(t.feed(b"more"), None);

        let mut t = SseTerminal::default();
        let c = b"data: {\"type\":\"response.failed\"}\r\n\r\n";
        assert_eq!(t.feed(c), Some(c.len()));

        let mut t = SseTerminal::default();
        assert_eq!(
            t.feed(b"data: {\"type\":\"response.output_text.delta\"}\n\n"),
            None
        );

        // A separator split across chunks.
        let mut t = SseTerminal::default();
        assert_eq!(t.feed(b"data: {\"type\":\"response.completed\"}\r\n"), None);
        assert_eq!(t.feed(b"\r"), None);
        assert_eq!(t.feed(b"\nafter"), Some(1));
    }

    #[test]
    fn sse_terminal_scans_each_byte_once() {
        // A 4 MiB event fed a byte at a time: quadratic rescanning would take
        // minutes; the terminal event after it still ends the stream.
        let mut t = SseTerminal::default();
        let big = format!(
            "data: {{\"type\":\"response.output_text.delta\",\"delta\":\"{}\"}}\n\n",
            "x".repeat(4 << 20)
        );
        let started = std::time::Instant::now();
        for b in big.as_bytes() {
            assert_eq!(t.feed(std::slice::from_ref(b)), None);
        }
        assert!(t.pending.is_empty() && t.scanned == 0);
        assert!(started.elapsed() < std::time::Duration::from_secs(20));
        let end = b"data: {\"type\":\"response.incomplete\"}\n\n";
        assert_eq!(t.feed(end), Some(end.len()));
    }

    #[test]
    fn sse_terminal_only_scans_identity_bodies() {
        use reqwest::header::{HeaderMap, HeaderValue, CONTENT_ENCODING};
        let mut h = HeaderMap::new();
        assert!(SseTerminal::for_response(true, &h).is_some());
        assert!(SseTerminal::for_response(false, &h).is_none());
        h.insert(CONTENT_ENCODING, HeaderValue::from_static("identity"));
        assert!(SseTerminal::for_response(true, &h).is_some());
        // A compressed stream is relayed whole: the core decodes it, and the
        // terminal event's bytes are not visible in it anyway.
        for enc in ["gzip", "zstd", "br"] {
            h.insert(CONTENT_ENCODING, HeaderValue::from_static(enc));
            assert!(SseTerminal::for_response(true, &h).is_none(), "{enc}");
        }
    }

    fn vec_args(items: &[&str]) -> Vec<String> {
        items.iter().map(|s| (*s).to_string()).collect()
    }

    #[test]
    fn parse_serve_args_handles_default_bind_unix_and_errors() {
        assert_eq!(
            parse_serve_args(&[]).unwrap(),
            ServeListenTarget::Tcp("127.0.0.1:0".to_string())
        );
        assert_eq!(
            parse_serve_args(&vec_args(&["--bind", "127.0.0.1:9100"])).unwrap(),
            ServeListenTarget::Tcp("127.0.0.1:9100".to_string())
        );
        assert_eq!(
            parse_serve_args(&vec_args(&["--unix", "/tmp/codex-bridge.sock"])).unwrap(),
            ServeListenTarget::Unix(PathBuf::from("/tmp/codex-bridge.sock"))
        );
        assert!(parse_serve_args(&vec_args(&[
            "--bind",
            "127.0.0.1:0",
            "--unix",
            "/tmp/a.sock"
        ]))
        .is_err());
        assert!(parse_serve_args(&vec_args(&["--unix"])).is_err());
        assert!(parse_serve_args(&vec_args(&["--bind"])).is_err());
        assert!(parse_serve_args(&vec_args(&["--ws"])).is_err());
    }

    #[test]
    fn ready_banner_serializes_network_addr_and_version() {
        let tcp_raw = format_ready_banner("tcp", "127.0.0.1:43210").unwrap();
        let tcp_val: serde_json::Value = serde_json::from_str(&tcp_raw).unwrap();
        assert_eq!(tcp_val["network"], "tcp");
        assert_eq!(tcp_val["addr"], "127.0.0.1:43210");
        assert_eq!(tcp_val["version"], "0.179.0");
        assert_eq!(tcp_val["version"], env!("CARGO_PKG_VERSION"));

        let unix_raw = format_ready_banner("unix", "/tmp/sub2api-codex.sock").unwrap();
        let unix_val: serde_json::Value = serde_json::from_str(&unix_raw).unwrap();
        assert_eq!(unix_val["network"], "unix");
        assert_eq!(unix_val["addr"], "/tmp/sub2api-codex.sock");
        assert_eq!(unix_val["version"], "0.179.0");
        assert_eq!(unix_val["version"], env!("CARGO_PKG_VERSION"));
    }

    #[cfg(not(unix))]
    #[tokio::test]
    async fn unix_target_returns_clear_platform_error_on_non_unix() {
        let err = run_serve(ServeListenTarget::Unix(PathBuf::from("bridge.sock")))
            .await
            .unwrap_err();
        assert_eq!(err, "--unix is only supported on unix platforms");
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn prepare_unix_listener_replaces_stale_socket_and_cleans_up_on_drop() {
        use std::os::unix::fs::PermissionsExt;

        let dir = std::env::temp_dir().join(format!("sub2api-codex-uds-{}", std::process::id()));
        let sock_path = dir.join("nested").join("bridge.sock");
        let _ = std::fs::remove_dir_all(&dir);

        let (listener, guard) = prepare_unix_listener(&sock_path).unwrap();
        let parent_mode = std::fs::metadata(sock_path.parent().unwrap())
            .unwrap()
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(parent_mode, 0o700);
        let mode = std::fs::metadata(&sock_path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);

        drop(listener);
        drop(guard);
        assert!(!sock_path.exists());

        // Stale regular file at socket path is also replaced cleanly.
        std::fs::write(&sock_path, b"stale").unwrap();
        let (listener2, guard2) = prepare_unix_listener(&sock_path).unwrap();
        drop(listener2);
        drop(guard2);
        assert!(!sock_path.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }

    async fn spawn_test_bridge(token: &str) -> std::net::SocketAddr {
        spawn_test_bridge_with(BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
            wire_tap::WireTap::noop(),
        ))
        .await
    }

    async fn spawn_test_bridge_with(state: BridgeState) -> std::net::SocketAddr {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let state = Arc::new(state);
        tokio::spawn(async move {
            while let Ok((tcp, _)) = listener.accept().await {
                let st = state.clone();
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(move |req| {
                        let st = st.clone();
                        async move { Ok::<_, Infallible>(handle_request(st, req).await) }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection_with_upgrades(io, svc)
                        .await;
                });
            }
        });
        addr
    }

    #[tokio::test]
    async fn bridge_proxies_http_sse_and_rejects_unknown_endpoints() {
        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((tcp, _)) = up_listener.accept().await {
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(|req: Request<Incoming>| async move {
                        if req.uri().path() != "/backend-api/codex/responses" {
                            return Ok::<_, Infallible>(error_response(
                                StatusCode::NOT_FOUND,
                                "not found",
                            ));
                        }
                        let ce = req
                            .headers()
                            .get(header::CONTENT_ENCODING)
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or_default()
                            .to_string();
                        let ae = req
                            .headers()
                            .get(header::ACCEPT_ENCODING)
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or_default()
                            .to_string();
                        let body = req.into_body().collect().await.unwrap().to_bytes();
                        assert_eq!(ce, "zstd");
                        assert_eq!(ae, "zstd,gzip");
                        assert_eq!(&body[..4], &[0x28, 0xB5, 0x2F, 0xFD]);
                        let mut r =
                            Response::new(full_body("data: {\"type\":\"response.completed\"}\n\n"));
                        r.headers_mut().insert(
                            header::CONTENT_TYPE,
                            HeaderValue::from_static("text/event-stream"),
                        );
                        r.headers_mut().insert(
                            "x-codex-primary-used-percent",
                            HeaderValue::from_static("17"),
                        );
                        Ok(r)
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(io, svc)
                        .await;
                });
            }
        });

        let token = "test-secret-bridge-token-0123456789";
        let bridge_addr = spawn_test_bridge(token).await;
        let client = reqwest::Client::builder().no_proxy().build().unwrap();

        // 1. Health check & unauthorized rejection
        let unauth = client
            .get(format!("http://{bridge_addr}/healthz"))
            .send()
            .await
            .unwrap();
        assert_eq!(unauth.status(), StatusCode::UNAUTHORIZED);

        let health = client
            .get(format!("http://{bridge_addr}/healthz"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .send()
            .await
            .unwrap();
        assert_eq!(health.status(), StatusCode::OK);
        assert_eq!(health.text().await.unwrap(), "ok");

        // 2. Test /http SSE + zstd request compression + response metadata
        let http_spec = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("http://{up_addr}/backend-api/codex/responses"),
            headers: vec![("content-type".into(), "application/json".into())],
            proxy: None,
            follow_redirects: false,
            allow_private: true,
            allow_private_proxy: false,
            compress_zstd: true,
            cookie_scope: None,
            ephemeral: false,
            from_bridge: true,
        };
        let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&http_spec).unwrap());
        let resp = client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(HEADER_BRIDGE_META, meta_b64)
            .body(r#"{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}"#)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status().as_u16(), 200);
        let resp_meta: HttpResponseMeta = serde_json::from_slice(
            &URL_SAFE_NO_PAD
                .decode(
                    resp.headers()
                        .get(HEADER_BRIDGE_RESP)
                        .unwrap()
                        .to_str()
                        .unwrap(),
                )
                .unwrap(),
        )
        .unwrap();
        assert_eq!(resp_meta.status, 200);
        assert!(resp_meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-primary-used-percent" && v == "17"));
        let sse = resp.text().await.unwrap();
        assert!(sse.contains("response.completed"));

        // 3. /ws exists now: a plain GET without the upgrade handshake is a
        // bad request, a wrong token is still unauthorized.
        let ws_resp = client
            .get(format!("http://{bridge_addr}/ws"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(HEADER_BRIDGE_META, URL_SAFE_NO_PAD.encode(b"{\"method\":\"GET\",\"url\":\"wss://chatgpt.com/backend-api/codex/responses\"}"))
            .send()
            .await
            .unwrap();
        assert_eq!(ws_resp.status(), StatusCode::BAD_REQUEST);
        assert!(ws_resp.headers().contains_key(HEADER_BRIDGE_ERROR));
        let ws_unauth = client
            .get(format!("http://{bridge_addr}/ws"))
            .send()
            .await
            .unwrap();
        assert_eq!(ws_unauth.status(), StatusCode::UNAUTHORIZED);
        let unknown = client
            .post(format!("http://{bridge_addr}/nope"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .send()
            .await
            .unwrap();
        assert_eq!(unknown.status(), StatusCode::NOT_FOUND);
    }

    #[tokio::test]
    async fn bridge_http_is_stateless_strips_sub2api_headers_and_emits_wire_tap_ndjson() {
        use serde_json::Value;
        use std::sync::Mutex;

        #[derive(Clone)]
        struct SeenReq {
            headers: http::HeaderMap,
            raw_body: Vec<u8>,
        }

        let seen_reqs: Arc<Mutex<Vec<SeenReq>>> = Arc::new(Mutex::new(Vec::new()));
        let seen_clone = seen_reqs.clone();
        let fernet_sig = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";

        let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let upstream_addr = upstream.local_addr().unwrap();
        tokio::spawn(async move {
            let mut call_seq = 0usize;
            while let Ok((stream, _)) = upstream.accept().await {
                call_seq += 1;
                let this_call = call_seq;
                let seen_inner = seen_clone.clone();
                tokio::spawn(async move {
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let seen_req = seen_inner.clone();
                        async move {
                            let headers = req.headers().clone();
                            let raw_bytes =
                                req.into_body().collect().await.unwrap().to_bytes().to_vec();
                            seen_req.lock().unwrap().push(SeenReq {
                                headers,
                                raw_body: raw_bytes,
                            });
                            if this_call == 1 {
                                let sse = format!(
                                    "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_b1\"}}}}\n\n\
                                     data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_sig}\"}}}}\n\n\
                                     data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
                                     data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_b1\",\"usage\":{{\"input_tokens\":100,\"input_tokens_details\":{{\"cached_tokens\":40}},\"output_tokens\":25,\"output_tokens_details\":{{\"reasoning_tokens\":8}},\"total_tokens\":125}}}}}}\n\n"
                                );
                                let mut resp = Response::new(full_body(sse));
                                resp.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("text/event-stream"),
                                );
                                resp.headers_mut().append(
                                    header::SET_COOKIE,
                                    HeaderValue::from_static("__cf_bm=bm_1; Path=/; HttpOnly"),
                                );
                                resp.headers_mut().append(
                                    header::SET_COOKIE,
                                    HeaderValue::from_static("__oailb=lb_1; Path=/"),
                                );
                                resp.headers_mut().insert(
                                    "x-codex-turn-state",
                                    HeaderValue::from_static("ts-step-1"),
                                );
                                resp.headers_mut().insert(
                                    "x-models-etag",
                                    HeaderValue::from_static("\"etag-step-1\""),
                                );
                                Ok::<_, Infallible>(resp)
                            } else {
                                let mut resp = Response::new(full_body(
                                    r#"{"error":{"code":"server_is_overloaded"}}"#,
                                ));
                                *resp.status_mut() = StatusCode::from_u16(529).unwrap();
                                resp.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("application/json"),
                                );
                                Ok::<_, Infallible>(resp)
                            }
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(TokioIo::new(stream), svc)
                        .await;
                });
            }
        });

        let token = "bridge-stateless-wire-tap-test";
        let (tap, mut tap_rx) = wire_tap::WireTap::with_channel(32);
        let bridge_addr = spawn_test_bridge_with(BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
            tap,
        ))
        .await;
        let client = reqwest::Client::builder().no_proxy().build().unwrap();

        // Pre-compress with a non-level-3 encoder so zero-copy forwarding is provable byte-for-byte.
        let step1_json = br#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]}]}"#;
        let mut custom_enc = zstd::stream::Encoder::new(Vec::new(), 17).unwrap();
        custom_enc.include_checksum(true).unwrap();
        std::io::Write::write_all(&mut custom_enc, step1_json).unwrap();
        let step1_zstd = custom_enc.finish().unwrap();

        let spec1 = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("http://{upstream_addr}/backend-api/codex/responses"),
            headers: vec![
                ("content-type".into(), "application/json".into()),
                ("content-encoding".into(), "zstd".into()),
                ("thread-id".into(), "logical-conv-A".into()),
                ("session-id".into(), "logical-conv-A".into()),
                ("cookie".into(), "__cf_bm=caller_a".into()),
                ("Cookie".into(), "__oailb=caller_b".into()),
                ("x-sub2api-codex-pool-size".into(), "1".into()),
                ("X-Sub2api-Codex-Wham-Ua".into(), "codex_cli_rs/0.179.0".into()),
                (
                    "x-sub2api-codex-obs-ctx".into(),
                    r#"{"account_id":42,"proxy_fp":"0123456789abcdef","thread_id":"logical-conv-A","turn_id":"turn-1","request_kind":"turn"}"#.into(),
                ),
            ],
            allow_private: true,
            cookie_scope: Some("account:42".into()),
            from_bridge: true,
            ..Default::default()
        };
        let r1 = client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(
                HEADER_BRIDGE_META,
                URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec1).unwrap()),
            )
            .body(step1_zstd.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r1.status(), StatusCode::OK);
        // Event 1 (`headers`) MUST already be queued before we even read the SSE body!
        let hdr_line1 = tap_rx
            .try_recv()
            .expect("headers event must be emitted before returning Response to Core");
        let hdr_ev1: Value = serde_json::from_slice(&hdr_line1[..hdr_line1.len() - 1]).unwrap();
        assert_eq!(hdr_ev1["kind"], "headers");
        assert_eq!(hdr_ev1["transport"], "http");
        assert_eq!(hdr_ev1["status"], 200);
        assert_eq!(hdr_ev1["account_id"], 42);
        assert_eq!(hdr_ev1["proxy_fp"], "0123456789abcdef");
        assert_eq!(hdr_ev1["thread_id"], "logical-conv-A");
        assert_eq!(hdr_ev1["turn_id"], "turn-1");
        assert_eq!(hdr_ev1["request_kind"], "turn");
        assert_eq!(
            hdr_ev1["set_cookies"],
            serde_json::json!(["__cf_bm=bm_1; Path=/; HttpOnly", "__oailb=lb_1; Path=/"])
        );
        assert_eq!(hdr_ev1["turn_state"], "ts-step-1");
        assert_eq!(hdr_ev1["models_etag"], "\"etag-step-1\"");

        let _ = r1.text().await.unwrap();
        let done_line1 = tap_rx.recv().await.expect("turn_done event for step 1");
        let done_ev1: Value = serde_json::from_slice(&done_line1[..done_line1.len() - 1]).unwrap();
        assert_eq!(done_ev1["kind"], "turn_done");
        assert_eq!(done_ev1["transport"], "http");
        assert_eq!(done_ev1["status"], 200);
        assert_eq!(done_ev1["account_id"], 42);
        assert_eq!(done_ev1["response_id"], "resp_b1");
        assert_eq!(done_ev1["turn_state"], "ts-step-1");
        assert_eq!(done_ev1["models_etag"], "\"etag-step-1\"");
        assert_eq!(done_ev1["completed_status"], "completed");
        assert_eq!(done_ev1["usage"]["input_tokens"], 100);
        assert_eq!(done_ev1["usage"]["cached_input_tokens"], 40);
        assert_eq!(done_ev1["usage"]["output_tokens"], 25);
        assert_eq!(done_ev1["usage"]["reasoning_output_tokens"], 8);
        assert_eq!(done_ev1["usage"]["total_tokens"], 125);
        assert_eq!(done_ev1["tools"]["total"], 1);
        assert_eq!(done_ev1["tools"]["shell_command"], 1);
        assert_eq!(done_ev1["reasoning_items"][0]["anchor_kind"], "call_id");
        assert_eq!(done_ev1["reasoning_items"][0]["anchor"], "call_abc");

        // Step 2: tool continuation WITHOUT x-codex-turn-state, WITHOUT reasoning item, WITHOUT cookie.
        // Stateless bridge MUST NOT inject cached turn_state, reasoning, session_pool IDs, or cookies!
        let step2_json = br#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]},{"type":"function_call","call_id":"call_abc","name":"exec_command","arguments":"{}"},{"id":"fco_1","type":"function_call_output","call_id":"call_abc","output":"ok"}]}"#;
        let step2_zstd =
            zstd::stream::encode_all(std::io::Cursor::new(step2_json.as_slice()), 3).unwrap();
        let spec2 = HttpRequestSpec {
            method: "POST".to_string(),
            url: format!("http://{upstream_addr}/backend-api/codex/responses"),
            headers: vec![
                ("content-type".into(), "application/json".into()),
                ("content-encoding".into(), "zstd".into()),
                ("thread-id".into(), "logical-conv-A".into()),
                ("session-id".into(), "logical-conv-A".into()),
                ("x-sub2api-secret-flag".into(), "must-strip".into()),
            ],
            allow_private: true,
            cookie_scope: Some("account:42".into()),
            from_bridge: true,
            ..Default::default()
        };
        let r2 = client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(
                HEADER_BRIDGE_META,
                URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec2).unwrap()),
            )
            .body(step2_zstd.clone())
            .send()
            .await
            .unwrap();
        assert_eq!(r2.status(), StatusCode::OK);
        let _ = r2.text().await.unwrap();

        let hdr_line2 = tap_rx.recv().await.unwrap();
        let hdr_ev2: Value = serde_json::from_slice(&hdr_line2[..hdr_line2.len() - 1]).unwrap();
        assert_eq!(hdr_ev2["kind"], "headers");
        assert_eq!(hdr_ev2["status"], 529);
        assert_eq!(hdr_ev2["account_id"], 42);
        assert_eq!(hdr_ev2["proxy_fp"], "direct");

        let done_line2 = tap_rx.recv().await.unwrap();
        let done_ev2: Value = serde_json::from_slice(&done_line2[..done_line2.len() - 1]).unwrap();
        assert_eq!(done_ev2["kind"], "turn_done");
        assert_eq!(done_ev2["status"], 529);
        assert_eq!(done_ev2["completed_status"], "failed");
        assert_eq!(done_ev2["http_error_status"], 529);
        assert_eq!(done_ev2["error_code"], "server_is_overloaded");

        let captured = seen_reqs.lock().unwrap().clone();
        assert_eq!(captured.len(), 2);
        // Call 1: zero-copy precompressed bytes, merged Cookie, untouched thread-id, zero x-sub2api-* headers!
        assert_eq!(captured[0].raw_body, step1_zstd);
        assert_eq!(captured[0].headers["thread-id"], "logical-conv-A");
        assert_eq!(
            captured[0].headers["cookie"],
            "__cf_bm=caller_a; __oailb=caller_b"
        );
        assert!(!captured[0]
            .headers
            .keys()
            .any(|k| k.as_str().starts_with("x-sub2api-")));

        // Call 2: zero-copy precompressed bytes, NO auto-replayed turn-state, NO cookie jar leak, NO reasoning splice!
        assert_eq!(captured[1].raw_body, step2_zstd);
        assert!(captured[1].headers.get("x-codex-turn-state").is_none());
        assert!(captured[1].headers.get("cookie").is_none());
        assert!(!captured[1]
            .headers
            .keys()
            .any(|k| k.as_str().starts_with("x-sub2api-")));
    }

    #[tokio::test]
    async fn bind_loopback_tcp_rejects_non_loopback_addresses() {
        let err = bind_loopback_tcp("0.0.0.0:0").await.unwrap_err();
        assert!(err.contains("non-loopback"));
        let (_, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        assert!(addr.ip().is_loopback());
    }

    #[test]
    fn redact_url_userinfo_removes_proxy_credentials() {
        for (input, want) in [
            ("", ""),
            (
                "connect failed: IO error: early eof",
                "connect failed: IO error: early eof",
            ),
            (
                "proxy socks5h://user:p@ss@proxy.test:7000 refused",
                "proxy socks5h://***@proxy.test:7000 refused",
            ),
            (
                "error sending request for url (https://chatgpt.com/backend-api/codex/responses)",
                "error sending request for url (https://chatgpt.com/backend-api/codex/responses)",
            ),
            (
                "a http://u:p@h:1/x?y=a@b and socks5://v:w@k",
                "a http://***@h:1/x?y=a@b and socks5://***@k",
            ),
        ] {
            assert_eq!(redact_url_userinfo(input), want, "{input}");
        }
    }

    #[test]
    fn error_response_ascii_escapes_non_ascii_and_never_drops_bridge_error_header() {
        let localized =
            "connect failed: tcp connect error: 由于目标计算机积极拒绝，无法连接。 (os error 10061)\r\n🚀";
        let resp = error_response(StatusCode::BAD_GATEWAY, localized);
        assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
        let hv = resp
            .headers()
            .get(HEADER_BRIDGE_ERROR)
            .expect("x-sub2api-bridge-error header must be present even on non-ASCII OS errors")
            .to_str()
            .unwrap();
        assert!(hv.starts_with("connect failed: tcp connect error: "));
        assert!(hv.contains("\\u{7531}"));
        assert!(hv.contains("\\u{1f680}"));
        assert!(hv.contains("(os error 10061)"));
        assert!(!hv.contains('\r') && !hv.contains('\n'));
    }

    /// Splits recorded client→server WebSocket bytes into frame headers:
    /// `(fin, rsv1, opcode, masked, payload_len)`.
    fn parse_client_frames(mut b: &[u8]) -> Vec<(bool, bool, u8, bool, usize)> {
        let mut out = Vec::new();
        while b.len() >= 2 {
            let (b0, b1) = (b[0], b[1]);
            let mut i = 2;
            let mut len = (b1 & 0x7f) as usize;
            if len == 126 {
                len = u16::from_be_bytes([b[2], b[3]]) as usize;
                i = 4;
            } else if len == 127 {
                len = u64::from_be_bytes(b[2..10].try_into().unwrap()) as usize;
                i = 10;
            }
            let masked = b1 & 0x80 != 0;
            if masked {
                i += 4;
            }
            if b.len() < i + len {
                break;
            }
            out.push((b0 & 0x80 != 0, b0 & 0x40 != 0, b0 & 0x0f, masked, len));
            b = &b[i + len..];
        }
        out
    }

    /// Forwards one TCP connection to `target`, recording what the bridge sends.
    async fn spawn_tap(
        target: std::net::SocketAddr,
    ) -> (std::net::SocketAddr, tokio::task::JoinHandle<Vec<u8>>) {
        use tokio::io::AsyncWriteExt;
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = l.local_addr().unwrap();
        let h = tokio::spawn(async move {
            let (client, _) = l.accept().await.unwrap();
            let server = tokio::net::TcpStream::connect(target).await.unwrap();
            let (mut cr, mut cw) = client.into_split();
            let (mut sr, mut sw) = server.into_split();
            let down = tokio::spawn(async move {
                let _ = tokio::io::copy(&mut sr, &mut cw).await;
                let _ = cw.shutdown().await;
            });
            let mut seen = Vec::new();
            let mut buf = vec![0u8; 64 * 1024];
            loop {
                match cr.read(&mut buf).await {
                    Ok(0) | Err(_) => break,
                    Ok(n) => {
                        seen.extend_from_slice(&buf[..n]);
                        if sw.write_all(&buf[..n]).await.is_err() {
                            break;
                        }
                    }
                }
            }
            let _ = sw.shutdown().await;
            down.abort();
            seen
        });
        (addr, h)
    }

    #[tokio::test]
    async fn ws_bridge_relays_with_the_official_frame_layer() {
        use futures_util::{SinkExt, StreamExt};
        use tokio_tungstenite::tungstenite::handshake::server::{
            Request as WsReq, Response as WsResp,
        };
        use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
        use tokio_tungstenite::tungstenite::protocol::CloseFrame;
        use tokio_tungstenite::tungstenite::Message;

        // Mock upstream: deflate enabled, 101 carries turn state + size limit.
        let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up.local_addr().unwrap();
        let (seen_tx, mut seen_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let upstream = tokio::spawn(async move {
            let (tcp, _) = up.accept().await.unwrap();
            #[allow(clippy::result_large_err)]
            let cb = |req: &WsReq, mut resp: WsResp| {
                assert_eq!(req.uri().path(), "/backend-api/codex/responses");
                let h = resp.headers_mut();
                h.insert("x-codex-turn-state", HeaderValue::from_static("ts-hs"));
                h.insert(
                    "x-codex-websocket-max-message-bytes",
                    HeaderValue::from_static("4000000"),
                );
                h.insert("x-models-etag", HeaderValue::from_static("etag-1"));
                h.append(
                    header::SET_COOKIE,
                    HeaderValue::from_static("__cf_bm=ws_bm_1; Path=/; HttpOnly"),
                );
                Ok(resp)
            };
            let mut ws = tokio_tungstenite::accept_hdr_async_with_config(
                tcp,
                cb,
                Some(crate::ws_upstream::websocket_config()),
            )
            .await
            .unwrap();
            let mut pongs = 0;
            let mut texts = Vec::new();
            while let Some(Ok(m)) = ws.next().await {
                match m {
                    Message::Text(t) => {
                        let t = t.to_string();
                        texts.push(t.clone());
                        let _ = seen_tx.send(t.clone());
                        if texts.len() == 1 {
                            for ev in [
                                r#"{"type":"response.created","response":{"id":"resp_1"}}"#,
                                r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-later"}}"#,
                                r#"{"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":1}}}"#,
                            ] {
                                ws.send(Message::text(ev)).await.unwrap();
                            }
                            ws.send(Message::Ping(b"hb".to_vec().into())).await.unwrap();
                        }
                        if t.contains("response.interrupt") {
                            break;
                        }
                    }
                    Message::Pong(p) => {
                        assert_eq!(&p[..], b"hb");
                        pongs += 1;
                    }
                    Message::Ping(_) => panic!("the client must never ping"),
                    Message::Close(_) => panic!("the client must never send Close"),
                    _ => {}
                }
            }
            ws.send(Message::Close(Some(CloseFrame {
                code: CloseCode::from(4000),
                reason: "bye".into(),
            })))
            .await
            .unwrap();
            // The bridge drops the socket without answering the Close.
            while let Some(Ok(m)) = ws.next().await {
                assert!(
                    !matches!(m, Message::Close(_)),
                    "close must not be answered"
                );
            }
            (texts, pongs)
        });
        let (tap_addr, tap) = spawn_tap(up_addr).await;

        let token = "test-secret-bridge-token-0123456789";
        let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(16);
        let bridge_addr = spawn_test_bridge_with(BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
            tap_sink,
        ))
        .await;
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: format!("ws://{tap_addr}/backend-api/codex/responses"),
            headers: vec![
                ("authorization".into(), "Bearer tok".into()),
                ("thread-id".into(), "th-1".into()),
                (
                    "openai-beta".into(),
                    "responses_websockets=2026-02-06".into(),
                ),
                (
                    "x-sub2api-codex-obs-ctx".into(),
                    r#"{"account_id":9,"proxy_fp":"direct","thread_id":"th-1","request_kind":"turn"}"#.into(),
                ),
                ("x-sub2api-codex-pool-size".into(), "0".into()),
                ("x-sub2api-codex-turn-pool-size".into(), "0".into()),
            ],
            allow_private: true,
            cookie_scope: Some("account:9".into()),
            from_bridge: true,
            ..HttpRequestSpec::default()
        };
        let mut req = format!("ws://{bridge_addr}/ws")
            .into_client_request()
            .unwrap();
        let h = req.headers_mut();
        h.insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        h.insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        // The core may offer compression; the loopback hop must not take it.
        h.insert(
            "sec-websocket-extensions",
            HeaderValue::from_static("permessage-deflate; client_max_window_bits"),
        );
        let (mut core, resp) = tokio_tungstenite::connect_async(req).await.unwrap();
        assert_eq!(resp.status(), StatusCode::SWITCHING_PROTOCOLS);
        assert!(resp.headers().get("sec-websocket-extensions").is_none());
        let meta: HttpResponseMeta = serde_json::from_slice(
            &URL_SAFE_NO_PAD
                .decode(resp.headers().get(HEADER_BRIDGE_RESP).unwrap().as_bytes())
                .unwrap(),
        )
        .unwrap();
        assert_eq!(meta.status, 101);
        assert!(meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-turn-state" && v == "ts-hs"));
        assert!(meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-models-etag" && v == "etag-1"));

        let create = |turn: &str, extra: &str| {
            format!(
                r#"{{"type":"response.create","model":"gpt-6","stream":true,{extra}"input":[],"client_metadata":{{"turn_id":"{turn}","x-codex-turn-state":"from-core","__sub2api_obs_ctx":"{{\"thread_id\":\"th-1\",\"turn_id\":\"{turn}\",\"request_kind\":\"turn\"}}"}}}}"#
            )
        };
        // WS 101 `headers` event was emitted immediately upon handshake.
        let ws_hdr_raw = tap_rx.try_recv().expect("ws 101 headers event");
        let ws_hdr: serde_json::Value =
            serde_json::from_slice(&ws_hdr_raw[..ws_hdr_raw.len() - 1]).unwrap();
        assert_eq!(ws_hdr["kind"], "headers");
        assert_eq!(ws_hdr["transport"], "ws");
        assert_eq!(ws_hdr["status"], 101);
        assert_eq!(ws_hdr["account_id"], 9);
        assert_eq!(ws_hdr["turn_state"], "ts-hs");
        assert_eq!(ws_hdr["models_etag"], "etag-1");
        assert_eq!(
            ws_hdr["set_cookies"],
            serde_json::json!(["__cf_bm=ws_bm_1; Path=/; HttpOnly"])
        );

        // Turn 1: the handshake turn state takes priority over `from-core`, and `__sub2api_obs_ctx` is stripped!
        core.send(Message::text(create("t1", ""))).await.unwrap();
        let first: serde_json::Value =
            serde_json::from_str(&seen_rx.recv().await.unwrap()).unwrap();
        assert_eq!(first["client_metadata"]["x-codex-turn-state"], "ts-hs");
        assert!(first["client_metadata"].get("__sub2api_obs_ctx").is_none());
        assert!(first["client_metadata"]["x-codex-ws-stream-request-start-ms"].is_string());
        let mut events = Vec::new();
        while events.len() < 3 {
            if let Message::Text(t) = core.next().await.unwrap().unwrap() {
                events.push(t.to_string());
            }
        }
        assert_eq!(
            events[2],
            r#"{"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":1}}}"#
        );
        let ws_done_raw = tap_rx.recv().await.expect("ws turn 1 turn_done event");
        let ws_done: serde_json::Value =
            serde_json::from_slice(&ws_done_raw[..ws_done_raw.len() - 1]).unwrap();
        assert_eq!(ws_done["kind"], "turn_done");
        assert_eq!(ws_done["transport"], "ws");
        assert_eq!(ws_done["account_id"], 9);
        assert_eq!(ws_done["thread_id"], "th-1");
        assert_eq!(ws_done["turn_id"], "t1");
        assert_eq!(ws_done["response_id"], "resp_1");
        assert_eq!(ws_done["completed_status"], "completed");
        assert_eq!(ws_done["usage"]["input_tokens"], 1);

        // Same turn, incremental and larger than one fragment.
        let big = format!(r#""instructions_pad":"{}","#, "a".repeat(2_500_000));
        core.send(Message::text(create(
            "t1",
            &format!(r#""previous_response_id":"resp_1",{big}"#),
        )))
        .await
        .unwrap();
        let second: serde_json::Value =
            serde_json::from_str(&seen_rx.recv().await.unwrap()).unwrap();
        assert_eq!(second["previous_response_id"], "resp_1");
        assert_eq!(second["client_metadata"]["x-codex-turn-state"], "ts-hs");

        // A response id this connection never produced is answered locally.
        core.send(Message::text(create(
            "t2",
            r#""previous_response_id":"resp_elsewhere","#,
        )))
        .await
        .unwrap();
        let reply = loop {
            if let Message::Text(t) = core.next().await.unwrap().unwrap() {
                break t.to_string();
            }
        };
        let reply: serde_json::Value = serde_json::from_str(&reply).unwrap();
        assert_eq!(reply["status"], 400);
        assert_eq!(reply["error"]["code"], "previous_response_not_found");

        // Control messages pass through byte for byte.
        let interrupt = r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#;
        core.send(Message::text(interrupt)).await.unwrap();
        assert_eq!(seen_rx.recv().await.unwrap(), interrupt);

        // The upstream close code reaches the core.
        let close = loop {
            match core.next().await {
                Some(Ok(Message::Close(f))) => break f,
                Some(Ok(_)) => continue,
                other => panic!("expected a close frame, got {other:?}"),
            }
        };
        let close = close.unwrap();
        assert_eq!(u16::from(close.code), 4000);
        assert_eq!(close.reason.as_str(), "bye");

        let (texts, pongs) = upstream.await.unwrap();
        assert_eq!(
            texts.len(),
            3,
            "the foreign previous_response_id never went upstream"
        );
        assert_eq!(pongs, 1);

        let raw = tap.await.unwrap();
        let head_end = raw.windows(4).position(|w| w == b"\r\n\r\n").unwrap() + 4;
        let head = String::from_utf8_lossy(&raw[..head_end]);
        assert!(head
            .contains("sec-websocket-extensions: permessage-deflate; client_max_window_bits\r\n"));
        let frames = parse_client_frames(&raw[head_end..]);
        assert!(frames.iter().all(|f| f.3), "client frames are masked");
        let shape: Vec<(bool, bool, u8)> = frames.iter().map(|f| (f.0, f.1, f.2)).collect();
        assert_eq!(
            shape,
            vec![
                (true, true, 0x1),   // turn 1, compressed
                (true, false, 0xA),  // automatic pong
                (false, true, 0x1),  // 1 MiB fragment, RSV1 on the first frame
                (false, false, 0x0), // continuation
                (true, false, 0x0),  // last continuation
                (true, true, 0x1),   // interrupt
            ]
        );
        assert!(frames[2].4 < 1024 * 1024, "every fragment is deflated");
    }

    #[tokio::test]
    async fn ws_relays_are_capped() {
        assert_eq!(MAX_WS_RELAYS, 1024);
        let token = "test-secret-bridge-token-0123456789";
        let mut state = BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
            wire_tap::WireTap::noop(),
        );
        state.ws_permits = Arc::new(tokio::sync::Semaphore::new(0));
        let addr = spawn_test_bridge_with(state).await;
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: "ws://127.0.0.1:9/backend-api/codex/responses".into(),
            allow_private: true,
            ..HttpRequestSpec::default()
        };
        let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
        req.headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        match tokio_tungstenite::connect_async(req).await {
            Err(tungstenite::Error::Http(resp)) => {
                assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
                let e = resp
                    .headers()
                    .get(HEADER_BRIDGE_ERROR)
                    .unwrap()
                    .to_str()
                    .unwrap();
                assert!(
                    e.starts_with("local capacity: too many concurrent websocket relays"),
                    "{e}"
                );
                assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
            }
            other => panic!("expected 503, got {:?}", other.map(|(_, r)| r.status())),
        }
    }

    #[tokio::test]
    async fn ws_local_errors_carry_the_bridge_error_header() {
        let token = "test-secret-bridge-token-0123456789";
        let addr = spawn_test_bridge(token).await;
        // Nothing listens on the upstream port: a local error, not a rejection.
        let closed = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let dead = closed.local_addr().unwrap();
        drop(closed);
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: format!("ws://{dead}/backend-api/codex/responses"),
            allow_private: true,
            ..HttpRequestSpec::default()
        };
        let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
        req.headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        match tokio_tungstenite::connect_async(req).await {
            Err(tungstenite::Error::Http(resp)) => {
                assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
                let e = resp
                    .headers()
                    .get(HEADER_BRIDGE_ERROR)
                    .unwrap()
                    .to_str()
                    .unwrap();
                assert!(e.starts_with("connect failed: "), "{e}");
                assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
            }
            other => panic!("expected 502, got {:?}", other.map(|(_, r)| r.status())),
        }
    }

    #[tokio::test]
    async fn ws_per_account_cap_rejects_locally_and_frees_on_close() {
        use futures_util::StreamExt;
        let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((tcp, _)) = up.accept().await {
                tokio::spawn(async move {
                    if let Ok(mut ws) = tokio_tungstenite::accept_async(tcp).await {
                        while let Some(Ok(_)) = ws.next().await {}
                    }
                });
            }
        });
        let token = "test-secret-bridge-token-0123456789";
        let addr = spawn_test_bridge(token).await;
        let dial = || {
            let spec = HttpRequestSpec {
                method: "GET".into(),
                url: format!("ws://{up_addr}/backend-api/codex/responses"),
                headers: vec![("x-sub2api-codex-ws-max-conns".into(), "1".into())],
                allow_private: true,
                cookie_scope: Some("account:42".into()),
                ..HttpRequestSpec::default()
            };
            let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
            req.headers_mut()
                .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
            req.headers_mut().insert(
                HEADER_BRIDGE_META,
                HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                    .unwrap(),
            );
            tokio_tungstenite::connect_async(req)
        };
        let (first, _) = dial().await.unwrap();
        match dial().await {
            Err(tungstenite::Error::Http(resp)) => {
                assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
                let e = resp
                    .headers()
                    .get(HEADER_BRIDGE_ERROR)
                    .unwrap()
                    .to_str()
                    .unwrap();
                assert!(
                    e.starts_with("local capacity: websocket connection limit for this account"),
                    "{e}"
                );
                assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
            }
            other => panic!("expected 503, got {:?}", other.map(|(_, r)| r.status())),
        }
        drop(first);
        // The slot is released when the relay ends.
        let mut ok = false;
        for _ in 0..50 {
            if dial().await.is_ok() {
                ok = true;
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(20)).await;
        }
        assert!(ok, "slot not released after the first relay closed");
    }

    #[tokio::test]
    async fn ws_rejected_handshake_emits_headers_event_before_returning_rejection() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up.local_addr().unwrap();
        tokio::spawn(async move {
            let (mut s, _) = up.accept().await.unwrap();
            let mut buf = [0u8; 2048];
            let _ = s.read(&mut buf).await;
            s.write_all(
                b"HTTP/1.1 426 Upgrade Required\r\nSet-Cookie: __cf_bm=rej_bm; Path=/\r\nContent-Length: 4\r\n\r\nnope",
            )
            .await
            .unwrap();
        });

        let token = "test-secret-bridge-token-0123456789";
        let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(8);
        let addr = spawn_test_bridge_with(BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
            tap_sink,
        ))
        .await;
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: format!("ws://{up_addr}/backend-api/codex/responses"),
            allow_private: true,
            cookie_scope: Some("account:55".into()),
            ..HttpRequestSpec::default()
        };
        let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
        req.headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        match tokio_tungstenite::connect_async(req).await {
            Err(tungstenite::Error::Http(resp)) => assert_eq!(resp.status().as_u16(), 426),
            other => panic!(
                "expected 426 rejection, got {:?}",
                other.map(|(_, r)| r.status())
            ),
        }
        let raw = tap_rx.try_recv().expect("ws rejected headers event");
        let ev: serde_json::Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
        assert_eq!(ev["kind"], "headers");
        assert_eq!(ev["transport"], "ws");
        assert_eq!(ev["status"], 426);
        assert_eq!(ev["account_id"], 55);
        assert_eq!(
            ev["set_cookies"],
            serde_json::json!(["__cf_bm=rej_bm; Path=/"])
        );
    }
}
