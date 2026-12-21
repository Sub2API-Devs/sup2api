//! Standalone account liveness test (`test`), direct `/responses` runner (`responses`),
//! and local OpenAI-compatible HTTP forwarding server (`gateway`).

mod handlers;
mod wham_chat;

#[cfg(test)]
mod tests;

use std::convert::Infallible;
use std::io::Write;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Instant;

use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderValue, Response, StatusCode};
use http_body_util::{BodyExt, Full};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde_json::{json, Value};
use tokio::net::TcpListener;

use super::auth::{AuthSession, StoredAccount};
use super::wham::extract_response_header_windows;
use super::wire::{build_codex_responses_request, DEFAULT_TEST_MODEL};
use crate::http_client::{read_decoded_body, response_headers_vec, HttpRequestSpec};
use handlers::handle_gateway_request;

pub(super) type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

pub(super) fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
    Full::new(bytes.into())
        .map_err(|never| match never {})
        .boxed()
}

pub(super) fn json_response(status: StatusCode, body: impl Into<Bytes>) -> Response<BoxBody> {
    let mut resp = Response::new(full_body(body));
    *resp.status_mut() = status;
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    resp
}

pub(super) fn json_error(status: StatusCode, code: &str, message: &str) -> Response<BoxBody> {
    let body = json!({
        "error": {
            "type": "invalid_request_error",
            "code": code,
            "message": message,
        }
    })
    .to_string();
    json_response(status, body)
}

pub(super) async fn execute_codex_http_with_refresh(
    session: &AuthSession,
    base_url: Option<&str>,
    raw_body: &[u8],
) -> Result<(reqwest::Response, StoredAccount, String, HttpRequestSpec), String> {
    let mut acc = session.valid_account(None).await?;
    let mut built = build_codex_responses_request(
        &acc,
        session.cli_originator(),
        session.cli_user_agent(),
        base_url,
        raw_body,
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
        )?;
        let retry_spec = make_spec(&acc, &built.url, &built.headers);
        let retry_resp = session
            .pool()
            .execute(&retry_spec, Bytes::from(built.body))
            .await?;
        return Ok((retry_resp, acc, built.model, retry_spec));
    }
    Ok((resp, acc, built.model, spec))
}

fn parse_sse_data_json(line: &str) -> Option<Value> {
    let data = line.trim().strip_prefix("data:")?.trim();
    if data.is_empty() || data == "[DONE]" {
        return None;
    }
    serde_json::from_str(data).ok()
}

fn extract_sse_delta_line(line: &str) -> Option<String> {
    let ev = parse_sse_data_json(line)?;
    if ev.get("type").and_then(Value::as_str) != Some("response.output_text.delta") {
        return None;
    }
    ev.get("delta")
        .and_then(Value::as_str)
        .map(ToString::to_string)
}

pub(super) fn drain_sse_delta_lines(line_buf: &mut Vec<u8>, chunk: &[u8]) -> Vec<String> {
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

pub fn parse_sse_events(sse_bytes: &[u8]) -> (String, Option<Value>) {
    let text_raw = String::from_utf8_lossy(sse_bytes);
    let mut deltas = String::new();
    let mut terminal_resp: Option<Value> = None;

    for line in text_raw.lines() {
        let Some(ev) = parse_sse_data_json(line) else {
            continue;
        };
        match ev.get("type").and_then(Value::as_str).unwrap_or_default() {
            "response.output_text.delta" => {
                if let Some(d) = ev.get("delta").and_then(Value::as_str) {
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
    let (resp, acc, resolved_model, _) =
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
    let find_header = |name: &str| {
        resp_headers
            .iter()
            .find(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, v)| v.clone())
    };
    let primary_pct = find_header("x-codex-primary-used-percent");
    let secondary_pct = find_header("x-codex-secondary-used-percent");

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
        for w in &header_windows {
            println!(
                "window [{}]: {:.2}% used ({:.2}% left)",
                w.key, w.used_percent, w.remaining_percent
            );
        }
        if header_windows.is_empty() {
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

pub async fn run_direct_responses(
    session: &AuthSession,
    base_url: Option<&str>,
    raw_body: &[u8],
    raw_sse: bool,
) -> Result<(), String> {
    let (resp, _, _, _) = execute_codex_http_with_refresh(session, base_url, raw_body).await?;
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

    if crate::http_client::has_compressed_content_encoding(resp.headers()) {
        let decoded = read_decoded_body(resp).await?;
        let (text, _) = parse_sse_events(&decoded);
        println!("{text}");
        return Ok(());
    }

    let mut line_buf: Vec<u8> = Vec::new();
    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|e| format!("read SSE stream: {e}"))?;
        for delta in drain_sse_delta_lines(&mut line_buf, &chunk) {
            let mut stdout = std::io::stdout().lock();
            write!(stdout, "{delta}").map_err(|e| e.to_string())?;
            stdout.flush().map_err(|e| e.to_string())?;
        }
    }
    if !line_buf.is_empty() {
        let tail = String::from_utf8_lossy(&line_buf);
        if let Some(delta) = extract_sse_delta_line(&tail) {
            let mut stdout = std::io::stdout().lock();
            write!(stdout, "{delta}").map_err(|e| e.to_string())?;
            stdout.flush().map_err(|e| e.to_string())?;
        }
    }
    println!();
    Ok(())
}

pub struct LocalGatewayConfig {
    pub session: Arc<AuthSession>,
    pub base_url: Option<String>,
    pub required_api_key: Option<String>,
}

pub fn spawn_local_gateway_on(
    listener: TcpListener,
    cfg: Arc<LocalGatewayConfig>,
) -> Result<SocketAddr, String> {
    let addr = listener
        .local_addr()
        .map_err(|e| format!("read gateway listen addr: {e}"))?;
    tokio::spawn(async move {
        while let Ok((tcp, _)) = listener.accept().await {
            let _ = tcp.set_nodelay(true);
            let st = cfg.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req| {
                    let st = st.clone();
                    async move { Ok::<_, Infallible>(handle_gateway_request(st, req).await) }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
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
        "sub2api-codex-cli gateway listening on http://{addr} (/v1/responses, /v1/chat/completions, /v1/quota, /v1/reset-credits)"
    );
    std::future::pending::<()>().await;
    Ok(())
}
