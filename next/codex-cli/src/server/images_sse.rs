//! Framing of 2xx Codex `/backend-api/codex/images/{generations,edits}` JSON
//! replies into OpenAI `image_generation.completed` / `image_edit.completed` SSE.

use http::{Response, StatusCode};
use subhub_bridge_core::{encode_resp_meta, full_body, BoxBody, HEADER_BRIDGE_RESP};

use crate::http_client::{read_decoded_body, response_headers_vec, HttpResponseMeta};

pub(super) fn parse_image_stream_event(raw: &str) -> Option<&'static str> {
    match raw.trim() {
        s if s.eq_ignore_ascii_case("image_generation.completed") => {
            Some("image_generation.completed")
        }
        s if s.eq_ignore_ascii_case("image_edit.completed") => Some("image_edit.completed"),
        _ => None,
    }
}

fn trimmed_str<'a>(obj: &'a serde_json::Value, key: &str) -> Option<&'a str> {
    obj.get(key)
        .and_then(serde_json::Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
}

pub(super) fn format_images_sse_body(
    decoded: &[u8],
    event_name: &'static str,
) -> Result<Vec<u8>, (StatusCode, String)> {
    let root: serde_json::Value = serde_json::from_slice(decoded).map_err(|e| {
        (
            StatusCode::BAD_GATEWAY,
            format!("invalid JSON response from Codex images upstream: {e}"),
        )
    })?;
    let obj = root.as_object().ok_or_else(|| {
        (
            StatusCode::BAD_GATEWAY,
            "Codex images response is not a JSON object".to_string(),
        )
    })?;
    let items = obj.get("data").and_then(|v| v.as_array()).ok_or_else(|| {
        (
            StatusCode::BAD_GATEWAY,
            "Codex images response missing data array".to_string(),
        )
    })?;
    let usage = obj.get("usage").filter(|v| v.is_object());
    if items.is_empty() {
        let mut err_ev = serde_json::Map::with_capacity(3);
        err_ev.insert(
            "type".to_string(),
            serde_json::Value::String("error".to_string()),
        );
        err_ev.insert(
            "error".to_string(),
            serde_json::json!({
                "message": "the model finished without an image",
                "type": "invalid_request_error",
            }),
        );
        if let Some(u) = usage {
            err_ev.insert("usage".to_string(), u.clone());
        }
        let line = serde_json::to_string(&serde_json::Value::Object(err_ev))
            .map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e.to_string()))?;
        return Ok(format!("event: error\ndata: {line}\n\n").into_bytes());
    }

    let created_at = obj.get("created").and_then(|v| v.as_i64()).unwrap_or(0);
    let out_format = trimmed_str(&root, "output_format").unwrap_or("png");
    let bg = trimmed_str(&root, "background");
    let quality = trimmed_str(&root, "quality");
    let size = trimmed_str(&root, "size");

    let mut out = Vec::with_capacity(decoded.len().saturating_add(256));
    let last_idx = items.len() - 1;
    for (idx, item) in items.iter().enumerate() {
        let b64_json = item.get("b64_json").and_then(|v| v.as_str()).unwrap_or("");
        let mut ev = serde_json::Map::with_capacity(9);
        ev.insert(
            "type".to_string(),
            serde_json::Value::String(event_name.to_string()),
        );
        ev.insert(
            "b64_json".to_string(),
            serde_json::Value::String(b64_json.to_string()),
        );
        ev.insert(
            "created_at".to_string(),
            serde_json::Value::Number(created_at.into()),
        );
        ev.insert(
            "output_format".to_string(),
            serde_json::Value::String(out_format.to_string()),
        );
        if let Some(v) = bg {
            ev.insert(
                "background".to_string(),
                serde_json::Value::String(v.to_string()),
            );
        }
        if let Some(v) = quality {
            ev.insert(
                "quality".to_string(),
                serde_json::Value::String(v.to_string()),
            );
        }
        if let Some(v) = size {
            ev.insert("size".to_string(), serde_json::Value::String(v.to_string()));
        }
        if let Some(rp) = trimmed_str(item, "revised_prompt") {
            ev.insert(
                "revised_prompt".to_string(),
                serde_json::Value::String(rp.to_string()),
            );
        }
        if let Some(u) = usage.filter(|_| idx == last_idx) {
            ev.insert("usage".to_string(), u.clone());
        }
        let line = serde_json::to_string(&serde_json::Value::Object(ev))
            .map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e.to_string()))?;
        out.extend_from_slice(b"event: ");
        out.extend_from_slice(event_name.as_bytes());
        out.extend_from_slice(b"\ndata: ");
        out.extend_from_slice(line.as_bytes());
        out.extend_from_slice(b"\n\n");
    }
    Ok(out)
}

pub(super) async fn build_images_sse_response(
    upstream_resp: reqwest::Response,
    status_u16: u16,
    event_name: &'static str,
) -> Result<Response<BoxBody>, (StatusCode, String)> {
    let version = format!("{:?}", upstream_resp.version());
    let mut headers = response_headers_vec(upstream_resp.headers());
    let decoded = read_decoded_body(upstream_resp)
        .await
        .map_err(|e| (StatusCode::BAD_GATEWAY, e))?;
    let sse_bytes = format_images_sse_body(&decoded, event_name)?;
    headers.retain(|(k, _)| {
        !k.eq_ignore_ascii_case("content-type")
            && !k.eq_ignore_ascii_case("content-encoding")
            && !k.eq_ignore_ascii_case("content-length")
    });
    headers.push(("content-type".to_string(), "text/event-stream".to_string()));
    if !headers
        .iter()
        .any(|(k, _)| k.eq_ignore_ascii_case("cache-control"))
    {
        headers.push(("cache-control".to_string(), "no-cache".to_string()));
    }
    let meta = HttpResponseMeta {
        status: status_u16,
        version,
        headers,
    };
    let meta_hv = encode_resp_meta(&meta).map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e))?;
    let mut resp = Response::new(full_body(sse_bytes));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}
