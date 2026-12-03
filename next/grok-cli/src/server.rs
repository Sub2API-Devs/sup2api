use std::convert::Infallible;
use std::io::Write;
use std::path::PathBuf;
use std::sync::Arc;

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use futures_util::StreamExt;
use http::{HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde::Serialize;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite};
use tokio::net::TcpListener;
use tokio::task::JoinSet;

use crate::cookies::GrokCookieStore;
use crate::http_client::{response_headers_vec, GrokHttpPool, HttpRequestSpec, HttpResponseMeta};

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_GROK_BRIDGE_TOKEN";
pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";
pub const DEFAULT_SERVE_BIND: &str = "127.0.0.1:0";

type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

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
    pub(crate) pool: GrokHttpPool,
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
            .serve_connection(io, svc)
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

    let cookies = Arc::new(GrokCookieStore::new());
    let state = Arc::new(BridgeState {
        token,
        pool: GrokHttpPool::new(cookies),
    });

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

fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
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

fn error_response(status: StatusCode, msg: &str) -> Response<BoxBody> {
    let clean = sanitize_bridge_error_ascii(msg);
    let mut resp = Response::new(full_body(clean.clone()));
    *resp.status_mut() = status;
    if let Ok(hv) = HeaderValue::from_str(&clean) {
        resp.headers_mut().insert(HEADER_BRIDGE_ERROR, hv);
    }
    resp
}

fn decode_meta<T: serde::de::DeserializeOwned>(req: &Request<Incoming>) -> Result<T, String> {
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

fn encode_resp_meta(meta: &HttpResponseMeta) -> Result<HeaderValue, String> {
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
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

async fn handle_http_proxy(state: &BridgeState, req: Request<Incoming>) -> Response<BoxBody> {
    match proxy_http_inner(state, req).await {
        Ok(resp) => resp,
        Err((status, msg)) => error_response(status, &msg),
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

    let meta = HttpResponseMeta {
        status: upstream_resp.status().as_u16(),
        version: format!("{:?}", upstream_resp.version()),
        headers: response_headers_vec(upstream_resp.headers()),
    };
    let meta_hv = encode_resp_meta(&meta).map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e))?;

    let stream = upstream_resp
        .bytes_stream()
        .map(|item| item.map(Frame::data).map_err(std::io::Error::other));

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}

#[cfg(test)]
mod tests {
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
            parse_serve_args(&vec_args(&["--bind", "127.0.0.1:9200"])).unwrap(),
            ServeListenTarget::Tcp("127.0.0.1:9200".to_string())
        );
        assert_eq!(
            parse_serve_args(&vec_args(&["--unix", "/tmp/grok-bridge.sock"])).unwrap(),
            ServeListenTarget::Unix(PathBuf::from("/tmp/grok-bridge.sock"))
        );
        assert!(parse_serve_args(&vec_args(&[
            "--bind",
            "127.0.0.1:0",
            "--unix",
            "/tmp/grok.sock"
        ]))
        .is_err());
        assert!(parse_serve_args(&vec_args(&["--unix"])).is_err());
        assert!(parse_serve_args(&vec_args(&["--bind"])).is_err());
        assert!(parse_serve_args(&vec_args(&["--unknown"])).is_err());
    }

    #[test]
    fn ready_banner_serializes_network_addr_and_version() {
        let tcp_raw = format_ready_banner("tcp", "127.0.0.1:54321").unwrap();
        let tcp_val: serde_json::Value = serde_json::from_str(&tcp_raw).unwrap();
        assert_eq!(tcp_val["network"], "tcp");
        assert_eq!(tcp_val["addr"], "127.0.0.1:54321");
        assert_eq!(tcp_val["version"], env!("CARGO_PKG_VERSION"));

        let unix_raw = format_ready_banner("unix", "/tmp/sub2api-grok.sock").unwrap();
        let unix_val: serde_json::Value = serde_json::from_str(&unix_raw).unwrap();
        assert_eq!(unix_val["network"], "unix");
        assert_eq!(unix_val["addr"], "/tmp/sub2api-grok.sock");
        assert_eq!(unix_val["version"], env!("CARGO_PKG_VERSION"));
    }

    #[cfg(not(unix))]
    #[tokio::test]
    async fn unix_target_returns_clear_platform_error_on_non_unix() {
        let err = run_serve(ServeListenTarget::Unix(PathBuf::from("grok.sock")))
            .await
            .unwrap_err();
        assert_eq!(err, "--unix is only supported on unix platforms");
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn prepare_unix_listener_replaces_stale_socket_and_cleans_up_on_drop() {
        use std::os::unix::fs::PermissionsExt;

        let dir = std::env::temp_dir().join(format!("sub2api-grok-uds-{}", std::process::id()));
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

        std::fs::write(&sock_path, b"stale").unwrap();
        let (listener2, guard2) = prepare_unix_listener(&sock_path).unwrap();
        drop(listener2);
        drop(guard2);
        assert!(!sock_path.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn constant_time_eq_checks_exact_match() {
        assert!(constant_time_eq(b"secret-token-1234", b"secret-token-1234"));
        assert!(!constant_time_eq(
            b"secret-token-1234",
            b"secret-token-1235"
        ));
        assert!(!constant_time_eq(b"short", b"longer"));
    }

    #[test]
    fn encodes_response_meta_roundtrip() {
        let meta = HttpResponseMeta {
            status: 200,
            version: "HTTP/2.0".to_string(),
            headers: vec![("content-type".to_string(), "application/json".to_string())],
        };
        let hv = encode_resp_meta(&meta).unwrap();
        let raw = URL_SAFE_NO_PAD.decode(hv.to_str().unwrap()).unwrap();
        let decoded: HttpResponseMeta = serde_json::from_slice(&raw).unwrap();
        assert_eq!(decoded.status, 200);
        assert_eq!(decoded.headers.len(), 1);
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

    #[tokio::test]
    async fn bridge_pools_excess_conversations_and_strips_internal_headers() {
        use std::collections::HashSet;
        use std::sync::Mutex;

        #[derive(Clone)]
        struct Seen {
            conv_id: String,
            session_id: String,
            agent_id: String,
            leaked_size: Option<String>,
            leaked_ttl: Option<String>,
        }

        let seen: Arc<Mutex<Vec<Seen>>> = Arc::new(Mutex::new(Vec::new()));
        let seen_clone = seen.clone();

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let upstream_addr = listener.local_addr().unwrap();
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
                            let hdrs = req.headers().clone();
                            let h = |name: &str| {
                                hdrs.get(name)
                                    .and_then(|v| v.to_str().ok())
                                    .unwrap_or("")
                                    .to_string()
                            };
                            seen_req.lock().unwrap().push(Seen {
                                conv_id: h("x-grok-conv-id"),
                                session_id: h("x-grok-session-id"),
                                agent_id: h("x-grok-agent-id"),
                                leaked_size: hdrs
                                    .get("x-sub2api-grok-pool-size")
                                    .and_then(|v| v.to_str().ok())
                                    .map(str::to_string),
                                leaked_ttl: hdrs
                                    .get("x-sub2api-grok-pool-ttl-min")
                                    .and_then(|v| v.to_str().ok())
                                    .map(str::to_string),
                            });
                            let _ = req.into_body().collect().await;
                            Ok::<_, Infallible>(Response::new(full_body(r#"{"id":"resp_1"}"#)))
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(TokioIo::new(stream), svc)
                        .await;
                });
            }
        });

        let state = Arc::new(BridgeState {
            token: "grok-bridge-pool-test".to_string(),
            pool: GrokHttpPool::new(Arc::new(GrokCookieStore::new())),
        });
        let (bridge_listener, bridge_addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        tokio::spawn(async move {
            let mut conns = JoinSet::new();
            while let Ok((stream, _)) = bridge_listener.accept().await {
                spawn_bridge_conn(&mut conns, stream, state.clone());
            }
        });

        let client = reqwest::Client::builder().no_proxy().build().unwrap();
        for conv in [
            "logical-conv-A",
            "logical-conv-B",
            "logical-conv-C",
            "logical-conv-A",
        ] {
            let spec = HttpRequestSpec {
                method: "POST".to_string(),
                url: format!("http://{upstream_addr}/v1/responses"),
                headers: vec![
                    ("content-type".to_string(), "application/json".to_string()),
                    ("x-grok-conv-id".to_string(), conv.to_string()),
                    (
                        "x-grok-session-id".to_string(),
                        "go-static-session".to_string(),
                    ),
                    (
                        "x-grok-agent-id".to_string(),
                        "550e8400-e29b-41d4-a716-446655440000".to_string(),
                    ),
                    ("x-sub2api-grok-pool-size".to_string(), "2".to_string()),
                    ("x-sub2api-grok-pool-ttl-min".to_string(), "240".to_string()),
                ],
                allow_private: true,
                force_http1: true,
                cookie_scope: Some("account:10".to_string()),
                ..Default::default()
            };
            let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());
            let resp = client
                .post(format!("http://{bridge_addr}/http"))
                .header(HEADER_BRIDGE_TOKEN, "grok-bridge-pool-test")
                .header(HEADER_BRIDGE_META, meta_b64)
                .body(r#"{"model":"grok-4.6","input":"hi"}"#)
                .send()
                .await
                .unwrap();
            assert_eq!(resp.status(), StatusCode::OK);
        }

        let captured = seen.lock().unwrap().clone();
        assert_eq!(captured.len(), 4);
        let mut distinct_convs = HashSet::new();
        let mut distinct_sessions = HashSet::new();
        for (i, item) in captured.iter().enumerate() {
            assert!(item.leaked_size.is_none(), "call {i} leaked pool-size");
            assert!(item.leaked_ttl.is_none(), "call {i} leaked pool-ttl");
            assert_eq!(item.agent_id, "550e8400-e29b-41d4-a716-446655440000");
            assert_ne!(item.conv_id, "logical-conv-A");
            assert_ne!(item.session_id, "go-static-session");
            distinct_convs.insert(item.conv_id.clone());
            distinct_sessions.insert(item.session_id.clone());
        }
        assert_eq!(
            distinct_convs.len(),
            2,
            "3 convs must converge into 2 slots"
        );
        assert_eq!(
            distinct_sessions.len(),
            1,
            "account shares 1 CLI session UUID"
        );
        assert_eq!(captured[3].conv_id, captured[0].conv_id);
    }
}
