use std::convert::Infallible;
use std::io::Write;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Instant;

use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde_json::{json, Value};
use tokio::net::TcpListener;

use crate::auth::{AuthSession, StoredAccount};
use crate::http_client::{read_decoded_body, response_headers_vec, HttpRequestSpec};
use crate::server::{pump_ws_with_transform, WsTurnStateTracker};
use crate::wham::{
    consume_reset_credit, extract_response_header_windows, fetch_quota_usage, fetch_reset_credits,
    quota_response_json,
};
use crate::wire::{
    build_codex_responses_request, build_responses_headers, build_turn_metadata_json,
    chat_completions_to_responses_body, derive_turn_identity, normalize_responses_url,
    TurnIdentity, DEFAULT_TEST_MODEL,
};
use crate::ws_client::{connect_upstream_ws, WsConnectOutcome, WsConnectSpec};
use crate::ws_proto::{derive_ws_accept_key, split_ws, WsMessage, WsRole};

type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
    Full::new(bytes.into())
        .map_err(|never| match never {})
        .boxed()
}

fn json_error(status: StatusCode, code: &str, message: &str) -> Response<BoxBody> {
    let body = json!({
        "error": {
            "type": "invalid_request_error",
            "code": code,
            "message": message,
        }
    })
    .to_string();
    let mut resp = Response::new(full_body(body));
    *resp.status_mut() = status;
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    resp
}

async fn execute_codex_http_with_refresh(
    session: &AuthSession,
    base_url: Option<&str>,
    raw_body: &[u8],
) -> Result<(reqwest::Response, StoredAccount, String), String> {
    let mut acc = session.valid_account(None).await?;
    let mut built = build_codex_responses_request(
        &acc,
        session.cli_originator(),
        session.cli_user_agent(),
        base_url,
        raw_body,
        false,
        None,
    )?;

    let make_spec = |a: &StoredAccount, url: &str, headers: &[(String, String)]| HttpRequestSpec {
        method: "POST".to_string(),
        url: url.to_string(),
        headers: headers.to_vec(),
        proxy: a.effective_proxy(session.cli_proxy()),
        allow_private: session.allow_private(),
        compress_zstd: true,
        cookie_scope: Some(a.cookie_scope()),
        ..Default::default()
    };

    let spec = make_spec(&acc, &built.url, &built.headers);
    let resp = session
        .pool()
        .execute(&spec, Bytes::from(built.body.clone()))
        .await?;

    if resp.status() == StatusCode::UNAUTHORIZED && !acc.refresh_token.is_empty() {
        acc = session.valid_account(Some("unauthorized_recovery")).await?;
        built = build_codex_responses_request(
            &acc,
            session.cli_originator(),
            session.cli_user_agent(),
            base_url,
            raw_body,
            false,
            None,
        )?;
        let retry_spec = make_spec(&acc, &built.url, &built.headers);
        let retry_resp = session
            .pool()
            .execute(&retry_spec, Bytes::from(built.body))
            .await?;
        return Ok((retry_resp, acc, built.model));
    }
    Ok((resp, acc, built.model))
}

/// Parses an upstream Codex SSE body (`text/event-stream`) into `(assistant_text, terminal_response_json)`.
pub fn parse_sse_events(sse_bytes: &[u8]) -> (String, Option<Value>) {
    let text_raw = String::from_utf8_lossy(sse_bytes);
    let mut deltas = String::new();
    let mut terminal_resp: Option<Value> = None;

    for line in text_raw.lines() {
        let trimmed = line.trim();
        let Some(data) = trimmed.strip_prefix("data:") else {
            continue;
        };
        let data = data.trim();
        if data.is_empty() || data == "[DONE]" {
            continue;
        }
        let Ok(ev) = serde_json::from_str::<Value>(data) else {
            continue;
        };
        match ev.get("type").and_then(|v| v.as_str()).unwrap_or_default() {
            "response.output_text.delta" => {
                if let Some(d) = ev.get("delta").and_then(|v| v.as_str()) {
                    deltas.push_str(d);
                }
            }
            "response.completed" | "response.incomplete" | "response.failed" => {
                if let Some(r) = ev.get("response") {
                    terminal_resp = Some(r.clone());
                }
            }
            _ => {}
        }
    }
    (deltas, terminal_resp)
}

/// Runs the official Codex CLI account test (`"ping"` on `gpt-6-luna` by default).
pub async fn run_account_test(
    session: &AuthSession,
    base_url: Option<&str>,
    model: Option<&str>,
    json_output: bool,
) -> Result<(), String> {
    let target_model = model
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(DEFAULT_TEST_MODEL);
    let seed = json!({
        "model": target_model,
        "input": [{
            "type": "message",
            "role": "user",
            "content": [{ "type": "input_text", "text": "ping" }]
        }]
    });
    let raw_seed = serde_json::to_vec(&seed).map_err(|e| e.to_string())?;

    let start = Instant::now();
    let (resp, acc, resolved_model) =
        execute_codex_http_with_refresh(session, base_url, &raw_seed).await?;
    let status = resp.status().as_u16();
    let resp_headers = response_headers_vec(resp.headers());
    let body = read_decoded_body(resp).await?;
    let latency_ms = start.elapsed().as_millis() as u64;

    let now_unix = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0);
    let header_windows = extract_response_header_windows(&resp_headers, now_unix);
    let primary_pct = resp_headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case("x-codex-primary-used-percent"))
        .map(|(_, v)| v.clone());
    let secondary_pct = resp_headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case("x-codex-secondary-used-percent"))
        .map(|(_, v)| v.clone());

    let (output_text, completed) = parse_sse_events(&body);
    let ok = (200..300).contains(&status) && completed.is_some();

    if json_output {
        let out = json!({
            "ok": ok,
            "status": status,
            "latency_ms": latency_ms,
            "model": resolved_model,
            "email": acc.email,
            "plan_type": acc.plan_type,
            "installation_id": acc.installation_id,
            "quota_windows": header_windows,
            "primary_used_percent": primary_pct,
            "secondary_used_percent": secondary_pct,
            "output_text": output_text,
        });
        println!("{}", serde_json::to_string_pretty(&out).unwrap());
    } else {
        println!(
            "status: HTTP {status} ({}) in {latency_ms} ms",
            if ok { "OK" } else { "FAILED" }
        );
        println!("model: {resolved_model}");
        if !acc.email.is_empty() {
            println!("account: {} ({})", acc.email, acc.plan_type);
        }
        println!("installation_id: {}", acc.installation_id);
        if !header_windows.is_empty() {
            for w in &header_windows {
                println!(
                    "window [{}]: {:.2}% used ({:.2}% left)",
                    w.key, w.used_percent, w.remaining_percent
                );
            }
        } else {
            if let Some(p) = primary_pct {
                println!("primary_used_percent: {p}%");
            }
            if let Some(s) = secondary_pct {
                println!("secondary_used_percent: {s}%");
            }
        }
        if !output_text.is_empty() {
            println!("assistant: {output_text}");
        } else if !ok {
            println!("response: {}", String::from_utf8_lossy(&body));
        }
    }

    if ok {
        Ok(())
    } else {
        Err(format!("account test failed with HTTP {status}"))
    }
}

/// Executes a one-shot `/responses` request directly using local credentials
/// over HTTP/2 zstd or pure-rustls WebSocket (`use_ws == true`).
pub async fn run_direct_responses(
    session: &AuthSession,
    base_url: Option<&str>,
    raw_body: &[u8],
    use_ws: bool,
    raw_sse: bool,
) -> Result<(), String> {
    if use_ws {
        let mut acc = session.valid_account(None).await?;
        let built = build_codex_responses_request(
            &acc,
            session.cli_originator(),
            session.cli_user_agent(),
            base_url,
            raw_body,
            true,
            None,
        )?;
        let ws_spec = WsConnectSpec {
            url: built.url.clone(),
            headers: built.headers.clone(),
            proxy: acc.effective_proxy(session.cli_proxy()),
            allow_private: session.allow_private(),
            cookie_scope: Some(acc.cookie_scope()),
            ..Default::default()
        };
        let outcome = match connect_upstream_ws(&ws_spec, session.pool().cookies()).await? {
            WsConnectOutcome::HttpRejected { meta, .. }
                if meta.status == 401 && !acc.refresh_token.is_empty() =>
            {
                acc = session.valid_account(Some("unauthorized_recovery")).await?;
                let retry_built = build_codex_responses_request(
                    &acc,
                    session.cli_originator(),
                    session.cli_user_agent(),
                    base_url,
                    raw_body,
                    true,
                    None,
                )?;
                let retry_spec = WsConnectSpec {
                    url: retry_built.url,
                    headers: retry_built.headers,
                    proxy: acc.effective_proxy(session.cli_proxy()),
                    allow_private: session.allow_private(),
                    cookie_scope: Some(acc.cookie_scope()),
                    ..Default::default()
                };
                connect_upstream_ws(&retry_spec, session.pool().cookies()).await?
            }
            other => other,
        };

        let (mut rd, mut wr) = match outcome {
            WsConnectOutcome::Connected { reader, writer, .. } => (reader, writer),
            WsConnectOutcome::HttpRejected { meta, body } => {
                return Err(format!(
                    "WebSocket rejected with HTTP {}: {}",
                    meta.status,
                    String::from_utf8_lossy(&body)
                ));
            }
        };

        let frame_str = String::from_utf8(built.body).map_err(|e| e.to_string())?;
        wr.send_message(&WsMessage::Text(frame_str)).await?;

        while let Some(msg) = rd.read_message().await? {
            match msg {
                WsMessage::Ping(p) => {
                    wr.send_message(&WsMessage::Pong(p)).await?;
                }
                WsMessage::Text(txt) => {
                    if raw_sse {
                        let mut stdout = std::io::stdout().lock();
                        writeln!(stdout, "{txt}").map_err(|e| e.to_string())?;
                        stdout.flush().map_err(|e| e.to_string())?;
                    } else if let Ok(ev) = serde_json::from_str::<Value>(&txt) {
                        if ev.get("type").and_then(|v| v.as_str())
                            == Some("response.output_text.delta")
                        {
                            if let Some(d) = ev.get("delta").and_then(|v| v.as_str()) {
                                let mut stdout = std::io::stdout().lock();
                                write!(stdout, "{d}").map_err(|e| e.to_string())?;
                                stdout.flush().map_err(|e| e.to_string())?;
                            }
                        }
                    }
                    if let Ok(ev) = serde_json::from_str::<Value>(&txt) {
                        let typ = ev.get("type").and_then(|v| v.as_str()).unwrap_or_default();
                        if matches!(
                            typ,
                            "response.completed"
                                | "response.incomplete"
                                | "response.failed"
                                | "error"
                        ) {
                            if !raw_sse {
                                println!();
                            }
                            let _ = wr.send_message(&WsMessage::Close(None)).await;
                            return if typ == "response.failed" || typ == "error" {
                                Err(format!("upstream error event: {txt}"))
                            } else {
                                Ok(())
                            };
                        }
                    }
                }
                WsMessage::Close(_) => break,
                _ => {}
            }
        }
        return Ok(());
    }

    let (resp, _, _) = execute_codex_http_with_refresh(session, base_url, raw_body).await?;
    if !resp.status().is_success() {
        let st = resp.status().as_u16();
        let err_body = read_decoded_body(resp).await?;
        return Err(format!(
            "upstream returned HTTP {st}: {}",
            String::from_utf8_lossy(&err_body)
        ));
    }

    if raw_sse {
        let decoded = read_decoded_body(resp).await?;
        let mut stdout = std::io::stdout().lock();
        stdout.write_all(&decoded).map_err(|e| e.to_string())?;
        stdout.flush().map_err(|e| e.to_string())?;
        return Ok(());
    }

    let is_gzip = resp
        .headers()
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.eq_ignore_ascii_case("gzip"))
        .unwrap_or(false);
    if is_gzip {
        let decoded = read_decoded_body(resp).await?;
        let (text, _) = parse_sse_events(&decoded);
        println!("{text}");
        return Ok(());
    }

    let mut line_buf = String::new();
    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|e| format!("read SSE stream: {e}"))?;
        line_buf.push_str(&String::from_utf8_lossy(&chunk));
        while let Some(nl) = line_buf.find('\n') {
            let line: String = line_buf.drain(..=nl).collect();
            if let Some(data) = line.trim().strip_prefix("data:") {
                let data = data.trim();
                if let Ok(ev) = serde_json::from_str::<Value>(data) {
                    if ev.get("type").and_then(|v| v.as_str()) == Some("response.output_text.delta")
                    {
                        if let Some(d) = ev.get("delta").and_then(|v| v.as_str()) {
                            let mut stdout = std::io::stdout().lock();
                            write!(stdout, "{d}").map_err(|e| e.to_string())?;
                            stdout.flush().map_err(|e| e.to_string())?;
                        }
                    }
                }
            }
        }
    }
    println!();
    Ok(())
}

// ------------------------------------------------------------------ Local API Forwarding Gateway

pub struct LocalGatewayConfig {
    pub session: Arc<AuthSession>,
    pub base_url: Option<String>,
    pub required_api_key: Option<String>,
}

/// Spawns the local HTTP + WebSocket API gateway on `listener` and returns its
/// bound `SocketAddr` (used by both `sub2api-codex-cli gateway` and integration tests).
pub fn spawn_local_gateway_on(
    listener: TcpListener,
    cfg: Arc<LocalGatewayConfig>,
) -> Result<SocketAddr, String> {
    let addr = listener
        .local_addr()
        .map_err(|e| format!("read gateway listen addr: {e}"))?;
    tokio::spawn(async move {
        loop {
            let Ok((tcp, _)) = listener.accept().await else {
                break;
            };
            let _ = tcp.set_nodelay(true);
            let st = cfg.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req| {
                    let st = st.clone();
                    async move { Ok::<_, Infallible>(handle_gateway_request(st, req).await) }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection_with_upgrades(io, svc)
                    .await;
            });
        }
    });
    Ok(addr)
}

pub async fn run_local_gateway(
    bind_addr: &str,
    cfg: Arc<LocalGatewayConfig>,
) -> Result<(), String> {
    let listener = TcpListener::bind(bind_addr)
        .await
        .map_err(|e| format!("bind {bind_addr}: {e}"))?;
    let addr = spawn_local_gateway_on(listener, cfg)?;
    eprintln!(
        "sub2api-codex-cli gateway listening on http://{addr} (/v1/responses HTTP+WS, /v1/chat/completions, /v1/quota, /v1/reset-credits)"
    );
    std::future::pending::<()>().await;
    Ok(())
}

fn check_gateway_auth(cfg: &LocalGatewayConfig, req: &Request<Incoming>) -> bool {
    let Some(ref expected) = cfg.required_api_key else {
        return true;
    };
    if let Some(auth) = req
        .headers()
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
    {
        if let Some(tok) = auth
            .strip_prefix("Bearer ")
            .or_else(|| auth.strip_prefix("bearer "))
        {
            if tok.trim() == expected {
                return true;
            }
        }
    }
    if let Some(ak) = req.headers().get("x-api-key").and_then(|v| v.to_str().ok()) {
        if ak.trim() == expected {
            return true;
        }
    }
    false
}

async fn handle_gateway_request(
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    if req.method() == Method::GET && req.uri().path() == "/healthz" {
        let body = json!({ "ok": true, "version": env!("CARGO_PKG_VERSION") }).to_string();
        let mut r = Response::new(full_body(body));
        r.headers_mut().insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );
        return r;
    }

    if !check_gateway_auth(&cfg, &req) {
        return json_error(
            StatusCode::UNAUTHORIZED,
            "invalid_api_key",
            "invalid gateway API key",
        );
    }

    let is_ws_upgrade = req
        .headers()
        .get(header::UPGRADE)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.eq_ignore_ascii_case("websocket"))
        .unwrap_or(false);

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/v1/responses" | "/responses") if is_ws_upgrade => {
            handle_gateway_ws_responses(cfg, req).await
        }
        (&Method::POST, "/v1/responses" | "/responses") => {
            handle_gateway_http_responses(cfg, req).await
        }
        (&Method::POST, "/v1/chat/completions" | "/chat/completions") => {
            handle_gateway_chat_completions(cfg, req).await
        }
        (&Method::GET, "/v1/quota" | "/v1/usage" | "/backend-api/wham/usage") => {
            handle_gateway_quota(cfg).await
        }
        (
            &Method::GET,
            "/v1/reset-credits" | "/backend-api/wham/rate-limit-reset-credits",
        ) => handle_gateway_reset_credits_list(cfg).await,
        (
            &Method::POST,
            "/v1/reset-credits/consume"
            | "/v1/reset-credits/use"
            | "/backend-api/wham/rate-limit-reset-credits/consume",
        ) => handle_gateway_reset_credits_consume(cfg, req).await,
        _ => json_error(
            StatusCode::NOT_FOUND,
            "not_found",
            "unsupported endpoint; use /v1/responses (HTTP POST or WebSocket), /v1/chat/completions, /v1/quota, or /v1/reset-credits",
        ),
    }
}

async fn handle_gateway_quota(cfg: Arc<LocalGatewayConfig>) -> Response<BoxBody> {
    match fetch_quota_usage(&cfg.session, cfg.base_url.as_deref()).await {
        Ok((summary, raw)) => {
            let body = serde_json::to_vec(&quota_response_json(&summary, &raw)).unwrap_or_default();
            let mut r = Response::new(full_body(body));
            r.headers_mut().insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/json"),
            );
            r
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

async fn handle_gateway_reset_credits_list(cfg: Arc<LocalGatewayConfig>) -> Response<BoxBody> {
    match fetch_reset_credits(&cfg.session, cfg.base_url.as_deref()).await {
        Ok((list, _)) => {
            let body = serde_json::to_vec(&list).unwrap_or_default();
            let mut r = Response::new(full_body(body));
            r.headers_mut().insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/json"),
            );
            r
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

async fn handle_gateway_reset_credits_consume(
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    let raw_body = match req.into_body().collect().await {
        Ok(c) => c.to_bytes(),
        Err(e) => {
            return json_error(
                StatusCode::BAD_REQUEST,
                "invalid_body",
                &format!("read request body: {e}"),
            );
        }
    };
    let (credit_id, request_id) = if raw_body.is_empty() {
        (None, None)
    } else {
        match serde_json::from_slice::<Value>(&raw_body) {
            Ok(v) => (
                v.get("credit_id")
                    .and_then(|x| x.as_str())
                    .map(ToString::to_string),
                v.get("redeem_request_id")
                    .or_else(|| v.get("request_id"))
                    .and_then(|x| x.as_str())
                    .map(ToString::to_string),
            ),
            Err(e) => {
                return json_error(
                    StatusCode::BAD_REQUEST,
                    "invalid_json",
                    &format!("invalid JSON body: {e}"),
                );
            }
        }
    };

    match consume_reset_credit(
        &cfg.session,
        cfg.base_url.as_deref(),
        credit_id.as_deref(),
        request_id.as_deref(),
    )
    .await
    {
        Ok(outcome) => {
            let status = if outcome.is_spent_or_replayed() {
                StatusCode::OK
            } else {
                StatusCode::CONFLICT
            };
            let body = serde_json::to_vec(&outcome).unwrap_or_default();
            let mut r = Response::new(full_body(body));
            *r.status_mut() = status;
            r.headers_mut().insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/json"),
            );
            r
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

/// Seeds inbound Codex HTTP/WS headers into `body.client_metadata` when not already
/// present so client-supplied IDs and conditional headers on `sub2api-codex-cli gateway`
/// undergo the exact same per-account fixed-salt hashing and header emission.
fn seed_inbound_headers_into_body(headers: &http::HeaderMap, raw_body: &[u8]) -> Vec<u8> {
    const HEADER_MAP: &[(&str, &str)] = &[
        ("session-id", "session_id"),
        ("thread-id", "thread_id"),
        ("x-codex-installation-id", "x-codex-installation-id"),
        ("x-codex-window-id", "x-codex-window-id"),
        ("x-codex-turn-metadata", "x-codex-turn-metadata"),
        ("x-codex-turn-state", "x-codex-turn-state"),
        ("x-openai-subagent", "x-openai-subagent"),
        ("x-codex-parent-thread-id", "x-codex-parent-thread-id"),
        (
            "x-openai-internal-codex-responses-lite",
            "ws_request_header_x_openai_internal_codex_responses_lite",
        ),
        ("traceparent", "ws_request_header_traceparent"),
        ("tracestate", "ws_request_header_tracestate"),
    ];
    let mut found: Vec<(&str, String)> = Vec::new();
    for &(hdr_name, cm_key) in HEADER_MAP {
        if let Some(val) = headers
            .get(hdr_name)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            found.push((cm_key, val.to_string()));
        }
    }
    if found.is_empty() {
        return raw_body.to_vec();
    }
    let Ok(Value::Object(mut obj)) = serde_json::from_slice::<Value>(raw_body) else {
        return raw_body.to_vec();
    };
    let cm_val = obj
        .entry("client_metadata".to_string())
        .or_insert_with(|| Value::Object(serde_json::Map::new()));
    if !cm_val.is_object() {
        *cm_val = Value::Object(serde_json::Map::new());
    }
    if let Some(cm) = cm_val.as_object_mut() {
        for (cm_key, val) in found {
            cm.entry(cm_key.to_string()).or_insert(Value::String(val));
        }
    }
    serde_json::to_vec(&Value::Object(obj)).unwrap_or_else(|_| raw_body.to_vec())
}

async fn handle_gateway_http_responses(
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    let inbound_headers = req.headers().clone();
    let raw_body = match req.into_body().collect().await {
        Ok(c) => c.to_bytes(),
        Err(e) => {
            return json_error(
                StatusCode::BAD_REQUEST,
                "invalid_body",
                &format!("read request body: {e}"),
            );
        }
    };
    let seeded_body = seed_inbound_headers_into_body(&inbound_headers, &raw_body);

    let client_stream = serde_json::from_slice::<Value>(&raw_body)
        .ok()
        .and_then(|v| v.get("stream").and_then(|b| b.as_bool()))
        .unwrap_or(false);

    let (up_resp, _, _) =
        match execute_codex_http_with_refresh(&cfg.session, cfg.base_url.as_deref(), &seeded_body)
            .await
        {
            Ok(t) => t,
            Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_error", &e),
        };

    let status = up_resp.status();
    let up_headers = response_headers_vec(up_resp.headers());

    if !status.is_success() {
        let err_bytes = read_decoded_body(up_resp).await.unwrap_or_default();
        let mut r = Response::new(full_body(err_bytes));
        *r.status_mut() = status;
        copy_safe_upstream_headers(&up_headers, r.headers_mut());
        return r;
    }

    if client_stream {
        let is_encoded = up_resp
            .headers()
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok())
            .map(|s| s.eq_ignore_ascii_case("gzip") || s.eq_ignore_ascii_case("zstd"))
            .unwrap_or(false);
        if is_encoded {
            let decoded = match read_decoded_body(up_resp).await {
                Ok(b) => b,
                Err(e) => return json_error(StatusCode::BAD_GATEWAY, "decode_error", &e),
            };
            let mut r = Response::new(full_body(decoded));
            copy_safe_upstream_headers(&up_headers, r.headers_mut());
            r.headers_mut().remove(header::CONTENT_ENCODING);
            return r;
        }
        let stream = up_resp.bytes_stream().map(|item| match item {
            Ok(chunk) => Ok::<Frame<Bytes>, std::io::Error>(Frame::data(chunk)),
            Err(e) => Err(std::io::Error::other(e)),
        });
        let mut r = Response::new(BodyExt::boxed(StreamBody::new(stream)));
        copy_safe_upstream_headers(&up_headers, r.headers_mut());
        return r;
    }

    // Client requested `stream: false` — aggregate SSE into the terminal `response` JSON object.
    let sse_bytes = match read_decoded_body(up_resp).await {
        Ok(b) => b,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_read_error", &e),
    };
    let (_, terminal) = parse_sse_events(&sse_bytes);
    let Some(resp_obj) = terminal else {
        return json_error(
            StatusCode::BAD_GATEWAY,
            "incomplete_stream",
            "upstream SSE stream finished without a response.completed event",
        );
    };
    let json_bytes = serde_json::to_vec(&resp_obj).unwrap_or_default();
    let mut r = Response::new(full_body(json_bytes));
    copy_safe_upstream_headers(&up_headers, r.headers_mut());
    r.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    r
}

async fn handle_gateway_chat_completions(
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    let raw_body = match req.into_body().collect().await {
        Ok(c) => c.to_bytes(),
        Err(e) => {
            return json_error(
                StatusCode::BAD_REQUEST,
                "invalid_body",
                &format!("read request body: {e}"),
            );
        }
    };
    let (resp_req_bytes, client_stream) = match chat_completions_to_responses_body(&raw_body) {
        Ok(pair) => pair,
        Err(e) => return json_error(StatusCode::BAD_REQUEST, "invalid_request", &e),
    };

    let (up_resp, _, model) = match execute_codex_http_with_refresh(
        &cfg.session,
        cfg.base_url.as_deref(),
        &resp_req_bytes,
    )
    .await
    {
        Ok(t) => t,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_error", &e),
    };

    if !up_resp.status().is_success() {
        let st = up_resp.status();
        let err_bytes = read_decoded_body(up_resp).await.unwrap_or_default();
        let mut r = Response::new(full_body(err_bytes));
        *r.status_mut() = st;
        return r;
    }

    let sse_bytes = match read_decoded_body(up_resp).await {
        Ok(b) => b,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_read_error", &e),
    };
    let (text, terminal) = parse_sse_events(&sse_bytes);
    let resp_id = terminal
        .as_ref()
        .and_then(|r| r.get("id"))
        .and_then(|v| v.as_str())
        .unwrap_or("chatcmpl-codex")
        .to_string();
    let created = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs();

    if client_stream {
        let chunk1 = json!({
            "id": resp_id,
            "object": "chat.completion.chunk",
            "created": created,
            "model": model,
            "choices": [{
                "index": 0,
                "delta": { "role": "assistant", "content": text },
                "finish_reason": Value::Null,
            }]
        });
        let chunk2 = json!({
            "id": resp_id,
            "object": "chat.completion.chunk",
            "created": created,
            "model": model,
            "choices": [{
                "index": 0,
                "delta": {},
                "finish_reason": "stop",
            }]
        });
        let sse = format!("data: {chunk1}\n\ndata: {chunk2}\n\ndata: [DONE]\n\n");
        let mut r = Response::new(full_body(sse));
        r.headers_mut().insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("text/event-stream"),
        );
        return r;
    }

    let usage = terminal.as_ref().and_then(|r| r.get("usage"));
    let prompt_tokens = usage
        .and_then(|u| u.get("input_tokens"))
        .and_then(|v| v.as_u64())
        .unwrap_or(0);
    let completion_tokens = usage
        .and_then(|u| u.get("output_tokens"))
        .and_then(|v| v.as_u64())
        .unwrap_or(0);
    let out = json!({
        "id": resp_id,
        "object": "chat.completion",
        "created": created,
        "model": model,
        "choices": [{
            "index": 0,
            "message": { "role": "assistant", "content": text },
            "finish_reason": "stop",
        }],
        "usage": {
            "prompt_tokens": prompt_tokens,
            "completion_tokens": completion_tokens,
            "total_tokens": prompt_tokens + completion_tokens,
        }
    });
    let mut r = Response::new(full_body(out.to_string()));
    r.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    r
}

async fn handle_gateway_ws_responses(
    cfg: Arc<LocalGatewayConfig>,
    mut req: Request<Incoming>,
) -> Response<BoxBody> {
    let Some(ws_key) = req
        .headers()
        .get(header::SEC_WEBSOCKET_KEY)
        .and_then(|v| v.to_str().ok())
        .map(ToString::to_string)
    else {
        return json_error(
            StatusCode::BAD_REQUEST,
            "missing_ws_key",
            "missing Sec-WebSocket-Key",
        );
    };

    let mut acc = match cfg.session.valid_account(None).await {
        Ok(a) => a,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "auth_error", &e),
    };

    let hs_seed = seed_inbound_headers_into_body(req.headers(), b"{}");
    let has_client_hs_ids = hs_seed.len() > 2;
    let conn_seed = format!(
        "ws-conn:{}",
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos()
    );
    let mut conn_ids = if has_client_hs_ids {
        derive_turn_identity(&acc.installation_id, None, &hs_seed)
    } else {
        derive_turn_identity(&acc.installation_id, Some(&conn_seed), b"{}")
    };
    let hs_orig = acc.effective_originator(cfg.session.cli_originator());
    let hs_ua = acc.effective_user_agent(cfg.session.cli_user_agent(), &hs_orig);
    conn_ids.apply_user_agent(&hs_ua);
    let hs_turn_meta = build_turn_metadata_json(&conn_ids, "", "");
    let hs_subagent = req
        .headers()
        .get("x-openai-subagent")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string);
    let hs_parent_raw = req
        .headers()
        .get("x-codex-parent-thread-id")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string);
    let ws_url = normalize_responses_url(cfg.base_url.as_deref(), true);

    let make_ws_spec = |a: &StoredAccount| {
        let mut headers = build_responses_headers(
            a,
            cfg.session.cli_originator(),
            cfg.session.cli_user_agent(),
            &conn_ids,
            &hs_turn_meta,
            "",
            "",
            true,
        );
        if let Some(ref sa) = hs_subagent {
            if HeaderValue::from_str(sa).is_ok() {
                headers.push(("x-openai-subagent".to_string(), sa.clone()));
            }
            if sa.eq_ignore_ascii_case("memory_consolidation") {
                headers.push(("x-openai-memgen-request".to_string(), "true".to_string()));
            }
        }
        if let Some(ref raw_p) = hs_parent_raw {
            let p_seed = serde_json::to_vec(&json!({
                "client_metadata": { "thread_id": raw_p }
            }))
            .unwrap_or_default();
            let salted_p = derive_turn_identity(&a.installation_id, None, &p_seed).thread_id;
            if HeaderValue::from_str(&salted_p).is_ok() {
                headers.push(("x-codex-parent-thread-id".to_string(), salted_p));
            }
        }
        for pass_hdr in ["traceparent", "tracestate"] {
            if let Some(v) = req
                .headers()
                .get(pass_hdr)
                .and_then(|hv| hv.to_str().ok())
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                if HeaderValue::from_str(v).is_ok() {
                    headers.push((pass_hdr.to_string(), v.to_string()));
                }
            }
        }
        WsConnectSpec {
            url: ws_url.clone(),
            headers,
            proxy: a.effective_proxy(cfg.session.cli_proxy()),
            allow_private: cfg.session.allow_private(),
            cookie_scope: Some(a.cookie_scope()),
            ..Default::default()
        }
    };

    let outcome = match connect_upstream_ws(&make_ws_spec(&acc), cfg.session.pool().cookies()).await
    {
        Ok(WsConnectOutcome::HttpRejected { meta, .. })
            if meta.status == 401 && !acc.refresh_token.is_empty() =>
        {
            match cfg
                .session
                .valid_account(Some("unauthorized_recovery"))
                .await
            {
                Ok(refreshed) => {
                    acc = refreshed;
                    match connect_upstream_ws(&make_ws_spec(&acc), cfg.session.pool().cookies())
                        .await
                    {
                        Ok(o) => o,
                        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "ws_connect", &e),
                    }
                }
                Err(e) => return json_error(StatusCode::BAD_GATEWAY, "auth_refresh", &e),
            }
        }
        Ok(o) => o,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "ws_connect", &e),
    };

    match outcome {
        WsConnectOutcome::Connected {
            reader: up_rx,
            writer: up_tx,
            handshake_meta,
        } => {
            let accept_key = derive_ws_accept_key(&ws_key);
            let on_upgrade = hyper::upgrade::on(&mut req);
            let cli_orig = cfg.session.cli_originator().map(ToString::to_string);
            let cli_ua = cfg.session.cli_user_agent().map(ToString::to_string);
            let base_url = cfg.base_url.clone();
            let initial_ts = handshake_meta
                .headers
                .iter()
                .find(|(k, _)| k.eq_ignore_ascii_case("x-codex-turn-state"))
                .map(|(_, v)| v.clone());
            let tracker = Arc::new(std::sync::Mutex::new(WsTurnStateTracker::new(initial_ts)));

            tokio::spawn(async move {
                let Ok(upgraded) = on_upgrade.await else {
                    return;
                };
                let (local_rx, local_tx) = split_ws(TokioIo::new(upgraded), &[], WsRole::Server);
                let mut turn_idx = 0u64;
                pump_ws_with_transform(
                    local_rx,
                    local_tx,
                    up_rx,
                    up_tx,
                    tracker,
                    move |txt, trk| {
                        turn_idx += 1;
                        rewrite_gateway_ws_client_frame(
                            &acc,
                            cli_orig.as_deref(),
                            cli_ua.as_deref(),
                            base_url.as_deref(),
                            &conn_ids,
                            turn_idx,
                            trk,
                            &txt,
                        )
                    },
                    true,
                )
                .await;
            });

            let mut resp = Response::new(full_body(Bytes::new()));
            *resp.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
            copy_safe_upstream_headers(&handshake_meta.headers, resp.headers_mut());
            resp.headers_mut()
                .insert(header::UPGRADE, HeaderValue::from_static("websocket"));
            resp.headers_mut()
                .insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
            if let Ok(hv) = HeaderValue::from_str(&accept_key) {
                resp.headers_mut().insert(header::SEC_WEBSOCKET_ACCEPT, hv);
            }
            resp.headers_mut().remove(header::SEC_WEBSOCKET_EXTENSIONS);
            resp
        }
        WsConnectOutcome::HttpRejected { meta, body } => {
            let mut r = Response::new(full_body(body));
            *r.status_mut() = StatusCode::from_u16(meta.status).unwrap_or(StatusCode::BAD_GATEWAY);
            copy_safe_upstream_headers(&meta.headers, r.headers_mut());
            r
        }
    }
}

#[allow(clippy::too_many_arguments)]
fn rewrite_gateway_ws_client_frame(
    acc: &StoredAccount,
    cli_orig: Option<&str>,
    cli_ua: Option<&str>,
    base_url: Option<&str>,
    conn_ids: &TurnIdentity,
    turn_idx: u64,
    tracker: &std::sync::Mutex<WsTurnStateTracker>,
    raw_txt: &str,
) -> String {
    let Ok(val) = serde_json::from_str::<Value>(raw_txt) else {
        return raw_txt.to_string();
    };
    let typ = val
        .get("type")
        .and_then(|v| v.as_str())
        .unwrap_or("response.create");
    if typ != "response.create" {
        // Pass through `response.interrupt` or other control events untouched.
        return raw_txt.to_string();
    }
    let frame_has_client_ids = val
        .get("prompt_cache_key")
        .and_then(|v| v.as_str())
        .is_some_and(|s| !s.trim().is_empty())
        || val
            .get("client_metadata")
            .and_then(|cm| {
                cm.get("thread_id")
                    .or_else(|| cm.get("session_id"))
                    .and_then(|v| v.as_str())
            })
            .is_some_and(|s| !s.trim().is_empty());

    let fixed_ids = if frame_has_client_ids {
        None
    } else {
        let mut ids = conn_ids.clone();
        ids.turn_id = derive_turn_identity(
            &acc.installation_id,
            None,
            format!("{turn_idx}:{raw_txt}").as_bytes(),
        )
        .turn_id;
        Some(ids)
    };

    let Ok(built) = build_codex_responses_request(
        acc,
        cli_orig,
        cli_ua,
        base_url,
        raw_txt.as_bytes(),
        true,
        fixed_ids,
    ) else {
        return raw_txt.to_string();
    };

    let Ok(mut out_val) = serde_json::from_slice::<Value>(&built.body) else {
        return String::from_utf8(built.body).unwrap_or_else(|_| raw_txt.to_string());
    };
    let has_prev_resp = out_val
        .get("previous_response_id")
        .and_then(|v| v.as_str())
        .is_some_and(|s| !s.trim().is_empty());
    if let Some(cm) = out_val
        .get_mut("client_metadata")
        .and_then(|v| v.as_object_mut())
    {
        let thr = cm
            .get("thread_id")
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .to_string();
        let turn = cm
            .get("turn_id")
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .to_string();
        if let Ok(mut guard) = tracker.lock() {
            if let Some(ts) = guard.state_for_turn(&thr, &turn, has_prev_resp) {
                cm.entry("x-codex-turn-state".to_string())
                    .or_insert(Value::String(ts));
            }
        }
    }
    serde_json::to_string(&out_val).unwrap_or_else(|_| raw_txt.to_string())
}

fn copy_safe_upstream_headers(pairs: &[(String, String)], dst: &mut http::HeaderMap) {
    for (k, v) in pairs {
        let lower = k.to_ascii_lowercase();
        if matches!(
            lower.as_str(),
            "set-cookie"
                | "transfer-encoding"
                | "content-length"
                | "connection"
                | "upgrade"
                | "sec-websocket-accept"
                | "sec-websocket-extensions"
        ) {
            continue;
        }
        if let (Ok(hn), Ok(hv)) = (
            http::HeaderName::from_bytes(k.as_bytes()),
            HeaderValue::from_str(v),
        ) {
            dst.append(hn, hv);
        }
    }
}

#[cfg(test)]
mod tests {
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    use base64::Engine;

    use super::*;
    use crate::auth::{
        load_account_from_file, login_device_code, pkce_s256_challenge, prepare_browser_pkce_login,
        save_account_to_file, LoginOptions, CODEX_CLIENT_ID,
    };
    use crate::cookies::ChatGptCookieStore;
    use crate::http_client::CodexHttpPool;
    use crate::ws_proto::{split_ws_with_deflate, WsDeflateConfig};

    fn fake_jwt(email: &str, acct: &str, plan: &str, exp: i64) -> String {
        let h = URL_SAFE_NO_PAD.encode(br#"{"alg":"none"}"#);
        let p = URL_SAFE_NO_PAD.encode(
            json!({
                "email": email,
                "exp": exp,
                "https://api.openai.com/auth": {
                    "chatgpt_account_id": acct,
                    "chatgpt_plan_type": plan,
                }
            })
            .to_string()
            .as_bytes(),
        );
        format!("{h}.{p}.sig")
    }

    #[tokio::test]
    async fn standalone_pkce_and_device_login_auto_refresh_and_local_gateway_http_ws() {
        let device_polls = Arc::new(std::sync::Mutex::new(0u32));
        let refresh_calls = Arc::new(std::sync::Mutex::new(0u32));
        let recorded_ws_frames: Arc<std::sync::Mutex<Vec<Value>>> =
            Arc::new(std::sync::Mutex::new(Vec::new()));

        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();

        let dp = device_polls.clone();
        let rc = refresh_calls.clone();
        let wf = recorded_ws_frames.clone();
        tokio::spawn(async move {
            while let Ok((tcp, _)) = up_listener.accept().await {
                let dp = dp.clone();
                let rc = rc.clone();
                let wf = wf.clone();
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(move |mut req: Request<Incoming>| {
                        let dp = dp.clone();
                        let rc = rc.clone();
                        let wf = wf.clone();
                        async move {
                            let path = req.uri().path().to_string();
                            if path == "/api/accounts/deviceauth/usercode" {
                                let body = req.into_body().collect().await.unwrap().to_bytes();
                                let v: Value = serde_json::from_slice(&body).unwrap();
                                assert_eq!(v["client_id"], CODEX_CLIENT_ID);
                                return Ok::<_, Infallible>(Response::new(full_body(
                                    r#"{"device_auth_id":"dev-cli-1","user_code":"CLI-9999","interval":1}"#,
                                )));
                            }
                            if path == "/api/accounts/deviceauth/token" {
                                let n = {
                                    let mut g = dp.lock().unwrap();
                                    *g += 1;
                                    *g
                                };
                                if n == 1 {
                                    let mut r = Response::new(full_body(
                                        r#"{"error":"authorization_pending"}"#,
                                    ));
                                    *r.status_mut() = StatusCode::FORBIDDEN;
                                    return Ok(r);
                                }
                                return Ok(Response::new(full_body(
                                    r#"{"authorization_code":"dev-code-1","code_verifier":"dev-ver-1"}"#,
                                )));
                            }
                            if path == "/oauth/token" {
                                let ct = req
                                    .headers()
                                    .get(header::CONTENT_TYPE)
                                    .unwrap()
                                    .to_str()
                                    .unwrap()
                                    .to_string();
                                let body = req.into_body().collect().await.unwrap().to_bytes();
                                if ct.starts_with("application/json") {
                                    // Refresh call!
                                    let mut g = rc.lock().unwrap();
                                    *g += 1;
                                    let v: Value = serde_json::from_slice(&body).unwrap();
                                    assert_eq!(v["grant_type"], "refresh_token");
                                    assert_eq!(v["refresh_reason"], "unauthorized_recovery");
                                    let idt = fake_jwt(
                                        "cli@example.com",
                                        "acct-cli-1",
                                        "pro",
                                        2_000_000_000,
                                    );
                                    return Ok(Response::new(full_body(
                                        json!({
                                            "access_token": "at-refreshed",
                                            "refresh_token": "rt-rotated",
                                            "id_token": idt,
                                            "expires_in": 3600,
                                        })
                                        .to_string(),
                                    )));
                                }
                                // Form-encoded authorization_code exchange!
                                let params: std::collections::HashMap<String, String> =
                                    url::form_urlencoded::parse(&body).into_owned().collect();
                                assert_eq!(params["grant_type"], "authorization_code");
                                assert_eq!(params["client_id"], CODEX_CLIENT_ID);
                                let code = &params["code"];
                                let tok = if code == "pkce-code-1" {
                                    "at-expired-once"
                                } else {
                                    "at-device-ok"
                                };
                                let idt =
                                    fake_jwt("cli@example.com", "acct-cli-1", "pro", 2_000_000_000);
                                return Ok(Response::new(full_body(
                                    json!({
                                        "access_token": tok,
                                        "refresh_token": "rt-initial",
                                        "id_token": idt,
                                        "expires_in": 3600,
                                    })
                                    .to_string(),
                                )));
                            }
                            if path == "/backend-api/codex/responses"
                                && req.headers().contains_key(header::UPGRADE)
                            {
                                // Assert upstream WS offered permessage-deflate and negotiate it!
                                let ext = req
                                    .headers()
                                    .get(header::SEC_WEBSOCKET_EXTENSIONS)
                                    .unwrap()
                                    .to_str()
                                    .unwrap()
                                    .to_string();
                                assert!(ext.contains("permessage-deflate"));
                                assert_eq!(
                                    req.headers().get("user-agent").unwrap().to_str().unwrap(),
                                    "custom-codex-ua/0.172.0"
                                );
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
                                    let (mut rd, mut wr) = split_ws_with_deflate(
                                        TokioIo::new(upgraded),
                                        &[],
                                        WsRole::Server,
                                        Some(WsDeflateConfig::default()),
                                    );
                                    let mut turn = 0;
                                    while let Ok(Some(WsMessage::Text(txt))) =
                                        rd.read_message().await
                                    {
                                        turn += 1;
                                        let v: Value = serde_json::from_str(&txt).unwrap();
                                        wf.lock().unwrap().push(v.clone());
                                        let model = v["model"].as_str().unwrap_or("gpt-6-sol");
                                        if turn == 1 {
                                            wr.send_message(&WsMessage::Text(
                                                json!({
                                                    "type": "response.metadata",
                                                    "headers": { "x-codex-turn-state": "ts-sticky-1" }
                                                })
                                                .to_string(),
                                            ))
                                            .await
                                            .unwrap();
                                        }
                                        wr.send_message(&WsMessage::Text(
                                            json!({
                                                "type": "response.output_text.delta",
                                                "delta": format!("ws-turn-{turn}")
                                            })
                                            .to_string(),
                                        ))
                                        .await
                                        .unwrap();
                                        wr.send_message(&WsMessage::Text(
                                            json!({
                                                "type": "response.completed",
                                                "response": {
                                                    "id": format!("resp_ws_{turn}"),
                                                    "object": "response",
                                                    "status": "completed",
                                                    "model": model,
                                                    "output": [{
                                                        "type": "message",
                                                        "role": "assistant",
                                                        "content": [{ "type": "output_text", "text": format!("ws-turn-{turn}") }]
                                                    }],
                                                    "usage": { "input_tokens": 10, "output_tokens": 4, "total_tokens": 14 }
                                                }
                                            })
                                            .to_string(),
                                        ))
                                        .await
                                        .unwrap();
                                    }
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
                                    header::SEC_WEBSOCKET_EXTENSIONS,
                                    HeaderValue::from_static("permessage-deflate"),
                                );
                                return Ok(r);
                            }
                            if path == "/backend-api/codex/responses" {
                                let auth = req
                                    .headers()
                                    .get(header::AUTHORIZATION)
                                    .unwrap()
                                    .to_str()
                                    .unwrap()
                                    .to_string();
                                if auth == "Bearer at-expired-once" {
                                    let mut r =
                                        Response::new(full_body(r#"{"error":"token_expired"}"#));
                                    *r.status_mut() = StatusCode::UNAUTHORIZED;
                                    return Ok(r);
                                }
                                assert_eq!(auth, "Bearer at-refreshed");
                                assert_eq!(
                                    req.headers().get("user-agent").unwrap().to_str().unwrap(),
                                    "custom-codex-ua/0.172.0"
                                );
                                assert_eq!(
                                    req.headers()
                                        .get(header::CONTENT_ENCODING)
                                        .unwrap()
                                        .to_str()
                                        .unwrap(),
                                    "zstd"
                                );
                                let body = req.into_body().collect().await.unwrap().to_bytes();
                                assert_eq!(&body[..4], &[0x28, 0xB5, 0x2F, 0xFD]);

                                let sse = concat!(
                                    "data: {\"type\":\"response.output_text.delta\",\"delta\":\"gateway-ok\"}\n\n",
                                    "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-6-sol\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"gateway-ok\"}]}],\"usage\":{\"input_tokens\":12,\"output_tokens\":5,\"total_tokens\":17}}}\n\n"
                                );
                                let mut r = Response::new(full_body(sse));
                                r.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("text/event-stream"),
                                );
                                return Ok(r);
                            }
                            let mut r = Response::new(full_body("not found"));
                            *r.status_mut() = StatusCode::NOT_FOUND;
                            Ok(r)
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection_with_upgrades(io, svc)
                        .await;
                });
            }
        });

        let pool = Arc::new(CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())));
        let issuer = format!("http://{up_addr}");

        // 1. Test Device Code Login
        let dev_opts = LoginOptions {
            issuer: issuer.clone(),
            allow_private: true,
            ..Default::default()
        };
        let dev_acc = login_device_code(&pool, None, &dev_opts, |_, code| {
            assert_eq!(code, "CLI-9999");
        })
        .await
        .unwrap();
        assert_eq!(dev_acc.access_token, "at-device-ok");
        assert_eq!(dev_acc.email, "cli@example.com");
        assert_eq!(dev_acc.chatgpt_account_id, "acct-cli-1");

        // 2. Test Browser PKCE Login + saving `auth.json` with custom `installation_id` and `user_agent`
        let pkce_opts = LoginOptions {
            issuer: issuer.clone(),
            user_agent: Some("custom-codex-ua/0.172.0".to_string()),
            installation_id: Some("123e4567-e89b-42d3-a456-426614174000".to_string()),
            port: Some(0),
            no_browser: true,
            allow_private: true,
            ..Default::default()
        };
        let prepared = prepare_browser_pkce_login(&pkce_opts).await.unwrap();
        let auth_u = url::Url::parse(&prepared.authorize_url).unwrap();
        let q: std::collections::HashMap<String, String> =
            auth_u.query_pairs().into_owned().collect();
        assert_eq!(q["code_challenge_method"], "S256");
        assert_eq!(q["code_challenge"], pkce_s256_challenge(&prepared.verifier));
        let state_param = q["state"].clone();
        let cb_addr = prepared.callback_addr;

        tokio::spawn(async move {
            let cli = reqwest::Client::builder().no_proxy().build().unwrap();
            let cb_resp = cli
                .get(format!(
                    "http://{cb_addr}/auth/callback?code=pkce-code-1&state={state_param}"
                ))
                .send()
                .await
                .unwrap();
            assert_eq!(cb_resp.status(), StatusCode::OK);
        });

        let mut pkce_acc = prepared
            .wait_and_exchange(&pool, None, &pkce_opts)
            .await
            .unwrap();
        let tmp_dir = std::env::temp_dir().join(format!("sub2api-cli-test-{}", std::process::id()));
        let auth_file = tmp_dir.join("auth.json");
        save_account_to_file(&auth_file, &mut pkce_acc).unwrap();

        let reloaded = load_account_from_file(&auth_file).unwrap();
        assert_eq!(
            reloaded.installation_id,
            "123e4567-e89b-42d3-a456-426614174000"
        );
        assert_eq!(reloaded.user_agent, "custom-codex-ua/0.172.0");

        // 3. Spawn Local Gateway using saved `auth.json` -> verify 401 auto-refresh + HTTP & WebSocket forwarding!
        let session = Arc::new(AuthSession::new(
            reloaded,
            Some(auth_file.clone()),
            pool.clone(),
            Some(issuer.clone()),
            None,
            None,
            None,
            true,
        ));
        let gw_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let gw_addr = spawn_local_gateway_on(
            gw_listener,
            Arc::new(LocalGatewayConfig {
                session,
                base_url: Some(format!("http://{up_addr}")),
                required_api_key: Some("local-secret".to_string()),
            }),
        )
        .unwrap();

        let cli = reqwest::Client::builder().no_proxy().build().unwrap();

        // Non-streaming POST /v1/responses triggers 401 -> refreshes token -> writes rotated token to auth.json -> aggregates JSON!
        let r1 = cli
            .post(format!("http://{gw_addr}/v1/responses"))
            .header("Authorization", "Bearer local-secret")
            .json(&json!({
                "model": "gpt-6-sol",
                "instructions": "Be brief",
                "input": "hello",
                "stream": false
            }))
            .send()
            .await
            .unwrap();
        assert_eq!(r1.status(), StatusCode::OK);
        let r1_json: Value = r1.json().await.unwrap();
        assert_eq!(r1_json["id"], "resp_1");
        assert_eq!(*refresh_calls.lock().unwrap(), 1);

        // Verify refreshed token was persisted back to disk!
        let persisted = load_account_from_file(&auth_file).unwrap();
        assert_eq!(persisted.access_token, "at-refreshed");
        assert_eq!(persisted.refresh_token, "rt-rotated");

        // POST /v1/chat/completions
        let cc = cli
            .post(format!("http://{gw_addr}/v1/chat/completions"))
            .header("Authorization", "Bearer local-secret")
            .json(&json!({
                "model": "gpt-6-sol",
                "messages": [{"role": "user", "content": "hi"}]
            }))
            .send()
            .await
            .unwrap();
        assert_eq!(cc.status(), StatusCode::OK);
        let cc_json: Value = cc.json().await.unwrap();
        assert_eq!(cc_json["choices"][0]["message"]["content"], "gateway-ok");

        // Multi-turn WebSocket GET /v1/responses (upstream negotiates permessage-deflate + sticky turn_state!)
        let ws_out = connect_upstream_ws(
            &WsConnectSpec {
                url: format!("ws://{gw_addr}/v1/responses"),
                headers: vec![(
                    "Authorization".to_string(),
                    "Bearer local-secret".to_string(),
                )],
                allow_private: true,
                ..Default::default()
            },
            &Arc::new(ChatGptCookieStore::new()),
        )
        .await
        .unwrap();
        let WsConnectOutcome::Connected {
            mut reader,
            mut writer,
            ..
        } = ws_out
        else {
            panic!("expected gateway WS Connected");
        };

        writer
            .send_message(&WsMessage::Text(
                json!({
                    "type": "response.create",
                    "model": "gpt-6-sol",
                    "instructions": "Sys",
                    "input": "turn 1"
                })
                .to_string(),
            ))
            .await
            .unwrap();
        loop {
            let Some(WsMessage::Text(t)) = reader.read_message().await.unwrap() else {
                panic!("EOF on turn 1");
            };
            if t.contains("response.completed") {
                break;
            }
        }

        writer
            .send_message(&WsMessage::Text(
                json!({
                    "type": "response.create",
                    "model": "gpt-6-sol",
                    "previous_response_id": "resp_ws_1",
                    "input": "turn 2"
                })
                .to_string(),
            ))
            .await
            .unwrap();
        loop {
            let Some(WsMessage::Text(t)) = reader.read_message().await.unwrap() else {
                panic!("EOF on turn 2");
            };
            if t.contains("response.completed") {
                break;
            }
        }
        let _ = writer.send_message(&WsMessage::Close(None)).await;

        let frames = recorded_ws_frames.lock().unwrap().clone();
        assert_eq!(frames.len(), 2);
        assert_eq!(
            frames[0]["client_metadata"]["x-codex-installation-id"],
            "123e4567-e89b-42d3-a456-426614174000"
        );
        assert!(frames[0]["client_metadata"]
            .get("x-codex-ws-stream-request-start-ms")
            .is_some());
        assert_eq!(frames[1]["previous_response_id"], "resp_ws_1");
        assert_eq!(
            frames[1]["client_metadata"]["x-codex-turn-state"],
            "ts-sticky-1"
        );

        let _ = std::fs::remove_dir_all(&tmp_dir);
    }

    #[tokio::test]
    async fn quota_and_reset_credits_list_and_idempotent_consume_over_cli_and_gateway() {
        let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let up_addr = up_listener.local_addr().unwrap();

        type SeenConsumeList = Vec<(String, Option<String>)>;
        let drop_first_consume = Arc::new(std::sync::atomic::AtomicBool::new(true));
        let seen_consume_ids: Arc<std::sync::Mutex<SeenConsumeList>> =
            Arc::new(std::sync::Mutex::new(Vec::new()));

        let drop_cl = drop_first_consume.clone();
        let seen_cl = seen_consume_ids.clone();

        tokio::spawn(async move {
            loop {
                let Ok((tcp, _)) = up_listener.accept().await else {
                    break;
                };
                let drop_cl = drop_cl.clone();
                let seen_cl = seen_cl.clone();
                tokio::spawn(async move {
                    let io = TokioIo::new(tcp);
                    let svc = service_fn(move |req: Request<Incoming>| {
                        let drop_cl = drop_cl.clone();
                        let seen_cl = seen_cl.clone();
                        async move {
                            let path = req.uri().path().to_string();
                            assert_eq!(
                                req.headers()
                                    .get(header::AUTHORIZATION)
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "Bearer at-quota-1"
                            );
                            assert_eq!(
                                req.headers()
                                    .get("chatgpt-account-id")
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "acct-quota-1"
                            );
                            assert_eq!(
                                req.headers().get(header::ACCEPT).unwrap().to_str().unwrap(),
                                "application/json"
                            );

                            if path == "/backend-api/wham/usage" {
                                let body = json!({
                                    "plan_type": "pro",
                                    "rate_limit": {
                                        "allowed": true,
                                        "limit_reached": false,
                                        "primary_window": {
                                            "used_percent": 35.5,
                                            "limit_window_seconds": 18000,
                                            "reset_at": 1796003600
                                        },
                                        "secondary_window": {
                                            "used_percent": 12.0,
                                            "limit_window_seconds": 604800,
                                            "reset_at": 1796500000
                                        }
                                    },
                                    "rate_limit_reset_credits": { "available_count": 2 }
                                })
                                .to_string();
                                let mut r = Response::new(full_body(body));
                                r.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("application/json"),
                                );
                                return Ok::<_, std::io::Error>(r);
                            }

                            if path == "/backend-api/wham/rate-limit-reset-credits" {
                                let body = json!({
                                    "available_count": 2,
                                    "credits": [
                                        {
                                            "id": "rc_second",
                                            "status": "available",
                                            "granted_at": "2026-11-01T00:00:00Z",
                                            "expires_at": "2026-12-10T00:00:00Z",
                                            "title": "Second card"
                                        },
                                        {
                                            "id": "rc_first",
                                            "status": "available",
                                            "granted_at": "2026-11-01T00:00:00Z",
                                            "expires_at": "2026-12-01T00:00:00Z",
                                            "title": "First card"
                                        }
                                    ]
                                })
                                .to_string();
                                let mut r = Response::new(full_body(body));
                                r.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("application/json"),
                                );
                                return Ok(r);
                            }

                            if path == "/backend-api/wham/rate-limit-reset-credits/consume" {
                                let raw = req.into_body().collect().await.unwrap().to_bytes();
                                let v: Value = serde_json::from_slice(&raw).unwrap();
                                let rid = v["redeem_request_id"].as_str().unwrap().to_string();
                                let cid = v
                                    .get("credit_id")
                                    .and_then(|x| x.as_str())
                                    .map(ToString::to_string);
                                seen_cl.lock().unwrap().push((rid, cid.clone()));

                                if drop_cl.swap(false, std::sync::atomic::Ordering::SeqCst) {
                                    return Err(std::io::Error::new(
                                        std::io::ErrorKind::ConnectionReset,
                                        "simulated mid-flight reset",
                                    ));
                                }

                                let code = if cid.as_deref() == Some("rc_noop") {
                                    "nothing_to_reset"
                                } else {
                                    "reset"
                                };
                                let body = json!({
                                    "code": code,
                                    "windows_reset": if code == "reset" { 2 } else { 0 }
                                })
                                .to_string();
                                let mut r = Response::new(full_body(body));
                                r.headers_mut().insert(
                                    header::CONTENT_TYPE,
                                    HeaderValue::from_static("application/json"),
                                );
                                return Ok(r);
                            }

                            let mut r = Response::new(full_body("not found"));
                            *r.status_mut() = StatusCode::NOT_FOUND;
                            Ok(r)
                        }
                    });
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(io, svc)
                        .await;
                });
            }
        });

        let mut acc = StoredAccount {
            access_token: "at-quota-1".to_string(),
            chatgpt_account_id: "acct-quota-1".to_string(),
            email: "pro@example.com".to_string(),
            plan_type: "pro".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440099".to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();

        let pool = Arc::new(CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())));
        let base_url = format!("http://{up_addr}");
        let session = Arc::new(AuthSession::new(
            acc, None, pool, None, None, None, None, true,
        ));

        // 1. Direct CLI helpers: quota, list reset credits, and consume reset credit (with transport drop retry!)
        let (quota, _) = fetch_quota_usage(&session, Some(&base_url)).await.unwrap();
        assert_eq!(quota.plan_type, "pro");
        assert_eq!(quota.windows[0].key, "5h");
        assert_eq!(quota.windows[0].used_percent, 35.5);
        assert_eq!(quota.windows[1].key, "7d");
        assert_eq!(quota.available_reset_credits, Some(2));

        let (credits_list, _) = fetch_reset_credits(&session, Some(&base_url))
            .await
            .unwrap();
        assert_eq!(credits_list.available_count, 2);
        assert_eq!(credits_list.credits[0].id, "rc_first");
        assert_eq!(credits_list.credits[1].id, "rc_second");

        let spent = consume_reset_credit(&session, Some(&base_url), Some("rc_first"), None)
            .await
            .unwrap();
        assert!(spent.ok);
        assert_eq!(spent.outcome, "reset");
        assert_eq!(spent.windows_reset, 2);

        // Verify both attempts sent the EXACT same idempotent `redeem_request_id`!
        let seen = seen_consume_ids.lock().unwrap().clone();
        assert_eq!(seen.len(), 2);
        assert_eq!(seen[0].0, seen[1].0);
        assert_eq!(seen[0].1.as_deref(), Some("rc_first"));

        // 2. Local Gateway `/v1/quota`, `/v1/reset-credits`, and `/v1/reset-credits/consume` (`409` on `nothing_to_reset`)
        let gw_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let gw_addr = spawn_local_gateway_on(
            gw_listener,
            Arc::new(LocalGatewayConfig {
                session,
                base_url: Some(base_url),
                required_api_key: Some("gw-key".to_string()),
            }),
        )
        .unwrap();

        let cli = reqwest::Client::builder().no_proxy().build().unwrap();
        let gq: Value = cli
            .get(format!("http://{gw_addr}/v1/quota"))
            .header("Authorization", "Bearer gw-key")
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(gq["summary"]["windows"][0]["key"], "5h");

        let gl: Value = cli
            .get(format!("http://{gw_addr}/v1/reset-credits"))
            .header("Authorization", "Bearer gw-key")
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(gl["available_count"], 2);

        let noop_resp = cli
            .post(format!("http://{gw_addr}/v1/reset-credits/consume"))
            .header("Authorization", "Bearer gw-key")
            .json(&json!({ "credit_id": "rc_noop" }))
            .send()
            .await
            .unwrap();
        assert_eq!(noop_resp.status(), StatusCode::CONFLICT);
        let noop_json: Value = noop_resp.json().await.unwrap();
        assert_eq!(noop_json["outcome"], "nothing_to_reset");
    }
}
