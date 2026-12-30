//! Bridge call authentication, metadata codecs, and error responses.

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use http::{HeaderValue, Request, Response, StatusCode};
use http_body_util::{BodyExt, Full};
use serde::de::DeserializeOwned;
use serde::Serialize;

use crate::{BoxBody, HEADER_BRIDGE_ERROR, HEADER_BRIDGE_META, HEADER_BRIDGE_TOKEN};

pub fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

/// Whether `req` carries `expected_token`, compared in constant time.
pub fn verify_request_token<B>(req: &Request<B>, expected_token: &str) -> bool {
    let given = req
        .headers()
        .get(HEADER_BRIDGE_TOKEN)
        .map(HeaderValue::as_bytes)
        .unwrap_or_default();
    constant_time_eq(given, expected_token.as_bytes())
}

pub fn full_body(bytes: impl Into<Bytes>) -> BoxBody {
    Full::new(bytes.into())
        .map_err(|never| match never {})
        .boxed()
}

pub fn sanitize_bridge_error_ascii(msg: &str) -> String {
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

/// An error answer with `msg` in its body and `X-Sub2api-Bridge-Error`. An error chain may
/// quote the proxy URL; its credentials are redacted here so that they never leave.
pub fn error_response(status: StatusCode, msg: &str) -> Response<BoxBody> {
    let clean = sanitize_bridge_error_ascii(&redact_url_userinfo(msg));
    let err_hv = HeaderValue::from_str(&clean).ok();
    let mut resp = Response::new(full_body(clean));
    *resp.status_mut() = status;
    if let Some(hv) = err_hv {
        resp.headers_mut().insert(HEADER_BRIDGE_ERROR, hv);
    }
    resp
}

/// `GET /healthz`: a plain `ok`.
pub fn healthz_response() -> Response<BoxBody> {
    Response::new(full_body("ok"))
}

pub fn decode_meta<T: DeserializeOwned, B>(req: &Request<B>) -> Result<T, String> {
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

pub fn encode_resp_meta<T: Serialize>(meta: &T) -> Result<HeaderValue, String> {
    let json = serde_json::to_vec(meta).map_err(|e| e.to_string())?;
    let b64 = URL_SAFE_NO_PAD.encode(json);
    HeaderValue::from_str(&b64).map_err(|e| e.to_string())
}

/// `msg` with the user info of every `scheme://user:pass@` in it replaced by `[redacted]`.
pub fn redact_url_userinfo(msg: &str) -> String {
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
                out.push_str("[redacted]");
                rest = &tail[at..];
            }
            None => rest = tail,
        }
    }
    out.push_str(rest);
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde::Deserialize;

    #[derive(Debug, PartialEq, Serialize, Deserialize)]
    struct Meta {
        url: String,
        headers: Vec<(String, String)>,
    }

    fn request(name: &str, value: &str) -> Request<()> {
        Request::builder().header(name, value).body(()).unwrap()
    }

    #[test]
    fn constant_time_eq_checks_exact_match() {
        assert!(constant_time_eq(b"secret-1234", b"secret-1234"));
        assert!(!constant_time_eq(b"secret-1234", b"secret-1235"));
        assert!(!constant_time_eq(b"short", b"longer"));
    }

    #[test]
    fn verifies_the_bridge_token_header() {
        let token = "0123456789abcdef";
        assert!(verify_request_token(
            &request(HEADER_BRIDGE_TOKEN, token),
            token
        ));
        assert!(!verify_request_token(
            &request(HEADER_BRIDGE_TOKEN, "0123456789abcdeF"),
            token
        ));
        assert!(!verify_request_token(&Request::new(()), token));
    }

    #[test]
    fn meta_roundtrips_as_unpadded_base64url() {
        let meta = Meta {
            url: "https://example.com/?q=\u{1f680}".to_string(),
            headers: vec![("b".into(), "2".into()), ("a".into(), "1".into())],
        };
        let encoded = encode_resp_meta(&meta).unwrap();
        let text = encoded.to_str().unwrap();
        assert!(!text.contains(['+', '/', '=']), "{text}");
        let decoded: Meta = decode_meta(&request(HEADER_BRIDGE_META, text)).unwrap();
        assert_eq!(decoded, meta);
    }

    #[test]
    fn decode_meta_reports_what_is_wrong() {
        let err = |req: &Request<()>| decode_meta::<Meta, _>(req).unwrap_err();
        assert_eq!(
            err(&Request::new(())),
            "missing x-sub2api-bridge-meta header"
        );
        assert!(err(&request(HEADER_BRIDGE_META, "***")).starts_with("decode bridge meta base64"));
        assert!(err(&request(HEADER_BRIDGE_META, "e30")).starts_with("decode bridge meta json"));
    }

    #[test]
    fn error_response_escapes_non_ascii_and_keeps_the_header() {
        let resp = error_response(StatusCode::BAD_GATEWAY, "connect failed: \u{7531}\r\nx");
        assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
        assert_eq!(
            resp.headers()[HEADER_BRIDGE_ERROR],
            "connect failed: \\u{7531}  x"
        );
    }

    #[tokio::test]
    async fn error_response_never_carries_url_credentials() {
        let resp = error_response(
            StatusCode::BAD_GATEWAY,
            "connect failed: proxy socks5h://user:s3cret@10.0.0.1:1080: refused",
        );
        let want = "connect failed: proxy socks5h://[redacted]@10.0.0.1:1080: refused";
        assert_eq!(resp.headers()[HEADER_BRIDGE_ERROR], want);
        assert_eq!(resp.into_body().collect().await.unwrap().to_bytes(), want);
    }

    #[test]
    fn redacts_every_url_userinfo() {
        for (input, want) in [
            ("no url here", "no url here"),
            ("http://1.2.3.4:80/a@b", "http://1.2.3.4:80/a@b"),
            (
                "dial socks5h://u:p@h:1080: refused",
                "dial socks5h://[redacted]@h:1080: refused",
            ),
            (
                "http://u:p@w@h/x https://t@i",
                "http://[redacted]@h/x https://[redacted]@i",
            ),
        ] {
            assert_eq!(redact_url_userinfo(input), want);
        }
    }

    #[test]
    fn healthz_is_ok() {
        let resp = healthz_response();
        assert_eq!(resp.status(), StatusCode::OK);
        assert!(resp.headers().is_empty());
    }
}
