//! Local HTTP API gateway route dispatch and `/v1/responses` streaming handler.

use std::sync::Arc;

use futures_util::StreamExt;
use http::{header, HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::{Frame, Incoming};
use serde_json::{json, Value};

use super::wham_chat::{
    handle_gateway_chat_completions, handle_gateway_quota, handle_gateway_reset_credits_consume,
    handle_gateway_reset_credits_list,
};
use super::{
    execute_codex_http_with_refresh, full_body, json_error, json_response, parse_sse_events,
    BoxBody, LocalGatewayConfig,
};
use crate::http_client::{
    has_compressed_content_encoding, read_decoded_body, response_headers_vec,
};
use crate::standalone::reasoning_cache::ReasoningStreamObserver;

fn check_gateway_auth(cfg: &LocalGatewayConfig, req: &Request<Incoming>) -> bool {
    let Some(ref expected) = cfg.required_api_key else {
        return true;
    };
    let exp_bytes = expected.as_bytes();
    let bearer_match = req
        .headers()
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .and_then(|auth| {
            auth.strip_prefix("Bearer ")
                .or_else(|| auth.strip_prefix("bearer "))
        })
        .is_some_and(|tok| subhub_bridge_core::constant_time_eq(tok.trim().as_bytes(), exp_bytes));
    if bearer_match {
        return true;
    }
    req.headers()
        .get("x-api-key")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|ak| subhub_bridge_core::constant_time_eq(ak.trim().as_bytes(), exp_bytes))
}

pub(super) async fn handle_gateway_request(
    cfg: Arc<LocalGatewayConfig>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    if req.method() == Method::GET && req.uri().path() == "/healthz" {
        let body = json!({ "ok": true, "version": env!("CARGO_PKG_VERSION") }).to_string();
        return json_response(StatusCode::OK, body);
    }

    if !check_gateway_auth(&cfg, &req) {
        return json_error(
            StatusCode::UNAUTHORIZED,
            "invalid_api_key",
            "invalid gateway API key",
        );
    }

    match (req.method(), req.uri().path()) {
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
            "unsupported endpoint; use POST /v1/responses, POST /v1/chat/completions, GET /v1/quota, or /v1/reset-credits",
        ),
    }
}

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
            "x-openai-internal-codex-responses-lite",
        ),
        ("x-openai-memgen-request", "x-openai-memgen-request"),
    ];
    let found: Vec<(&str, String)> = HEADER_MAP
        .iter()
        .filter_map(|&(hdr_name, cm_key)| {
            let val = headers.get(hdr_name)?.to_str().ok()?.trim();
            (!val.is_empty()).then(|| (cm_key, val.to_string()))
        })
        .collect();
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
        .and_then(|v| v.get("stream").and_then(Value::as_bool))
        .unwrap_or(false);

    let (up_resp, _, _, spec) =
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

    let mut observer = cfg.session.pool().maybe_stream_observer(&spec, &up_resp);

    if client_stream {
        if has_compressed_content_encoding(up_resp.headers()) {
            let decoded = match read_decoded_body(up_resp).await {
                Ok(b) => b,
                Err(e) => return json_error(StatusCode::BAD_GATEWAY, "decode_error", &e),
            };
            if let Some(ref mut obs) = observer {
                obs.observe_chunk(&decoded);
                obs.finish();
            }
            let mut r = Response::new(full_body(decoded));
            copy_safe_upstream_headers(&up_headers, r.headers_mut());
            r.headers_mut().remove(header::CONTENT_ENCODING);
            return r;
        }
        struct GatewayObserverGuard(Option<ReasoningStreamObserver>);
        impl Drop for GatewayObserverGuard {
            fn drop(&mut self) {
                if let Some(mut obs) = self.0.take() {
                    obs.finish();
                }
            }
        }
        let stream = futures_util::stream::unfold(
            (
                Box::pin(up_resp.bytes_stream()),
                GatewayObserverGuard(observer),
            ),
            |(mut upstream, mut guard)| async move {
                match upstream.next().await {
                    None => None,
                    Some(Err(e)) => Some((Err(std::io::Error::other(e)), (upstream, guard))),
                    Some(Ok(chunk)) => {
                        if let Some(ref mut obs) = guard.0 {
                            obs.observe_chunk(&chunk);
                        }
                        Some((Ok(Frame::data(chunk)), (upstream, guard)))
                    }
                }
            },
        );
        let mut r = Response::new(BodyExt::boxed(StreamBody::new(stream)));
        copy_safe_upstream_headers(&up_headers, r.headers_mut());
        return r;
    }

    let sse_bytes = match read_decoded_body(up_resp).await {
        Ok(b) => b,
        Err(e) => return json_error(StatusCode::BAD_GATEWAY, "upstream_read_error", &e),
    };
    if let Some(mut obs) = observer {
        obs.observe_chunk(&sse_bytes);
        obs.finish();
    }
    let (_, terminal) = parse_sse_events(&sse_bytes);
    let Some(resp_obj) = terminal else {
        return json_error(
            StatusCode::BAD_GATEWAY,
            "incomplete_stream",
            "upstream SSE stream finished without a response.completed event",
        );
    };
    let json_bytes = serde_json::to_vec(&resp_obj).unwrap_or_default();
    let mut r = json_response(StatusCode::OK, json_bytes);
    copy_safe_upstream_headers(&up_headers, r.headers_mut());
    r.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    r
}

fn copy_safe_upstream_headers(pairs: &[(String, String)], dst: &mut http::HeaderMap) {
    for (k, v) in pairs {
        if matches!(
            k.to_ascii_lowercase().as_str(),
            "set-cookie" | "transfer-encoding" | "content-length" | "connection" | "upgrade"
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
