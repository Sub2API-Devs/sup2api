//! Outbound header hygiene: which headers never reach the upstream, and the fixed
//! order in which the remaining ones are written.

use http::{header, HeaderMap, HeaderName, HeaderValue};

/// Added to every request that does not choose its own `accept-encoding`, except
/// browser requests. Callers without native decoding use `response_body`.
pub(crate) const DEFAULT_ACCEPT_ENCODING: &str = "zstd, gzip";

const INTERNAL_PREFIX: &str = "x-sub2api-";

const FOREIGN_CLIENT_PREFIXES: &[&str] = &[
    "x-claude-",
    "anthropic-",
    "x-stainless-",
    "x-goog-",
    "cf-",
    "x-forwarded-",
];

const FOREIGN_CLIENT_HEADERS: &[&str] = &[
    "traceparent",
    "tracestate",
    "baggage",
    "sentry-trace",
    "oai-device-id",
    "oai-client-session",
    "accept-language",
    "x-real-ip",
    "x-client-ip",
    "true-client-ip",
    "forwarded",
    "x-request-id",
    "x-correlation-id",
    "x-b3-traceid",
    "x-b3-spanid",
    "x-amzn-trace-id",
];

/// Marks where headers missing from an order table go.
const OTHERS: &str = "";

/// CLI, API and auth requests of `xai-org/grok-build` 1.0.45.
const CLI_HEADER_ORDER: &[&str] = &[
    "authorization",
    "user-agent",
    "accept",
    "content-encoding",
    "content-type",
    "x-authenticateresponse",
    "x-xai-token-auth",
    "x-grok-client-version",
    "x-grok-client-identifier",
    "x-grok-client-mode",
    "x-grok-client-surface",
    "x-grok-user-id",
    "x-userid",
    "x-grok-conv-id",
    "x-grok-session-id",
    "x-grok-agent-id",
    "x-grok-req-id",
    "x-grok-model-override",
    OTHERS,
    "accept-encoding",
    "cookie",
];

/// Web SSO requests sent as a browser.
const BROWSER_HEADER_ORDER: &[&str] = &[
    "user-agent",
    "accept",
    "content-type",
    OTHERS,
    "accept-encoding",
    "cookie",
];

/// Internal bridge headers; they never go upstream, whoever sent them.
fn is_internal_header(name: &str) -> bool {
    name.starts_with(INTERNAL_PREFIX)
}

/// Headers of other client SDKs, proxies and tracing systems that a relayed request
/// may still carry.
fn is_foreign_client_header(name: &str) -> bool {
    FOREIGN_CLIENT_PREFIXES.iter().any(|p| name.starts_with(p))
        || FOREIGN_CLIENT_HEADERS.contains(&name)
}

/// Pure browser requests have a browser user agent and none of the CLI's own headers.
fn is_browser_request(headers: &HeaderMap) -> bool {
    let browser_ua = headers
        .get(header::USER_AGENT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|ua| ua.trim_start().starts_with("Mozilla/"));
    browser_ua
        && !headers.contains_key(header::AUTHORIZATION)
        && !headers.keys().any(|n| n.as_str().starts_with("x-grok-"))
}

/// Drops what must not leave this process, fills in the defaults the HTTP client would
/// otherwise append, and returns the headers in their fixed wire order.
pub(crate) fn finalize_outbound_headers(headers: HeaderMap, from_bridge: bool) -> HeaderMap {
    let mut kept = HeaderMap::with_capacity(headers.len() + 2);
    for (name, value) in &headers {
        let n = name.as_str();
        if is_internal_header(n) || (from_bridge && is_foreign_client_header(n)) {
            continue;
        }
        kept.append(name.clone(), value.clone());
    }
    let browser = is_browser_request(&kept);
    if !browser && !kept.contains_key(header::ACCEPT_ENCODING) {
        kept.insert(
            header::ACCEPT_ENCODING,
            HeaderValue::from_static(DEFAULT_ACCEPT_ENCODING),
        );
    }
    if !kept.contains_key(header::ACCEPT) {
        // reqwest's own default; set here so that it takes its place in the order.
        kept.insert(header::ACCEPT, HeaderValue::from_static("*/*"));
    }
    let order = if browser {
        BROWSER_HEADER_ORDER
    } else {
        CLI_HEADER_ORDER
    };
    order_headers(&kept, order)
}

/// Orders `headers` by `order`. Names missing from it keep their relative order at
/// `OTHERS`; values of one name stay in input order.
fn order_headers(headers: &HeaderMap, order: &[&str]) -> HeaderMap {
    let position = |name: &str| order.iter().position(|n| *n == name);
    let others = position(OTHERS).unwrap_or(order.len());
    let mut ranked: Vec<(usize, &HeaderName, &HeaderValue)> = headers
        .iter()
        .map(|(name, value)| (position(name.as_str()).unwrap_or(others), name, value))
        .collect();
    ranked.sort_by_key(|(rank, _, _)| *rank); // stable
    let mut out = HeaderMap::with_capacity(headers.len());
    for (_, name, value) in ranked {
        out.append(name.clone(), value.clone());
    }
    out
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;

    use bytes::Bytes;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    use super::*;
    use crate::cookies::GrokCookieStore;
    use crate::http_client::{GrokHttpPool, HttpRequestSpec};

    /// Sends one request through the pool and returns the header lines as written on the wire.
    async fn wire_header_lines(headers: Vec<(String, String)>, from_bridge: bool) -> Vec<String> {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut buf = Vec::new();
            let mut tmp = [0u8; 4096];
            while !buf.windows(4).any(|w| w == b"\r\n\r\n") {
                let n = sock.read(&mut tmp).await.unwrap();
                assert!(n > 0, "connection closed before the end of the headers");
                buf.extend_from_slice(&tmp[..n]);
            }
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                .await
                .unwrap();
            String::from_utf8(buf).unwrap()
        });
        let spec = HttpRequestSpec {
            method: "POST".into(),
            url: format!("http://{addr}/v1/responses"),
            headers,
            allow_private: true,
            force_http1: true,
            from_bridge,
            ..Default::default()
        };
        GrokHttpPool::new(Arc::new(GrokCookieStore::new()))
            .execute(&spec, Bytes::from_static(b"{}"))
            .await
            .unwrap();
        let head = server.await.unwrap();
        head.split("\r\n")
            .skip(1)
            .take_while(|l| !l.is_empty())
            .filter(|l| !l.starts_with("host:") && !l.starts_with("content-length:"))
            .map(str::to_string)
            .collect()
    }

    fn pairs(list: &[(&str, &str)]) -> Vec<(String, String)> {
        list.iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect()
    }

    #[tokio::test]
    async fn cli_wire_order_does_not_depend_on_input_order() {
        let input = pairs(&[
            ("cookie", "a=b"),
            ("x-custom-one", "1"),
            ("x-grok-model-override", "grok-4.6"),
            ("x-grok-req-id", "req"),
            ("x-grok-agent-id", "agent"),
            ("x-grok-session-id", "sess"),
            ("x-grok-conv-id", "conv"),
            ("x-userid", "u"),
            ("x-grok-user-id", "u"),
            ("x-grok-client-surface", "cli"),
            ("x-grok-client-mode", "interactive"),
            ("x-grok-client-identifier", "grok-shell"),
            ("x-grok-client-version", "1.0.45"),
            ("X-XAI-Token-Auth", "xai-grok-cli"),
            ("x-authenticateresponse", "authenticate-response"),
            ("Content-Type", "application/json"),
            ("accept", "text/event-stream"),
            ("User-Agent", "grok-shell/1.0.45 (linux; x86_64)"),
            ("Authorization", "Bearer t"),
        ]);
        let want = [
            "authorization: Bearer t",
            "user-agent: grok-shell/1.0.45 (linux; x86_64)",
            "accept: text/event-stream",
            "content-type: application/json",
            "x-authenticateresponse: authenticate-response",
            "x-xai-token-auth: xai-grok-cli",
            "x-grok-client-version: 1.0.45",
            "x-grok-client-identifier: grok-shell",
            "x-grok-client-mode: interactive",
            "x-grok-client-surface: cli",
            "x-grok-user-id: u",
            "x-userid: u",
            "x-grok-conv-id: conv",
            "x-grok-session-id: sess",
            "x-grok-agent-id: agent",
            "x-grok-req-id: req",
            "x-grok-model-override: grok-4.6",
            "x-custom-one: 1",
            "accept-encoding: zstd, gzip",
            "cookie: a=b",
        ];
        for shift in 0..input.len() {
            let mut rotated = input.clone();
            rotated.rotate_left(shift);
            if shift % 2 == 1 {
                rotated.reverse();
            }
            assert_eq!(
                wire_header_lines(rotated, true).await,
                want,
                "shift {shift}"
            );
        }
    }

    #[tokio::test]
    async fn unknown_headers_keep_their_relative_order() {
        let lines = wire_header_lines(
            pairs(&[
                ("x-zeta", "1"),
                ("cookie", "a=b"),
                ("x-alpha", "2"),
                ("authorization", "Bearer t"),
            ]),
            true,
        )
        .await;
        assert_eq!(
            lines,
            [
                "authorization: Bearer t",
                "accept: */*",
                "x-zeta: 1",
                "x-alpha: 2",
                "accept-encoding: zstd, gzip",
                "cookie: a=b",
            ]
        );
    }

    #[tokio::test]
    async fn browser_requests_use_the_browser_order_and_no_default_encoding() {
        let lines = wire_header_lines(
            pairs(&[
                ("cookie", "sso=x"),
                ("content-type", "application/x-www-form-urlencoded"),
                ("user-agent", "Mozilla/5.0 (Macintosh)"),
            ]),
            true,
        )
        .await;
        assert_eq!(
            lines,
            [
                "user-agent: Mozilla/5.0 (Macintosh)",
                "accept: */*",
                "content-type: application/x-www-form-urlencoded",
                "cookie: sso=x",
            ]
        );
    }

    #[tokio::test]
    async fn foreign_and_internal_headers_never_reach_the_wire() {
        let mut headers = pairs(&[
            ("authorization", "Bearer t"),
            ("x-grok-user-id", "u"),
            ("x-userid", "u"),
            ("x-xai-token-auth", "xai-grok-cli"),
            ("x-authenticateresponse", "authenticate-response"),
        ]);
        let foreign = FOREIGN_CLIENT_HEADERS.iter().copied().chain([
            "X-Claude-Code-Session-Id",
            "Anthropic-Beta",
            "x-stainless-os",
            "X-Goog-Api-Client",
            "CF-Ray",
            "X-Forwarded-For",
        ]);
        let internal = ["x-sub2api-grok-pool-size", "X-Sub2api-Anything-Else"];
        for name in foreign.clone().chain(internal) {
            headers.push((name.to_string(), "1".to_string()));
        }

        let own = [
            "authorization",
            "accept",
            "x-authenticateresponse",
            "x-xai-token-auth",
            "x-grok-user-id",
            "x-userid",
        ];
        let names = |lines: Vec<String>| -> Vec<String> {
            lines
                .iter()
                .map(|l| l.split(':').next().unwrap().to_string())
                .collect()
        };
        let bridged = names(wire_header_lines(headers.clone(), true).await);
        assert_eq!(bridged[..own.len()], own);
        assert_eq!(bridged[own.len()..], ["accept-encoding"]);

        // The standalone CLI's user chooses the headers; only the internal ones are dropped.
        let standalone = names(wire_header_lines(headers, false).await);
        for name in foreign {
            assert!(
                standalone.contains(&name.to_ascii_lowercase()),
                "{name} was dropped"
            );
        }
        assert!(!standalone.iter().any(|n| n.starts_with(INTERNAL_PREFIX)));
    }

    #[test]
    fn official_headers_are_never_foreign() {
        for name in CLI_HEADER_ORDER.iter().chain(BROWSER_HEADER_ORDER) {
            assert!(!is_foreign_client_header(name) && !is_internal_header(name));
        }
    }
}
