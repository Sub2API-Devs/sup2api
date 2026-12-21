//! Local gateway `/v1/chat/completions`, `/v1/quota`, and `/v1/reset-credits` handlers.

use std::sync::Arc;

use http::{header, HeaderValue, Request, Response, StatusCode};
use http_body_util::BodyExt;
use hyper::body::Incoming;
use serde_json::{json, Value};

use super::{
    execute_codex_http_with_refresh, full_body, json_error, json_response, parse_sse_events,
    BoxBody, LocalGatewayConfig,
};
use crate::http_client::read_decoded_body;
use crate::standalone::wham::{
    consume_reset_credit, fetch_quota_usage, fetch_reset_credits, quota_response_json,
};
use crate::standalone::wire::chat_completions_to_responses_body;

pub(super) async fn handle_gateway_quota(cfg: Arc<LocalGatewayConfig>) -> Response<BoxBody> {
    match fetch_quota_usage(&cfg.session, cfg.base_url.as_deref()).await {
        Ok((summary, raw)) => {
            let body = serde_json::to_vec(&quota_response_json(&summary, &raw)).unwrap_or_default();
            json_response(StatusCode::OK, body)
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

pub(super) async fn handle_gateway_reset_credits_list(
    cfg: Arc<LocalGatewayConfig>,
) -> Response<BoxBody> {
    match fetch_reset_credits(&cfg.session, cfg.base_url.as_deref()).await {
        Ok((list, _)) => {
            let body = serde_json::to_vec(&list).unwrap_or_default();
            json_response(StatusCode::OK, body)
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

pub(super) async fn handle_gateway_reset_credits_consume(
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
        let v: Value = match serde_json::from_slice(&raw_body) {
            Ok(v) => v,
            Err(e) => {
                return json_error(
                    StatusCode::BAD_REQUEST,
                    "invalid_json",
                    &format!("invalid JSON body: {e}"),
                );
            }
        };
        (
            v.get("credit_id")
                .and_then(Value::as_str)
                .map(ToString::to_string),
            v.get("redeem_request_id")
                .or_else(|| v.get("request_id"))
                .and_then(Value::as_str)
                .map(ToString::to_string),
        )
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
            json_response(status, body)
        }
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "upstream_error", &err),
    }
}

pub(super) async fn handle_gateway_chat_completions(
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

    let (up_resp, _, model, spec) = match execute_codex_http_with_refresh(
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

    let mut observer = cfg.session.pool().maybe_stream_observer(&spec, &up_resp);
    let sse_bytes = match read_decoded_body(up_resp).await {
        Ok(b) => b,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_read_error", &e),
    };
    if let Some(mut obs) = observer.take() {
        obs.observe_chunk(&sse_bytes);
        obs.finish();
    }
    let (text, terminal) = parse_sse_events(&sse_bytes);
    let resp_id = terminal
        .as_ref()
        .and_then(|r| r.get("id"))
        .and_then(Value::as_str)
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
        .and_then(Value::as_u64)
        .unwrap_or(0);
    let completion_tokens = usage
        .and_then(|u| u.get("output_tokens"))
        .and_then(Value::as_u64)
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
    json_response(StatusCode::OK, out.to_string())
}
