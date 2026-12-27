//! Bridge request/response metadata envelope codecs, error sanitization, and
//! constant-time authentication helpers.

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use http::{HeaderValue, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full};
use hyper::body::Incoming;

use super::{BoxBody, HEADER_BRIDGE_ERROR, HEADER_BRIDGE_META};
use crate::http_client::{
    is_internal_sub2api_header, HttpRequestSpec, HttpResponseMeta, TlsProfile, CONN_REUSE_HEADER,
    TLS_PROFILE_HEADER,
};
use crate::wire_tap;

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

pub(crate) fn decode_meta<T: serde::de::DeserializeOwned>(
    req: &Request<Incoming>,
) -> Result<T, String> {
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

/// `msg` with the user info of every `scheme://user:pass@` in it replaced.
pub(crate) fn redact_url_userinfo(msg: &str) -> String {
    let mut out = String::with_capacity(msg.len());
    let mut rest = msg;
    while let Some(i) = rest.find("://") {
        let (head, tail) = rest.split_at(i + 3);
        out.push_str(head);
        let authority_end = tail
            .find(|c: char| c.is_whitespace() || matches!(c, '/' | '?' | '#'))
            .unwrap_or(tail.len());
        match tail[..authority_end].rfind('@') {
            Some(at) => {
                out.push_str("***");
                rest = &tail[at..];
            }
            None => rest = tail,
        }
    }
    out.push_str(rest);
    out
}

pub(crate) fn build_bridge_request_spec(
    mut spec: HttpRequestSpec,
    strip_internal_headers: bool,
) -> (HttpRequestSpec, wire_tap::ObsCtx) {
    spec.from_bridge = true;
    for (k, v) in &spec.headers {
        let name = k.trim();
        if name.eq_ignore_ascii_case(TLS_PROFILE_HEADER) {
            if let Some(profile) = TlsProfile::parse(v) {
                spec.tls_profile = profile;
            }
        } else if name.eq_ignore_ascii_case(CONN_REUSE_HEADER) {
            let val = v.trim();
            spec.reuse_connections = val.eq_ignore_ascii_case("true") || val == "1";
        }
    }
    let obs_ctx = wire_tap::ObsCtx::from_spec(&spec);
    let has_explicit_scope = spec
        .cookie_scope
        .as_deref()
        .is_some_and(|s| !s.trim().is_empty());
    if !has_explicit_scope {
        if obs_ctx.account_id > 0 {
            spec.cookie_scope = Some(format!("acct:{}", obs_ctx.account_id));
        } else {
            let has_auth = spec.headers.iter().any(|(k, v)| {
                k.trim().eq_ignore_ascii_case("authorization") && !v.trim().is_empty()
            });
            if !has_auth {
                spec.ephemeral = true;
            }
        }
    }
    if strip_internal_headers {
        spec.headers.retain(|(k, _)| !is_internal_sub2api_header(k));
    }
    (spec, obs_ctx)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn build_bridge_request_spec_parses_and_strips_tls_and_conn_reuse_headers() {
        let raw = HttpRequestSpec {
            method: "POST".into(),
            url: "https://chatgpt.com/backend-api/codex/responses".into(),
            headers: vec![
                ("content-type".into(), "application/json".into()),
                (TLS_PROFILE_HEADER.into(), "MACOS-RUSTLS-H2".into()),
                (CONN_REUSE_HEADER.into(), "true".into()),
            ],
            ..Default::default()
        };
        let (spec, _) = build_bridge_request_spec(raw, true);
        assert_eq!(spec.tls_profile, TlsProfile::MacosRustlsH2);
        assert!(spec.reuse_connections);
        assert!(!spec
            .headers
            .iter()
            .any(|(k, _)| k.eq_ignore_ascii_case(TLS_PROFILE_HEADER)
                || k.eq_ignore_ascii_case(CONN_REUSE_HEADER)));

        let invalid = HttpRequestSpec {
            method: "POST".into(),
            url: "https://chatgpt.com/backend-api/codex/responses".into(),
            headers: vec![
                (TLS_PROFILE_HEADER.into(), "bogus_profile".into()),
                (CONN_REUSE_HEADER.into(), "false".into()),
            ],
            tls_profile: TlsProfile::WindowsRustlsH1,
            reuse_connections: true,
            ..Default::default()
        };
        let (spec2, _) = build_bridge_request_spec(invalid, true);
        assert_eq!(spec2.tls_profile, TlsProfile::WindowsRustlsH1);
        assert!(!spec2.reuse_connections);
    }
}
