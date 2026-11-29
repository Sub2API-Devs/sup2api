use std::convert::Infallible;
use std::io::Write;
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
use tokio::sync::Mutex;

use crate::cookies::ChatGptCookieStore;
use crate::http_client::{response_headers_vec, CodexHttpPool, HttpRequestSpec, HttpResponseMeta};
use crate::ws_client::{connect_upstream_ws, WsConnectOutcome, WsConnectSpec};
use crate::ws_proto::{derive_ws_accept_key, split_ws, WsMessage, WsReader, WsRole, WsWriter};

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_CODEX_BRIDGE_TOKEN";
pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";

type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

pub(crate) struct BridgeState {
    pub(crate) token: String,
    pub(crate) pool: CodexHttpPool,
}

#[derive(Serialize)]
struct ReadyBanner {
    addr: String,
    version: &'static str,
}

pub async fn run_serve(bind_addr: &str) -> Result<(), String> {
    let token = std::env::var(BRIDGE_TOKEN_ENV).unwrap_or_default();
    if token.len() < 16 {
        return Err(format!(
            "{BRIDGE_TOKEN_ENV} must be set to at least 16 characters"
        ));
    }

    let listener = TcpListener::bind(bind_addr)
        .await
        .map_err(|e| format!("bind {bind_addr}: {e}"))?;
    let local_addr = listener
        .local_addr()
        .map_err(|e| format!("read local addr: {e}"))?;

    let banner = serde_json::to_string(&ReadyBanner {
        addr: local_addr.to_string(),
        version: env!("CARGO_PKG_VERSION"),
    })
    .map_err(|e| e.to_string())?;
    {
        let mut stdout = std::io::stdout().lock();
        writeln!(stdout, "{banner}").map_err(|e| format!("write ready banner: {e}"))?;
        stdout
            .flush()
            .map_err(|e| format!("flush ready banner: {e}"))?;
    }

    let cookies = Arc::new(ChatGptCookieStore::new());
    let state = Arc::new(BridgeState {
        token,
        pool: CodexHttpPool::new(cookies),
    });

    // Exit immediately when parent process closes stdin (zero orphan processes).
    let (shutdown_tx, mut shutdown_rx) = tokio::sync::watch::channel(false);
    tokio::spawn(async move {
        let mut stdin = tokio::io::stdin();
        let mut buf = [0u8; 64];
        loop {
            match stdin.read(&mut buf).await {
                Ok(0) | Err(_) => {
                    let _ = shutdown_tx.send(true);
                    break;
                }
                Ok(_) => {}
            }
        }
    });

    loop {
        tokio::select! {
            changed = shutdown_rx.changed() => {
                if changed.is_err() || *shutdown_rx.borrow() {
                    std::process::exit(0);
                }
            }
            accepted = listener.accept() => {
                let (tcp, _) = match accepted {
                    Ok(pair) => pair,
                    Err(_) => continue,
                };
                let _ = tcp.set_nodelay(true);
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
        }
    }
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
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

fn error_response(status: StatusCode, msg: &str) -> Response<BoxBody> {
    let clean: String = msg
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect();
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
        .map(|v| v.as_bytes())
        .unwrap_or_default();
    if !constant_time_eq(given, state.token.as_bytes()) {
        return error_response(StatusCode::UNAUTHORIZED, "unauthorized bridge call");
    }

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/healthz") => Response::new(full_body("ok")),
        (&Method::POST, "/http") => handle_http_proxy(state, req).await,
        (&Method::GET, "/ws") => handle_ws_proxy(state, req).await,
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

async fn handle_http_proxy(state: Arc<BridgeState>, req: Request<Incoming>) -> Response<BoxBody> {
    let spec: HttpRequestSpec = match decode_meta(&req) {
        Ok(s) => s,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    let body_bytes = match req.into_body().collect().await {
        Ok(collected) => collected.to_bytes(),
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &format!("read body: {e}")),
    };

    let upstream_resp = match state.pool.execute(&spec, body_bytes).await {
        Ok(r) => r,
        Err(e) => return error_response(StatusCode::BAD_GATEWAY, &e),
    };

    let meta = HttpResponseMeta {
        status: upstream_resp.status().as_u16(),
        headers: response_headers_vec(upstream_resp.headers()),
    };
    let meta_hv = match encode_resp_meta(&meta) {
        Ok(hv) => hv,
        Err(e) => return error_response(StatusCode::INTERNAL_SERVER_ERROR, &e),
    };

    let stream = upstream_resp.bytes_stream().map(|item| match item {
        Ok(chunk) => Ok::<Frame<Bytes>, std::io::Error>(Frame::data(chunk)),
        Err(e) => Err(std::io::Error::other(e)),
    });

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    resp
}

async fn handle_ws_proxy(state: Arc<BridgeState>, mut req: Request<Incoming>) -> Response<BoxBody> {
    let spec: WsConnectSpec = match decode_meta(&req) {
        Ok(s) => s,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    let Some(ws_key) = req
        .headers()
        .get(header::SEC_WEBSOCKET_KEY)
        .and_then(|v| v.to_str().ok())
        .map(ToString::to_string)
    else {
        return error_response(StatusCode::BAD_REQUEST, "missing Sec-WebSocket-Key");
    };

    match connect_upstream_ws(&spec, state.pool.cookies()).await {
        Ok(WsConnectOutcome::Connected {
            reader: up_reader,
            writer: up_writer,
            handshake_meta,
        }) => {
            let is_codex_responses = spec.url.contains("/backend-api/codex/responses");
            let initial_turn_state = handshake_meta
                .headers
                .iter()
                .find(|(k, _)| k.eq_ignore_ascii_case("x-codex-turn-state"))
                .map(|(_, v)| v.clone());
            let meta_hv = match encode_resp_meta(&handshake_meta) {
                Ok(hv) => hv,
                Err(e) => return error_response(StatusCode::INTERNAL_SERVER_ERROR, &e),
            };
            let accept_key = derive_ws_accept_key(&ws_key);
            let on_upgrade = hyper::upgrade::on(&mut req);

            tokio::spawn(async move {
                let Ok(upgraded) = on_upgrade.await else {
                    return;
                };
                let (local_reader, local_writer) =
                    split_ws(TokioIo::new(upgraded), &[], WsRole::Server);
                pump_websockets(
                    local_reader,
                    local_writer,
                    up_reader,
                    up_writer,
                    is_codex_responses,
                    initial_turn_state,
                )
                .await;
            });

            let mut resp = Response::new(full_body(Bytes::new()));
            *resp.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
            resp.headers_mut()
                .insert(header::UPGRADE, HeaderValue::from_static("websocket"));
            resp.headers_mut()
                .insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
            if let Ok(hv) = HeaderValue::from_str(&accept_key) {
                resp.headers_mut().insert(header::SEC_WEBSOCKET_ACCEPT, hv);
            }
            resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
            resp
        }
        Ok(WsConnectOutcome::HttpRejected { meta, body }) => {
            let mut resp = Response::new(full_body(body));
            *resp.status_mut() =
                StatusCode::from_u16(meta.status).unwrap_or(StatusCode::BAD_GATEWAY);
            if let Ok(hv) = encode_resp_meta(&meta) {
                resp.headers_mut().insert(HEADER_BRIDGE_RESP, hv);
            }
            for (k, v) in &meta.headers {
                if let (Ok(hn), Ok(hv)) = (
                    http::HeaderName::from_bytes(k.as_bytes()),
                    HeaderValue::from_str(v),
                ) {
                    resp.headers_mut().append(hn, hv);
                }
            }
            resp
        }
        Err(e) => error_response(StatusCode::BAD_GATEWAY, &e),
    }
}

#[derive(Default)]
pub(crate) struct WsTurnStateTracker {
    thread_id: String,
    turn_state: Option<String>,
}

impl WsTurnStateTracker {
    pub(crate) fn new(initial: Option<String>) -> Self {
        Self {
            thread_id: String::new(),
            turn_state: initial,
        }
    }

    pub(crate) fn state_for_thread(&mut self, thread_id: &str) -> Option<String> {
        if !thread_id.is_empty() {
            if self.thread_id.is_empty() {
                self.thread_id = thread_id.to_string();
            } else if self.thread_id != thread_id {
                self.thread_id = thread_id.to_string();
                self.turn_state = None;
            }
        }
        self.turn_state.clone()
    }

    pub(crate) fn capture_from_upstream_frame(&mut self, txt: &str) {
        if !txt.contains("response.metadata") {
            return;
        }
        let Ok(val) = serde_json::from_str::<serde_json::Value>(txt) else {
            return;
        };
        if val.get("type").and_then(|v| v.as_str()) != Some("response.metadata") {
            return;
        }
        let Some(headers) = val.get("headers").and_then(|v| v.as_object()) else {
            return;
        };
        for (k, v) in headers {
            if k.eq_ignore_ascii_case("x-codex-turn-state") {
                if let Some(s) = v.as_str().map(str::trim).filter(|s| !s.is_empty()) {
                    if self.turn_state.is_none() {
                        self.turn_state = Some(s.to_string());
                    }
                }
                break;
            }
        }
    }
}

pub(crate) async fn pump_websockets<LR, LW, UR, UW>(
    local_rx: WsReader<LR>,
    local_tx: WsWriter<LW>,
    up_rx: WsReader<UR>,
    up_tx: WsWriter<UW>,
    enrich_codex_ws: bool,
    initial_turn_state: Option<String>,
) where
    LR: AsyncRead + Unpin,
    LW: AsyncWrite + Unpin,
    UR: AsyncRead + Unpin,
    UW: AsyncWrite + Unpin,
{
    let tracker = Arc::new(std::sync::Mutex::new(WsTurnStateTracker::new(
        initial_turn_state,
    )));
    pump_ws_with_transform(
        local_rx,
        local_tx,
        up_rx,
        up_tx,
        tracker,
        move |txt, trk| {
            if enrich_codex_ws {
                enrich_ws_outbound_frame(txt, trk)
            } else {
                txt
            }
        },
        enrich_codex_ws,
    )
    .await;
}

pub(crate) async fn pump_ws_with_transform<LR, LW, UR, UW, F>(
    mut local_rx: WsReader<LR>,
    local_tx: WsWriter<LW>,
    mut up_rx: WsReader<UR>,
    up_tx: WsWriter<UW>,
    tracker: Arc<std::sync::Mutex<WsTurnStateTracker>>,
    mut transform_outbound: F,
    capture_turn_state: bool,
) where
    LR: AsyncRead + Unpin,
    LW: AsyncWrite + Unpin,
    UR: AsyncRead + Unpin,
    UW: AsyncWrite + Unpin,
    F: FnMut(String, &std::sync::Mutex<WsTurnStateTracker>) -> String,
{
    let local_tx = Arc::new(Mutex::new(local_tx));
    let up_tx = Arc::new(Mutex::new(up_tx));

    let up_tx_c2u = up_tx.clone();
    let ts_c2u = tracker.clone();
    let mut c2u = std::pin::pin!(async move {
        while let Ok(Some(msg)) = local_rx.read_message().await {
            match msg {
                WsMessage::Ping(p) => {
                    if up_tx_c2u
                        .lock()
                        .await
                        .send_message(&WsMessage::Ping(p))
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
                WsMessage::Pong(p) => {
                    let _ = up_tx_c2u
                        .lock()
                        .await
                        .send_message(&WsMessage::Pong(p))
                        .await;
                }
                WsMessage::Close(frame) => {
                    let mut guard = up_tx_c2u.lock().await;
                    let _ = guard.send_message(&WsMessage::Close(frame)).await;
                    guard.shutdown().await;
                    break;
                }
                WsMessage::Text(txt) => {
                    let rewritten = transform_outbound(txt, &ts_c2u);
                    if up_tx_c2u
                        .lock()
                        .await
                        .send_message(&WsMessage::Text(rewritten))
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
                data @ WsMessage::Binary(_) => {
                    if up_tx_c2u.lock().await.send_message(&data).await.is_err() {
                        break;
                    }
                }
            }
        }
        up_tx_c2u.lock().await.shutdown().await;
    });

    let up_tx_u2c = up_tx.clone();
    let local_tx_u2c = local_tx.clone();
    let ts_u2c = tracker.clone();
    let mut u2c = std::pin::pin!(async move {
        while let Ok(Some(msg)) = up_rx.read_message().await {
            match msg {
                WsMessage::Ping(p) => {
                    // Reply Pong immediately to upstream, matching `codex-websocket-client` passive Pong behavior.
                    if up_tx_u2c
                        .lock()
                        .await
                        .send_message(&WsMessage::Pong(p))
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
                WsMessage::Pong(p) => {
                    let _ = local_tx_u2c
                        .lock()
                        .await
                        .send_message(&WsMessage::Pong(p))
                        .await;
                }
                WsMessage::Close(frame) => {
                    let mut guard = local_tx_u2c.lock().await;
                    let _ = guard.send_message(&WsMessage::Close(frame)).await;
                    guard.shutdown().await;
                    break;
                }
                WsMessage::Text(ref txt) => {
                    if capture_turn_state {
                        if let Ok(mut guard) = ts_u2c.lock() {
                            guard.capture_from_upstream_frame(txt);
                        }
                    }
                    if local_tx_u2c.lock().await.send_message(&msg).await.is_err() {
                        break;
                    }
                }
                data @ WsMessage::Binary(_) => {
                    if local_tx_u2c.lock().await.send_message(&data).await.is_err() {
                        break;
                    }
                }
            }
        }
        local_tx_u2c.lock().await.shutdown().await;
    });

    tokio::select! {
        _ = &mut c2u => {
            let _ = tokio::time::timeout(std::time::Duration::from_secs(5), u2c).await;
            local_tx.lock().await.shutdown().await;
        }
        _ = &mut u2c => {
            let _ = tokio::time::timeout(std::time::Duration::from_secs(5), c2u).await;
            up_tx.lock().await.shutdown().await;
        }
    }
}

fn enrich_ws_outbound_frame(txt: String, tracker: &std::sync::Mutex<WsTurnStateTracker>) -> String {
    if !txt.trim_start().starts_with('{') || !txt.contains("\"client_metadata\"") {
        return txt;
    }
    let Ok(mut val) = serde_json::from_str::<serde_json::Value>(&txt) else {
        return txt;
    };
    let is_create = val
        .get("type")
        .and_then(|v| v.as_str())
        .map(|s| s == "response.create")
        .unwrap_or(false);
    if !is_create {
        return txt;
    }
    let Some(cm) = val
        .get_mut("client_metadata")
        .and_then(|v| v.as_object_mut())
    else {
        return txt;
    };
    let thread_id = cm
        .get("thread_id")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .to_string();
    let cached_ts = tracker
        .lock()
        .ok()
        .and_then(|mut g| g.state_for_thread(&thread_id));
    if !cm.contains_key("x-codex-ws-stream-request-start-ms") {
        let now_ms = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default()
            .as_millis();
        cm.insert(
            "x-codex-ws-stream-request-start-ms".to_string(),
            serde_json::Value::String(now_ms.to_string()),
        );
    }
    if let Some(ts) = cached_ts {
        if !ts.is_empty() && !cm.contains_key("x-codex-turn-state") {
            cm.insert(
                "x-codex-turn-state".to_string(),
                serde_json::Value::String(ts),
            );
        }
    }
    serde_json::to_string(&val).unwrap_or(txt)
}

#[cfg(test)]
mod tests {
    use super::*;

    async fn spawn_test_bridge(token: &str) -> std::net::SocketAddr {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let state = Arc::new(BridgeState {
            token: token.to_string(),
            pool: CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())),
        });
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
    async fn bridge_proxies_http_sse_and_ws_upgrade_and_rejection() {
        // Spawn mock upstream supporting HTTP SSE, WS 101 echo, and WS 429 rejection.
        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((tcp, _)) = up_listener.accept().await {
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(|mut req: Request<Incoming>| async move {
                        match req.uri().path() {
                            "/backend-api/codex/responses"
                                if req.headers().contains_key(header::UPGRADE) =>
                            {
                                if req.headers().get("x-reject").is_some() {
                                    let mut r =
                                        Response::new(full_body(r#"{"error":"rate_limit"}"#));
                                    *r.status_mut() = StatusCode::TOO_MANY_REQUESTS;
                                    r.headers_mut().insert(
                                        "x-codex-primary-used-percent",
                                        HeaderValue::from_static("99"),
                                    );
                                    return Ok::<_, Infallible>(r);
                                }
                                let ws_key = req
                                    .headers()
                                    .get(header::SEC_WEBSOCKET_KEY)
                                    .unwrap()
                                    .to_str()
                                    .unwrap()
                                    .to_string();
                                let accept = derive_ws_accept_key(&ws_key);
                                let on_upgrade = hyper::upgrade::on(&mut req);
                                tokio::spawn(async move {
                                    let upgraded = on_upgrade.await.unwrap();
                                    let (mut rd, mut wr) =
                                        split_ws(TokioIo::new(upgraded), &[], WsRole::Server);
                                    // Send upstream Ping first to verify passive Pong reply!
                                    wr.send_message(&WsMessage::Ping(Bytes::from_static(b"hb")))
                                        .await
                                        .unwrap();
                                    let pong = rd.read_message().await.unwrap().unwrap();
                                    assert_eq!(pong, WsMessage::Pong(Bytes::from_static(b"hb")));

                                    if let Ok(Some(WsMessage::Text(txt))) = rd.read_message().await
                                    {
                                        wr.send_message(&WsMessage::Text(format!(
                                            "len={}",
                                            txt.len()
                                        )))
                                        .await
                                        .unwrap();
                                    }
                                    let _ = wr.send_message(&WsMessage::Close(None)).await;
                                });
                                let mut r = Response::new(full_body(Bytes::new()));
                                *r.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
                                r.headers_mut()
                                    .insert(header::UPGRADE, HeaderValue::from_static("websocket"));
                                r.headers_mut().insert(
                                    header::CONNECTION,
                                    HeaderValue::from_static("Upgrade"),
                                );
                                r.headers_mut().insert(
                                    header::SEC_WEBSOCKET_ACCEPT,
                                    HeaderValue::from_str(&accept).unwrap(),
                                );
                                r.headers_mut().insert(
                                    "x-codex-primary-used-percent",
                                    HeaderValue::from_static("42"),
                                );
                                Ok(r)
                            }
                            "/backend-api/codex/responses" => {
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
                                let mut r = Response::new(full_body(
                                    "data: {\"type\":\"response.completed\"}\n\n",
                                ));
                                r.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("text/event-stream"),
                                );
                                r.headers_mut().insert(
                                    "x-codex-primary-used-percent",
                                    HeaderValue::from_static("17"),
                                );
                                Ok(r)
                            }
                            _ => Ok(error_response(StatusCode::NOT_FOUND, "not found")),
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection_with_upgrades(io, svc)
                        .await;
                });
            }
        });

        let token = "test-secret-bridge-token-0123456789";
        let bridge_addr = spawn_test_bridge(token).await;
        let client = reqwest::Client::builder().no_proxy().build().unwrap();

        // 1. Test /http SSE + zstd request compression + response metadata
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

        // 2. Test /ws 101 upgrade (with http:// scheme normalized to ws://) + >1 MiB UTF-8 continuation frames + passive Ping/Pong
        let ws_spec = WsConnectSpec {
            url: format!("http://{up_addr}/backend-api/codex/responses"),
            headers: vec![(
                "openai-beta".into(),
                "responses_websockets=2026-02-06".into(),
            )],
            proxy: None,
            allow_private: true,
            allow_private_proxy: false,
            cookie_scope: None,
            ephemeral: false,
        };
        let ws_meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&ws_spec).unwrap());
        let outcome = connect_upstream_ws(
            &WsConnectSpec {
                url: format!("ws://{bridge_addr}/ws"),
                headers: vec![
                    (HEADER_BRIDGE_TOKEN.into(), token.into()),
                    (HEADER_BRIDGE_META.into(), ws_meta_b64),
                ],
                proxy: None,
                allow_private: true,
                allow_private_proxy: false,
                cookie_scope: None,
                ephemeral: false,
            },
            &Arc::new(ChatGptCookieStore::new()),
        )
        .await
        .unwrap();
        let WsConnectOutcome::Connected {
            mut reader,
            mut writer,
            handshake_meta,
        } = outcome
        else {
            panic!("expected Connected");
        };
        let inner_meta: HttpResponseMeta = serde_json::from_slice(
            &URL_SAFE_NO_PAD
                .decode(
                    &handshake_meta
                        .headers
                        .iter()
                        .find(|(k, _)| k == HEADER_BRIDGE_RESP)
                        .unwrap()
                        .1,
                )
                .unwrap(),
        )
        .unwrap();
        assert_eq!(inner_meta.status, 101);
        assert!(inner_meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-primary-used-percent" && v == "42"));

        let large_msg = "测试".repeat(220_000); // > 1.3 MiB UTF-8
        writer
            .send_message(&WsMessage::Text(large_msg.clone()))
            .await
            .unwrap();
        let reply = reader.read_message().await.unwrap().unwrap();
        assert_eq!(reply, WsMessage::Text(format!("len={}", large_msg.len())));
        writer.writer_flush_noop().await;

        // 3. Test /ws HTTP 429 rejection passthrough with quota headers
        let rej_spec = WsConnectSpec {
            url: format!("ws://{up_addr}/backend-api/codex/responses"),
            headers: vec![("x-reject".into(), "1".into())],
            proxy: None,
            allow_private: true,
            allow_private_proxy: false,
            cookie_scope: None,
            ephemeral: false,
        };
        let rej_meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&rej_spec).unwrap());
        let rej_out = connect_upstream_ws(
            &WsConnectSpec {
                url: format!("ws://{bridge_addr}/ws"),
                headers: vec![
                    (HEADER_BRIDGE_TOKEN.into(), token.into()),
                    (HEADER_BRIDGE_META.into(), rej_meta_b64),
                ],
                proxy: None,
                allow_private: true,
                allow_private_proxy: false,
                cookie_scope: None,
                ephemeral: false,
            },
            &Arc::new(ChatGptCookieStore::new()),
        )
        .await
        .unwrap();
        let WsConnectOutcome::HttpRejected { meta, body } = rej_out else {
            panic!("expected HttpRejected");
        };
        assert_eq!(meta.status, 429);
        assert!(meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-primary-used-percent" && v == "99"));
        assert_eq!(&body[..], br#"{"error":"rate_limit"}"#);
    }

    impl<W: AsyncWrite + Unpin> WsWriter<W> {
        async fn writer_flush_noop(&mut self) {
            let _ = self.send_message(&WsMessage::Close(None)).await;
        }
    }
}
