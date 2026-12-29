//! Loopback HTTP bridge server (`sub2api-grok-cli serve`). The IPC server itself
//! (ready line, shutdown, listeners, envelope) is `subhub-bridge-core`.

use std::sync::Arc;
use std::time::Duration;

use futures_util::StreamExt;
use http::{Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::{Frame, Incoming};
use subhub_bridge_core::{
    decode_meta, encode_resp_meta, error_response, healthz_response, read_bridge_token_from_env,
    redact_url_userinfo, serve_with_handler, verify_request_token, BoxBody, ServeListenTarget,
    ServeOptions, HEADER_BRIDGE_RESP,
};

use crate::cookies::GrokCookieStore;
use crate::http_client::{response_headers_vec, GrokHttpPool, HttpRequestSpec, HttpResponseMeta};

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_GROK_BRIDGE_TOKEN";

const SERVE_OPTIONS: ServeOptions = ServeOptions {
    version: env!("CARGO_PKG_VERSION"),
    // `clibridge` kills the helper 2s after closing its stdin.
    drain_timeout: Duration::from_secs(1),
};

pub(crate) struct BridgeState {
    pub(crate) token: String,
    pub(crate) pool: GrokHttpPool,
}

pub async fn run_serve(target: ServeListenTarget) -> Result<(), String> {
    target.ensure_supported()?;
    let state = Arc::new(BridgeState {
        token: read_bridge_token_from_env(BRIDGE_TOKEN_ENV)?,
        pool: GrokHttpPool::new(Arc::new(GrokCookieStore::new())),
    });
    serve_with_handler(target, SERVE_OPTIONS, move || {
        move |req| handle_request(state.clone(), req)
    })
    .await
}

pub(crate) async fn handle_request(
    state: Arc<BridgeState>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    if !verify_request_token(&req, &state.token) {
        return error_response(StatusCode::UNAUTHORIZED, "unauthorized bridge call");
    }

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/healthz") => healthz_response(),
        (&Method::POST, "/http") => handle_http_proxy(&state, req).await,
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

async fn handle_http_proxy(state: &BridgeState, req: Request<Incoming>) -> Response<BoxBody> {
    match proxy_http_inner(state, req).await {
        Ok(resp) => resp,
        Err((status, msg)) => upstream_error_response(status, &msg),
    }
}

/// An error chain may quote the proxy URL; its credentials must not leave here.
fn upstream_error_response(status: StatusCode, msg: &str) -> Response<BoxBody> {
    error_response(status, &redact_url_userinfo(msg))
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
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    use base64::Engine;
    use hyper::service::service_fn;
    use hyper_util::rt::{TokioExecutor, TokioIo};
    use hyper_util::server::conn::auto::Builder as ServerBuilder;
    use std::convert::Infallible;
    use subhub_bridge_core::{
        bind_loopback_tcp, full_body, serve_listener, HEADER_BRIDGE_ERROR, HEADER_BRIDGE_META,
        HEADER_BRIDGE_TOKEN,
    };
    use tokio::net::TcpListener;

    const TEST_TOKEN: &str = "grok-bridge-pool-test";

    async fn spawn_test_bridge() -> std::net::SocketAddr {
        let state = Arc::new(BridgeState {
            token: TEST_TOKEN.to_string(),
            pool: GrokHttpPool::new(Arc::new(GrokCookieStore::new())),
        });
        let (listener, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        tokio::spawn(async move {
            let (_running, shutdown) = tokio::sync::watch::channel(false);
            let handler = move |req| handle_request(state.clone(), req);
            serve_listener(listener, handler, shutdown, Duration::ZERO).await;
        });
        addr
    }

    #[cfg(not(unix))]
    #[tokio::test]
    async fn unix_target_returns_clear_platform_error_on_non_unix() {
        let err = run_serve(ServeListenTarget::Unix(PathBuf::from("grok.sock")))
            .await
            .unwrap_err();
        assert_eq!(err, "--unix is only supported on unix platforms");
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

        let bridge_addr = spawn_test_bridge().await;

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
                .header(HEADER_BRIDGE_TOKEN, TEST_TOKEN)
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
    #[tokio::test]
    async fn upstream_errors_never_carry_proxy_credentials() {
        let resp = upstream_error_response(
            StatusCode::BAD_GATEWAY,
            "connect failed: proxy socks5h://user:s3cret@10.0.0.1:1080: refused",
        );
        assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
        let want = "connect failed: proxy socks5h://***@10.0.0.1:1080: refused";
        assert_eq!(resp.headers()[HEADER_BRIDGE_ERROR], want);
        assert_eq!(resp.into_body().collect().await.unwrap().to_bytes(), want);
    }
}
