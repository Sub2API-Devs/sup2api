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
use crate::http_client::{response_headers_vec, CodexHttpPool, HttpRequestSpec, HttpResponseMeta};
use crate::{ws_relay, ws_upstream};
use tungstenite::handshake::derive_accept_key;

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_CODEX_BRIDGE_TOKEN";
pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";
pub const DEFAULT_SERVE_BIND: &str = "127.0.0.1:0";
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
}

impl BridgeState {
    pub(crate) fn new(token: String, pool: CodexHttpPool) -> Self {
        Self {
            token,
            pool,
            ws_permits: Arc::new(tokio::sync::Semaphore::new(MAX_WS_RELAYS)),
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
    let state = Arc::new(BridgeState::new(token, CodexHttpPool::new(cookies)));

    match target {
        ServeListenTarget::Tcp(bind_addr) => serve_tcp(&bind_addr, state).await,
        #[cfg(unix)]
        ServeListenTarget::Unix(path) => serve_unix(path, state).await,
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

async fn serve_tcp(bind_addr: &str, state: Arc<BridgeState>) -> Result<(), String> {
    let (listener, local_addr) = bind_loopback_tcp(bind_addr).await?;
    write_ready_banner("tcp", &local_addr.to_string())?;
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
async fn serve_unix(path: PathBuf, state: Arc<BridgeState>) -> Result<(), String> {
    let (listener, socket_guard) = prepare_unix_listener(&path)?;
    write_ready_banner("unix", &path.to_string_lossy())?;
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

pub(crate) fn decode_meta<T: serde::de::DeserializeOwned>(req: &Request<Incoming>) -> Result<T, String> {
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
        Err((status, msg)) => error_response(status, &msg),
    }
}

/// `GET /ws`: dials the upstream Responses WebSocket with the official
/// fingerprint, then upgrades the core's loopback connection (no compression on
/// this hop) and relays (`ws_relay`). The upstream 101 headers go back in
/// `X-Sub2api-Bridge-Resp`; a rejected upgrade comes back as a plain response
/// with the upstream status, headers and body.
async fn handle_ws_proxy(state: Arc<BridgeState>, mut req: Request<Incoming>) -> Response<BoxBody> {
    let spec: HttpRequestSpec = match decode_meta(&req) {
        Ok(s) => s,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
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
            "too many concurrent websocket relays",
        );
    };

    let prepared = match ws_upstream::prepare(&spec) {
        Ok(p) => p,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    // Pool the handshake identity headers once per connection (design D5).
    let mut handshake_headers = prepared.logical_headers.clone();
    if prepared.pool_cfg.pool_size > 0 || prepared.pool_cfg.turn_pool_size > 0 {
        let _ = state.pool.session_pool().rewrite_outbound_request(
            &prepared.scope,
            &prepared.pool_cfg,
            &mut handshake_headers,
            None,
        );
    }

    let outcome =
        match ws_upstream::connect(&prepared, &handshake_headers, &spec, state.pool.cookies()).await
        {
            Ok(o) => o,
            Err(e) => return error_response(StatusCode::BAD_GATEWAY, &e),
        };
    match outcome {
        ws_upstream::ConnectOutcome::Rejected { meta, body } => {
            let mut resp = Response::new(full_body(body));
            *resp.status_mut() = StatusCode::from_u16(meta.status).unwrap_or(StatusCode::BAD_GATEWAY);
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
            let meta_hv = match encode_resp_meta(&meta) {
                Ok(hv) => hv,
                Err(e) => return error_response(StatusCode::INTERNAL_SERVER_ERROR, &e),
            };
            let conn = ws_relay::ConnState::new(
                prepared.scope,
                prepared.pool_cfg,
                prepared.logical_headers,
                state.pool.session_pool().clone(),
                ws_upstream::max_message_bytes(&headers),
                ws_upstream::handshake_turn_state(&headers),
            );
            let on_upgrade = hyper::upgrade::on(&mut req);
            tokio::spawn(async move {
                let _permit = permit;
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

struct StreamObserverGuard(Option<crate::reasoning_cache::ReasoningStreamObserver>);

impl StreamObserverGuard {
    fn observe(&mut self, chunk: &[u8]) {
        if let Some(ref mut obs) = self.0 {
            obs.observe_chunk(chunk);
        }
    }
}

impl Drop for StreamObserverGuard {
    fn drop(&mut self) {
        if let Some(mut obs) = self.0.take() {
            obs.finish();
        }
    }
}

async fn proxy_http_inner(
    state: &BridgeState,
    req: Request<Incoming>,
) -> Result<Response<BoxBody>, (StatusCode, String)> {
    let spec: HttpRequestSpec = decode_meta(&req).map_err(|e| (StatusCode::BAD_REQUEST, e))?;
    let collected = req
        .into_body()
        .collect()
        .await
        .map_err(|e| (StatusCode::BAD_REQUEST, format!("read body: {e}")))?;
    let upstream_resp = state
        .pool
        .execute(&spec, collected.to_bytes())
        .await
        .map_err(|e| (StatusCode::BAD_GATEWAY, e))?;

    let mut observer = StreamObserverGuard(state.pool.maybe_stream_observer(&spec, &upstream_resp));

    let meta = HttpResponseMeta {
        status: upstream_resp.status().as_u16(),
        version: format!("{:?}", upstream_resp.version()),
        headers: response_headers_vec(upstream_resp.headers()),
    };
    let meta_hv = encode_resp_meta(&meta).map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e))?;

    let stream = upstream_resp.bytes_stream().map(move |item| match item {
        Ok(chunk) => {
            observer.observe(&chunk);
            Ok(Frame::data(chunk))
        }
        Err(err) => Err(std::io::Error::other(err)),
    });

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}

#[cfg(test)]
mod tests {
    use http::header;

    use super::*;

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
        assert_eq!(tcp_val["version"], env!("CARGO_PKG_VERSION"));

        let unix_raw = format_ready_banner("unix", "/tmp/sub2api-codex.sock").unwrap();
        let unix_val: serde_json::Value = serde_json::from_str(&unix_raw).unwrap();
        assert_eq!(unix_val["network"], "unix");
        assert_eq!(unix_val["addr"], "/tmp/sub2api-codex.sock");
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
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let state = Arc::new(BridgeState::new(
            token.to_string(),
            CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
        ));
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
                        assert_eq!(ae, "gzip, zstd");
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

        // 3. Verify /ws is removed (404 Not Found)
        let ws_resp = client
            .get(format!("http://{bridge_addr}/ws"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .send()
            .await
            .unwrap();
        assert_eq!(ws_resp.status(), StatusCode::NOT_FOUND);
    }

    #[tokio::test]
    async fn bridge_auto_replays_turn_state_for_same_turn_tool_continuations_only() {
        use std::sync::Mutex;

        let seen_turn_states: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
        let seen_clone = seen_turn_states.clone();

        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();
        tokio::spawn(async move {
            let mut call_num = 0usize;
            while let Ok((tcp, _)) = up_listener.accept().await {
                let seen_inner = seen_clone.clone();
                call_num += 1;
                let this_call = call_num;
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let seen_req = seen_inner.clone();
                        async move {
                            let ts = req
                                .headers()
                                .get("x-codex-turn-state")
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or("")
                                .to_string();
                            seen_req.lock().unwrap().push(ts);
                            let _ = req.into_body().collect().await;
                            let mut r = Response::new(full_body(
                                "data: {\"type\":\"response.completed\"}\n\n",
                            ));
                            r.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("text/event-stream"),
                            );
                            let issued = if this_call <= 2 {
                                "ts-turn-1"
                            } else {
                                "ts-turn-2"
                            };
                            r.headers_mut().insert(
                                "x-codex-turn-state",
                                HeaderValue::from_str(issued).unwrap(),
                            );
                            Ok::<_, Infallible>(r)
                        }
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

        let send_call = |scope: &str, body: &str| {
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{up_addr}/backend-api/codex/responses"),
                headers: vec![
                    ("content-type".into(), "application/json".into()),
                    (
                        "thread-id".into(),
                        "019b0000-0000-7000-8000-000000000001".into(),
                    ),
                ],
                proxy: None,
                follow_redirects: false,
                allow_private: true,
                allow_private_proxy: false,
                compress_zstd: true,
                cookie_scope: Some(scope.to_string()),
                ephemeral: false,
                from_bridge: true,
            };
            let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());
            client
                .post(format!("http://{bridge_addr}/http"))
                .header(HEADER_BRIDGE_TOKEN, token)
                .header(HEADER_BRIDGE_META, meta_b64)
                .body(body.to_string())
                .send()
        };

        // Call 1: Turn 1 Step 1 (user prompt) -> no turn_state sent; bridge records ts-turn-1.
        let r1 = send_call(
            "account:20",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"step 1"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r1.status(), StatusCode::OK);
        let _ = r1.text().await.unwrap();

        // Call 2: Turn 1 Step 2 (tool output continuation on same account) -> bridge replays ts-turn-1!
        let r2 = send_call(
            "account:20",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"step 1"}]},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r2.status(), StatusCode::OK);
        let _ = r2.text().await.unwrap();

        // Call 3: Failover to account:21 on same tool continuation -> must NOT leak account:20's ts-turn-1!
        let r3 = send_call(
            "account:21",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"step 1"}]},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r3.status(), StatusCode::OK);
        let _ = r3.text().await.unwrap();

        // Call 4: Turn 2 Step 1 (new user message on account:20) -> must NOT replay Turn 1's ts-turn-1!
        let r4 = send_call(
            "account:20",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"step 1"}]},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"},{"id":"msg_input_u2","type":"message","role":"user","content":[{"type":"input_text","text":"step 2"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r4.status(), StatusCode::OK);
        let _ = r4.text().await.unwrap();

        let recorded = seen_turn_states.lock().unwrap().clone();
        assert_eq!(recorded, vec!["", "ts-turn-1", "", ""]);
    }

    #[tokio::test]
    async fn bridge_zstd_mode_replays_turn_state_and_backfills_reasoning_signatures() {
        let seen_reqs: Arc<std::sync::Mutex<Vec<(String, serde_json::Value)>>> =
            Arc::new(std::sync::Mutex::new(Vec::new()));
        let seen_clone = seen_reqs.clone();
        let fernet_sig = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";

        let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let upstream_addr = upstream.local_addr().unwrap();
        tokio::spawn(async move {
            loop {
                let Ok((stream, _)) = upstream.accept().await else {
                    break;
                };
                let seen_inner = seen_clone.clone();
                tokio::spawn(async move {
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let seen_req = seen_inner.clone();
                        async move {
                            let ts = req
                                .headers()
                                .get("x-codex-turn-state")
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or("")
                                .to_string();
                            let ce = req
                                .headers()
                                .get("content-encoding")
                                .and_then(|v| v.to_str().ok())
                                .unwrap_or("")
                                .to_string();
                            assert_eq!(ce, "zstd");
                            let raw_bytes = req.into_body().collect().await.unwrap().to_bytes();
                            let plain =
                                zstd::stream::decode_all(std::io::Cursor::new(&raw_bytes)).unwrap();
                            let json_val: serde_json::Value =
                                serde_json::from_slice(&plain).unwrap();
                            let call_num = {
                                let mut g = seen_req.lock().unwrap();
                                g.push((ts, json_val));
                                g.len()
                            };
                            let sse = if call_num == 1 {
                                format!(
                                    "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[{{\"type\":\"summary_text\",\"text\":\"thinking\"}}],\"encrypted_content\":\"{fernet_sig}\"}}}}\n\n\
                                     data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"run\",\"arguments\":\"{{}}\"}}}}\n\n\
                                     data: [DONE]\n\n"
                                )
                            } else {
                                "data: [DONE]\n\n".to_string()
                            };
                            let mut resp = Response::new(full_body(sse));
                            resp.headers_mut().insert(
                                "content-type",
                                HeaderValue::from_static("text/event-stream"),
                            );
                            if call_num == 1 {
                                resp.headers_mut().insert(
                                    "x-codex-turn-state",
                                    HeaderValue::from_static("gAAAAABrD9TurnStateToken1"),
                                );
                            }
                            Ok::<_, Infallible>(resp)
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(TokioIo::new(stream), svc)
                        .await;
                });
            }
        });

        let token = "bridge-secret-token-zstd-sig-test";
        let bridge_addr = spawn_test_bridge(token).await;
        let client = reqwest::Client::builder().no_proxy().build().unwrap();
        let send_zstd_bridge = |scope: &str, body_json: &str| {
            let compressed =
                zstd::stream::encode_all(std::io::Cursor::new(body_json.as_bytes()), 3).unwrap();
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{upstream_addr}/backend-api/codex/responses"),
                headers: vec![
                    ("content-type".to_string(), "application/json".to_string()),
                    ("content-encoding".to_string(), "zstd".to_string()),
                    ("thread-id".to_string(), "thr-zstd-1".to_string()),
                ],
                allow_private: true,
                cookie_scope: Some(scope.to_string()),
                from_bridge: true,
                ..Default::default()
            };
            let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());
            client
                .post(format!("http://{bridge_addr}/http"))
                .header(HEADER_BRIDGE_TOKEN, token)
                .header(HEADER_BRIDGE_META, meta_b64)
                .body(compressed)
                .send()
        };

        // Step 1 (zstd pre-compressed, just like Go clitransport):
        let r1 = send_zstd_bridge(
            "account:59",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r1.status(), StatusCode::OK);
        let _ = r1.text().await.unwrap();

        // Step 2 (zstd pre-compressed stateless Chat tool continuation: NO x-codex-turn-state header AND NO reasoning item!):
        let r2 = send_zstd_bridge(
            "account:59",
            r#"{"model":"gpt-6.2-sol","stream":true,"input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]},{"type":"function_call","call_id":"call_abc","name":"run","arguments":"{}"},{"id":"fco_1","type":"function_call_output","call_id":"call_abc","output":"done"}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r2.status(), StatusCode::OK);
        let _ = r2.text().await.unwrap();

        let captured = seen_reqs.lock().unwrap().clone();
        assert_eq!(captured.len(), 2);
        assert_eq!(captured[0].0, "");
        // Step 2 MUST carry BOTH the auto-replayed `x-codex-turn-state` AND the auto-backfilled `reasoning.encrypted_content`!
        assert_eq!(captured[1].0, "gAAAAABrD9TurnStateToken1");
        assert_eq!(captured[1].1["input"].as_array().unwrap().len(), 4);
        assert_eq!(captured[1].1["input"][1]["type"], "reasoning");
        assert_eq!(captured[1].1["input"][1]["encrypted_content"], fernet_sig);
        assert_eq!(captured[1].1["input"][2]["type"], "function_call");
    }

    #[tokio::test]
    async fn bridge_pools_excess_sessions_and_isolates_turn_state_and_reasoning() {
        use serde_json::Value;
        use std::collections::HashSet;
        use std::sync::Mutex;

        #[derive(Clone)]
        struct Seen {
            turn_state: String,
            thread_id: String,
            session_id: String,
            leaked_pool_size: Option<String>,
            leaked_pool_ttl: Option<String>,
            leaked_turn_pool_size: Option<String>,
            leaked_turn_ttl: Option<String>,
            body: Value,
        }

        let seen_reqs: Arc<Mutex<Vec<Seen>>> = Arc::new(Mutex::new(Vec::new()));
        let seen_clone = seen_reqs.clone();

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let upstream_addr = listener.local_addr().unwrap();
        let fernet_a =
            "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6A";
        let fernet_b =
            "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6B";

        tokio::spawn(async move {
            loop {
                let Ok((stream, _)) = listener.accept().await else {
                    break;
                };
                let seen_req = seen_clone.clone();
                tokio::spawn(async move {
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let seen_req = seen_req.clone();
                        async move {
                            let headers = req.headers().clone();
                            let h = |name: &str| {
                                headers
                                    .get(name)
                                    .and_then(|v| v.to_str().ok())
                                    .unwrap_or("")
                                    .to_string()
                            };
                            let turn_state = h("x-codex-turn-state");
                            let thread_id = h("thread-id");
                            let session_id = h("session-id");
                            let leaked_pool_size = headers
                                .get("x-sub2api-codex-pool-size")
                                .and_then(|v| v.to_str().ok())
                                .map(str::to_string);
                            let leaked_pool_ttl = headers
                                .get("x-sub2api-codex-pool-ttl-min")
                                .and_then(|v| v.to_str().ok())
                                .map(str::to_string);
                            let leaked_turn_pool_size = headers
                                .get("x-sub2api-codex-turn-pool-size")
                                .and_then(|v| v.to_str().ok())
                                .map(str::to_string);
                            let leaked_turn_ttl = headers
                                .get("x-sub2api-codex-turn-ttl-min")
                                .and_then(|v| v.to_str().ok())
                                .map(str::to_string);
                            let ce = h("content-encoding");
                            let raw = req.into_body().collect().await.unwrap().to_bytes();
                            let plain = if ce == "zstd" {
                                zstd::stream::decode_all(std::io::Cursor::new(raw.as_ref()))
                                    .unwrap()
                            } else {
                                raw.to_vec()
                            };
                            let json_val: Value = serde_json::from_slice(&plain).unwrap();
                            let call_num = {
                                let mut g = seen_req.lock().unwrap();
                                g.push(Seen {
                                    turn_state,
                                    thread_id,
                                    session_id,
                                    leaked_pool_size,
                                    leaked_pool_ttl,
                                    leaked_turn_pool_size,
                                    leaked_turn_ttl,
                                    body: json_val,
                                });
                                g.len()
                            };
                            let (sig, ts_resp) = match call_num {
                                1 => (fernet_a, Some("turn-state-conv-A")),
                                3 => (fernet_b, Some("turn-state-conv-C")),
                                _ => ("", None),
                            };
                            let sse = if ts_resp.is_some() {
                                let call_id = if call_num == 1 { "call_a" } else { "call_c" };
                                format!(
                                    "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_{call_num}\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{sig}\"}}}}\n\n\
                                     data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_{call_num}\",\"type\":\"function_call\",\"call_id\":\"{call_id}\",\"name\":\"run\",\"arguments\":\"{{}}\"}}}}\n\n\
                                     data: [DONE]\n\n"
                                )
                            } else {
                                "data: [DONE]\n\n".to_string()
                            };
                            let mut resp = Response::new(full_body(sse));
                            resp.headers_mut().insert(
                                "content-type",
                                HeaderValue::from_static("text/event-stream"),
                            );
                            if let Some(ts_val) = ts_resp {
                                resp.headers_mut()
                                    .insert("x-codex-turn-state", HeaderValue::from_static(ts_val));
                            }
                            Ok::<_, Infallible>(resp)
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(TokioIo::new(stream), svc)
                        .await;
                });
            }
        });

        let token = "bridge-pool-isolation-test";
        let bridge_addr = spawn_test_bridge(token).await;
        let client = reqwest::Client::builder().no_proxy().build().unwrap();
        let send_conv = |logical_thread: &str, body_json: &str| {
            let compressed =
                zstd::stream::encode_all(std::io::Cursor::new(body_json.as_bytes()), 3).unwrap();
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{upstream_addr}/backend-api/codex/responses"),
                headers: vec![
                    ("content-type".to_string(), "application/json".to_string()),
                    ("content-encoding".to_string(), "zstd".to_string()),
                    ("thread-id".to_string(), logical_thread.to_string()),
                    ("session-id".to_string(), logical_thread.to_string()),
                    ("x-sub2api-codex-pool-size".to_string(), "2".to_string()),
                    (
                        "x-sub2api-codex-pool-ttl-min".to_string(),
                        "240".to_string(),
                    ),
                    (
                        "x-sub2api-codex-turn-pool-size".to_string(),
                        "5".to_string(),
                    ),
                    ("x-sub2api-codex-turn-ttl-min".to_string(), "10".to_string()),
                ],
                allow_private: true,
                cookie_scope: Some("account:10".to_string()),
                from_bridge: true,
                ..Default::default()
            };
            let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());
            client
                .post(format!("http://{bridge_addr}/http"))
                .header(HEADER_BRIDGE_TOKEN, token)
                .header(HEADER_BRIDGE_META, meta_b64)
                .body(compressed)
                .send()
        };

        // 1. Conversation A starts Turn 1 (mints slot 0).
        let r1 = send_conv(
            "logical-conv-A",
            r#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_a1","type":"message","role":"user","content":[{"type":"input_text","text":"task A"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r1.status(), StatusCode::OK);
        let _ = r1.text().await.unwrap();

        // 2. Conversation B starts Turn 1 (mints slot 1).
        let r2 = send_conv(
            "logical-conv-B",
            r#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-B","input":[{"id":"msg_b1","type":"message","role":"user","content":[{"type":"input_text","text":"task B"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r2.status(), StatusCode::OK);
        let _ = r2.text().await.unwrap();

        // 3. Conversation C starts Turn 1: pool_size=2, so it reuses LRU slot 0 (same pooled thread as A).
        let r3 = send_conv(
            "logical-conv-C",
            r#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-C","input":[{"id":"msg_c1","type":"message","role":"user","content":[{"type":"input_text","text":"task C"}]}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r3.status(), StatusCode::OK);
        let _ = r3.text().await.unwrap();

        // 4. Conversation A continues with tool output: MUST replay `turn-state-conv-A` and `fernet_a`,
        // even though Conversation C shared its outbound pooled thread ID!
        let r4 = send_conv(
            "logical-conv-A",
            r#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_a1","type":"message","role":"user","content":[{"type":"input_text","text":"task A"}]},{"type":"function_call","call_id":"call_a","name":"run","arguments":"{}"},{"id":"fco_a","type":"function_call_output","call_id":"call_a","output":"ok A"}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r4.status(), StatusCode::OK);
        let _ = r4.text().await.unwrap();

        // 5. Conversation C continues with tool output: MUST replay `turn-state-conv-C` and `fernet_b`!
        let r5 = send_conv(
            "logical-conv-C",
            r#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-C","input":[{"id":"msg_c1","type":"message","role":"user","content":[{"type":"input_text","text":"task C"}]},{"type":"function_call","call_id":"call_c","name":"run","arguments":"{}"},{"id":"fco_c","type":"function_call_output","call_id":"call_c","output":"ok C"}]}"#,
        )
        .await
        .unwrap();
        assert_eq!(r5.status(), StatusCode::OK);
        let _ = r5.text().await.unwrap();

        let captured = seen_reqs.lock().unwrap().clone();
        assert_eq!(captured.len(), 5);
        let mut distinct_threads = HashSet::new();
        for (idx, item) in captured.iter().enumerate() {
            assert!(
                item.leaked_pool_size.is_none(),
                "call {idx} leaked x-sub2api-codex-pool-size: {:?}",
                item.leaked_pool_size
            );
            assert!(
                item.leaked_pool_ttl.is_none(),
                "call {idx} leaked x-sub2api-codex-pool-ttl-min: {:?}",
                item.leaked_pool_ttl
            );
            assert!(
                item.leaked_turn_pool_size.is_none(),
                "call {idx} leaked x-sub2api-codex-turn-pool-size: {:?}",
                item.leaked_turn_pool_size
            );
            assert!(
                item.leaked_turn_ttl.is_none(),
                "call {idx} leaked x-sub2api-codex-turn-ttl-min: {:?}",
                item.leaked_turn_ttl
            );
            assert_eq!(item.thread_id, item.session_id);
            assert_eq!(item.body["prompt_cache_key"], item.thread_id);
            assert!(!item.thread_id.starts_with("logical-conv-"));
            distinct_threads.insert(item.thread_id.clone());
        }
        assert_eq!(
            distinct_threads.len(),
            2,
            "3 conversations must converge into pool_size=2 outbound thread IDs: {distinct_threads:?}"
        );
        assert_eq!(captured[3].turn_state, "turn-state-conv-A");
        assert_eq!(captured[3].body["input"][1]["encrypted_content"], fernet_a);
        assert_eq!(captured[4].turn_state, "turn-state-conv-C");
        assert_eq!(captured[4].body["input"][1]["encrypted_content"], fernet_b);
    }

    #[tokio::test]
    async fn bind_loopback_tcp_rejects_non_loopback_addresses() {
        let err = bind_loopback_tcp("0.0.0.0:0").await.unwrap_err();
        assert!(err.contains("non-loopback"));
        let (_, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        assert!(addr.ip().is_loopback());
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
}
