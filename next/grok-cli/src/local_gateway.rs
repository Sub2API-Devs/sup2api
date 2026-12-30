use std::convert::Infallible;
use std::io::Write;
use std::sync::{Arc, OnceLock};
use std::time::Instant;

use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderName, HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde_json::{json, Value};
use tokio::net::TcpListener;
use url::Url;

use crate::auth::AuthSession;
use crate::billing::fetch_billing;
use crate::http_client::{is_grok_sampling_endpoint, HttpRequestSpec};
use crate::response_body::{read_decoded, BodyDecoder};
use crate::wire::{
    build_endpoint_url, build_grok_headers, build_responses_test_body, derive_conv_id,
    extract_text_from_responses_sse, is_cli_proxy_url, normalize_responses_body, random_uuid_v4,
    RequestIdentity,
};

type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

pub struct LocalGatewayConfig {
    pub bind: String,
    pub api_key: Option<String>,
    pub base_url: Option<String>,
    pub compress_zstd: bool,
}

fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
    Full::new(bytes.into())
        .map_err(|never| match never {})
        .boxed()
}

fn extract_sse_delta_line(line: &str) -> Option<String> {
    let data = line.trim().strip_prefix("data:")?.trim();
    if data.is_empty() || data == "[DONE]" {
        return None;
    }
    let val: Value = serde_json::from_str(data).ok()?;
    if val.get("type").and_then(Value::as_str) != Some("response.output_text.delta") {
        return None;
    }
    val.get("delta")
        .and_then(Value::as_str)
        .map(ToString::to_string)
}

fn drain_sse_delta_lines(line_buf: &mut Vec<u8>, chunk: &[u8]) -> Vec<String> {
    line_buf.extend_from_slice(chunk);
    let mut deltas = Vec::new();
    while let Some(nl) = line_buf.iter().position(|&b| b == b'\n') {
        let line_bytes: Vec<u8> = line_buf.drain(..=nl).collect();
        let line = String::from_utf8_lossy(&line_bytes);
        if let Some(delta) = extract_sse_delta_line(&line) {
            deltas.push(delta);
        }
    }
    deltas
}

pub async fn run_account_test(
    session: &Arc<AuthSession>,
    base_url_override: Option<&str>,
    model: Option<&str>,
    json_output: bool,
) -> Result<(), String> {
    let started = Instant::now();
    let snap = session.ensure_fresh_snapshot().await?;
    let base_url = snap.effective_base_url(base_url_override);
    let url = build_endpoint_url(&base_url, "/responses");
    let body =
        serde_json::to_vec(&build_responses_test_body(model, "ping")).map_err(|e| e.to_string())?;

    let resp = send_with_auto_refresh(
        session,
        "POST",
        &url,
        "text/event-stream",
        Some("application/json"),
        Bytes::from(body),
        false,
    )
    .await?;
    let status = resp.status();
    let raw_bytes = read_decoded(resp)
        .await
        .map_err(|e| format!("read test response: {e}"))?;
    let elapsed_ms = started.elapsed().as_millis() as u64;
    let raw_str = String::from_utf8_lossy(&raw_bytes);
    let text = extract_text_from_responses_sse(&raw_str);

    if json_output {
        println!(
            "{}",
            serde_json::to_string_pretty(&json!({
                "ok": status.is_success(),
                "status": status.as_u16(),
                "url": url,
                "elapsed_ms": elapsed_ms,
                "text": text,
            }))
            .unwrap()
        );
    } else if status.is_success() {
        println!("OK ({} ms): {}", elapsed_ms, text.trim());
    } else {
        eprintln!(
            "FAILED HTTP {} ({} ms): {}",
            status.as_u16(),
            elapsed_ms,
            raw_str
        );
    }

    if status.is_success() {
        Ok(())
    } else {
        Err(format!("account test failed with HTTP {}", status.as_u16()))
    }
}

pub async fn run_direct_responses(
    session: &Arc<AuthSession>,
    base_url_override: Option<&str>,
    model: Option<&str>,
    prompt: &str,
    raw_sse: bool,
    compress_zstd: bool,
) -> Result<(), String> {
    let snap = session.ensure_fresh_snapshot().await?;
    let base_url = snap.effective_base_url(base_url_override);
    let url = build_endpoint_url(&base_url, "/responses");
    let body =
        serde_json::to_vec(&build_responses_test_body(model, prompt)).map_err(|e| e.to_string())?;

    let resp = send_with_auto_refresh(
        session,
        "POST",
        &url,
        "text/event-stream",
        Some("application/json"),
        Bytes::from(body),
        compress_zstd,
    )
    .await?;
    let status = resp.status();
    if !status.is_success() {
        let err_body = read_decoded(resp).await.unwrap_or_default();
        return Err(format!(
            "HTTP {}: {}",
            status.as_u16(),
            String::from_utf8_lossy(&err_body)
        ));
    }

    let mut decoder = BodyDecoder::for_headers(resp.headers())?;
    let mut stream = resp.bytes_stream();
    let mut stdout = std::io::stdout();
    let mut buf: Vec<u8> = Vec::new();
    while let Some(chunk) = stream.next().await {
        let chunk = decoder.push(&chunk.map_err(|e| format!("read stream: {e}"))?)?;
        if raw_sse {
            stdout.write_all(&chunk).map_err(|e| e.to_string())?;
            stdout.flush().map_err(|e| e.to_string())?;
            continue;
        }
        for delta in drain_sse_delta_lines(&mut buf, &chunk) {
            print!("{delta}");
            let _ = stdout.flush();
        }
    }
    if !raw_sse {
        if !buf.is_empty() {
            let tail = String::from_utf8_lossy(&buf);
            if let Some(delta) = extract_sse_delta_line(&tail) {
                print!("{delta}");
                let _ = stdout.flush();
            }
        }
        println!();
    }
    Ok(())
}

pub async fn run_local_gateway(
    session: Arc<AuthSession>,
    cfg: LocalGatewayConfig,
) -> Result<(), String> {
    let listener = TcpListener::bind(&cfg.bind)
        .await
        .map_err(|e| format!("bind {}: {e}", cfg.bind))?;
    let addr = listener.local_addr().map_err(|e| e.to_string())?;
    eprintln!("sub2api-grok-cli gateway listening on http://{addr}");
    let cfg = Arc::new(cfg);

    loop {
        let (tcp, _) = listener.accept().await.map_err(|e| e.to_string())?;
        let _ = tcp.set_nodelay(true);
        let session = session.clone();
        let cfg = cfg.clone();
        tokio::spawn(async move {
            let io = TokioIo::new(tcp);
            let svc = service_fn(move |req| {
                let session = session.clone();
                let cfg = cfg.clone();
                async move { Ok::<_, Infallible>(handle_gateway_request(session, cfg, req).await) }
            });
            let _ = ServerBuilder::new(TokioExecutor::new())
                .serve_connection(io, svc)
                .await;
        });
    }
}

async fn handle_gateway_request(
    session: Arc<AuthSession>,
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    if let Some(ref expected) = cfg.api_key {
        let exp_bytes = expected.as_bytes();
        let bearer_ok = req
            .headers()
            .get(header::AUTHORIZATION)
            .and_then(|v| v.to_str().ok())
            .and_then(|s| {
                s.strip_prefix("Bearer ")
                    .or_else(|| s.strip_prefix("bearer "))
            })
            .is_some_and(|tok| {
                subhub_bridge_core::constant_time_eq(tok.trim().as_bytes(), exp_bytes)
            });
        let header_ok = req
            .headers()
            .get("x-api-key")
            .and_then(|v| v.to_str().ok())
            .is_some_and(|ak| {
                subhub_bridge_core::constant_time_eq(ak.trim().as_bytes(), exp_bytes)
            });
        if !bearer_ok && !header_ok {
            return Response::builder()
                .status(StatusCode::UNAUTHORIZED)
                .body(full_body("{\"error\":\"unauthorized\"}"))
                .unwrap();
        }
    }

    let method = req.method().clone();
    let path = req.uri().path().to_string();
    let query = req.uri().query().map(ToString::to_string);
    let content_type = req
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .map(ToString::to_string);
    let accept = req
        .headers()
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("application/json, text/event-stream")
        .to_string();

    if method == Method::GET && path == "/healthz" {
        return Response::new(full_body("ok"));
    }
    if method == Method::GET && path == "/v1/billing" {
        let snap = session.snapshot().await;
        let base_url = snap.effective_base_url(cfg.base_url.as_deref());
        return match fetch_billing(&session, &base_url).await {
            Ok(summary) => Response::builder()
                .status(StatusCode::OK)
                .header(header::CONTENT_TYPE, "application/json")
                .body(full_body(serde_json::to_vec(&summary).unwrap_or_default()))
                .unwrap(),
            Err(e) => Response::builder()
                .status(StatusCode::BAD_GATEWAY)
                .header(header::CONTENT_TYPE, "application/json")
                .body(full_body(json!({"error": e}).to_string()))
                .unwrap(),
        };
    }

    let body = match req.into_body().collect().await {
        Ok(c) => c.to_bytes(),
        Err(e) => {
            return Response::builder()
                .status(StatusCode::BAD_REQUEST)
                .body(full_body(format!("read body: {e}")))
                .unwrap();
        }
    };

    let snap = match session.ensure_fresh_snapshot().await {
        Ok(s) => s,
        Err(e) => {
            return Response::builder()
                .status(StatusCode::BAD_GATEWAY)
                .body(full_body(json!({"error": e}).to_string()))
                .unwrap();
        }
    };
    let base_url = snap.effective_base_url(cfg.base_url.as_deref());
    let mut target = build_endpoint_url(&base_url, &path);
    if let Some(q) = query {
        target.push('?');
        target.push_str(&q);
    }

    let up_resp = match send_with_auto_refresh(
        &session,
        method.as_str(),
        &target,
        &accept,
        content_type.as_deref(),
        body,
        cfg.compress_zstd,
    )
    .await
    {
        Ok(r) => r,
        Err(e) => {
            return Response::builder()
                .status(StatusCode::BAD_GATEWAY)
                .header(header::CONTENT_TYPE, "application/json")
                .body(full_body(json!({"error": e}).to_string()))
                .unwrap();
        }
    };

    let status = StatusCode::from_u16(up_resp.status().as_u16()).unwrap_or(StatusCode::BAD_GATEWAY);
    // The local client never asked for the encoding this CLI negotiated. An encoding we did
    // not offer is passed on as it came.
    let mut decoder = BodyDecoder::for_headers(up_resp.headers()).unwrap_or(BodyDecoder::Identity);
    let decoded = !decoder.is_identity();
    let mut builder = Response::builder().status(status);
    for (k, v) in up_resp.headers() {
        let name = k.as_str();
        if matches!(
            name,
            "content-length"
                | "transfer-encoding"
                | "connection"
                | "keep-alive"
                | "proxy-authenticate"
                | "proxy-authorization"
                | "te"
                | "trailers"
                | "upgrade"
                | "set-cookie"
        ) || (decoded && name == "content-encoding")
        {
            continue;
        }
        if let (Ok(hn), Ok(hv)) = (
            HeaderName::from_bytes(name.as_bytes()),
            HeaderValue::from_bytes(v.as_bytes()),
        ) {
            builder = builder.header(hn, hv);
        }
    }
    let stream = up_resp.bytes_stream().map(move |item| {
        let chunk = item.map_err(std::io::Error::other)?;
        if !decoded {
            return Ok(Frame::data(chunk));
        }
        let plain = decoder.push(&chunk).map_err(std::io::Error::other)?;
        Ok(Frame::data(Bytes::from(plain)))
    });
    builder
        .body(BodyExt::boxed(StreamBody::new(stream)))
        .unwrap()
}

async fn send_with_auto_refresh(
    session: &Arc<AuthSession>,
    method: &str,
    url: &str,
    accept: &str,
    content_type: Option<&str>,
    body: Bytes,
    compress_zstd: bool,
) -> Result<reqwest::Response, String> {
    let snap = session.ensure_fresh_snapshot().await?;
    let turn = Arc::new(OnceLock::new());
    let resp = execute_once(
        session,
        &snap,
        method,
        url,
        accept,
        content_type,
        body.clone(),
        compress_zstd,
        turn.clone(),
    )
    .await?;
    if resp.status() == StatusCode::UNAUTHORIZED
        && snap.is_oauth()
        && !snap.refresh_token.is_empty()
    {
        let refreshed = session.force_refresh().await?;
        return execute_once(
            session,
            &refreshed,
            method,
            url,
            accept,
            content_type,
            body,
            compress_zstd,
            turn,
        )
        .await;
    }
    Ok(resp)
}

#[allow(clippy::too_many_arguments)]
async fn execute_once(
    session: &Arc<AuthSession>,
    snap: &crate::auth::StoredAccount,
    method: &str,
    url: &str,
    accept: &str,
    content_type: Option<&str>,
    body: Bytes,
    compress_zstd: bool,
    turn: Arc<OnceLock<u64>>,
) -> Result<reqwest::Response, String> {
    let target = Url::parse(url).map_err(|e| format!("invalid URL: {e}"))?;
    let is_sampling = method.eq_ignore_ascii_case("POST") && is_grok_sampling_endpoint(&target);
    let is_responses = is_sampling && target.path().trim_end_matches('/').ends_with("/responses");
    let cli_proxy = is_cli_proxy_url(url);

    let (final_body, detected_model) = if is_responses {
        normalize_responses_body(body, cli_proxy)
    } else {
        let model = serde_json::from_slice::<Value>(&body).ok().and_then(|v| {
            v.get("model")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        });
        (body, model)
    };

    let scope = snap.account_scope();
    let conv_id = is_sampling.then(|| derive_conv_id(&scope, &final_body));
    let req_id = is_sampling.then(random_uuid_v4);

    let headers = build_grok_headers(
        url,
        &RequestIdentity {
            access_token: snap.effective_token(),
            client_version: session.effective_client_version(snap),
            client_identifier: session.effective_client_identifier(snap),
            user_agent: session.effective_user_agent(snap),
            user_id: snap.user_id_opt(),
            conv_id: conv_id.as_deref(),
            // A session is one conversation; the session pool maps both to one slot.
            session_id: conv_id.as_deref(),
            agent_id: is_sampling.then(|| session.agent_id(snap)),
            // The client pool puts in the turn the conversation has reached.
            turn_idx: is_sampling.then_some("1"),
            req_id: req_id.as_deref(),
            model_override: is_sampling.then_some(detected_model.as_deref()).flatten(),
        },
        accept,
        content_type,
    );
    let spec = HttpRequestSpec {
        method: method.to_string(),
        url: url.to_string(),
        headers,
        proxy: session.effective_proxy(snap),
        follow_redirects: false,
        allow_private: session.allow_private(),
        compress_zstd,
        force_http1: false,
        cookie_scope: Some(scope),
        turn: is_sampling.then_some(turn),
        ..Default::default()
    };
    session.pool().execute(&spec, final_body).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn streaming_sse_byte_line_buffer_preserves_split_multibyte_utf8() {
        let frame =
            "data: {\"type\":\"response.output_text.delta\",\"delta\":\"你好世界 🚀✨\"}\n\n";
        let mut line_buf = Vec::new();
        let mut out = String::new();
        for b in frame.as_bytes() {
            for delta in drain_sse_delta_lines(&mut line_buf, std::slice::from_ref(b)) {
                out.push_str(&delta);
            }
        }
        assert_eq!(out, "你好世界 🚀✨");
    }
}
