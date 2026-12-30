//! Outbound header hygiene: which headers never reach the upstream, and the order in
//! which the remaining ones are written. A bridge caller knows the official order of each
//! endpoint, so its order is kept; requests of the standalone CLI are sorted here.

use http::{header, HeaderMap, HeaderName, HeaderValue};

/// Added to every request that does not choose its own `accept-encoding`, except
/// browser requests. Callers without native decoding use `response_body`.
pub(crate) const DEFAULT_ACCEPT_ENCODING: &str = "gzip, br, deflate";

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

/// Headers that belong to the HTTP connection of the caller, not to the request.
const TRANSPORT_HEADERS: &[&str] = &["host", "content-length", "transfer-encoding", "connection"];

/// Marks where headers missing from an order table go.
const OTHERS: &str = "";

/// Order in which the `SamplingClient` of `xai-org/grok-build` 1.0.45 writes its headers.
const CLI_HEADER_ORDER: &[&str] = &[
    "content-type",
    "user-agent",
    "x-xai-token-auth",
    "x-authenticateresponse",
    "x-grok-client-mode",
    "x-grok-client-version",
    "x-grok-deployment-id",
    "x-grok-user-id",
    "x-grok-conv-group-id",
    "x-grok-client-identifier",
    "authorization",
    "x-api-key",
    "x-grok-conv-id",
    "x-grok-req-id",
    "x-grok-model-override",
    "x-grok-session-id",
    "x-grok-agent-id",
    "x-grok-turn-idx",
    "x-grok-transient-retry",
    "x-compactions-remaining",
    "x-compaction-at",
    "accept",
    "x-grok-doom-loop-check",
    "x-grok-exact-repetition-check",
    OTHERS,
    "content-encoding",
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
/// otherwise append, and returns the headers in their wire order.
pub(crate) fn finalize_outbound_headers(headers: HeaderMap, from_bridge: bool) -> HeaderMap {
    if from_bridge {
        finalize_bridge_headers(&headers)
    } else {
        finalize_standalone_headers(&headers)
    }
}

/// Keeps the order of the caller, except that `content-encoding` and `accept-encoding`
/// come last, where the official client's HTTP layer puts them.
fn finalize_bridge_headers(headers: &HeaderMap) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len() + 2);
    for (name, value) in headers {
        let n = name.as_str();
        if is_internal_header(n) || is_foreign_client_header(n) || TRANSPORT_HEADERS.contains(&n) {
            continue;
        }
        if name != header::CONTENT_ENCODING && name != header::ACCEPT_ENCODING {
            // Replaces an earlier value in place.
            out.insert(name.clone(), value.clone());
        }
    }
    let browser = is_browser_request(&out);
    out.entry(header::ACCEPT)
        .or_insert(HeaderValue::from_static("*/*"));
    if let Some(value) = headers.get(header::CONTENT_ENCODING) {
        out.insert(header::CONTENT_ENCODING, value.clone());
    }
    let default_encoding = (!browser).then(|| HeaderValue::from_static(DEFAULT_ACCEPT_ENCODING));
    if let Some(value) = headers
        .get(header::ACCEPT_ENCODING)
        .cloned()
        .or(default_encoding)
    {
        out.insert(header::ACCEPT_ENCODING, value);
    }
    out
}

fn finalize_standalone_headers(headers: &HeaderMap) -> HeaderMap {
    let mut kept = HeaderMap::with_capacity(headers.len() + 2);
    for (name, value) in headers {
        if !is_internal_header(name.as_str()) {
            kept.append(name.clone(), value.clone());
        }
    }
    let browser = is_browser_request(&kept);
    if !browser {
        kept.entry(header::ACCEPT_ENCODING)
            .or_insert(HeaderValue::from_static(DEFAULT_ACCEPT_ENCODING));
    }
    // reqwest's own default; set here so that it takes its place in the order.
    kept.entry(header::ACCEPT)
        .or_insert(HeaderValue::from_static("*/*"));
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
    use bytes::Bytes;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    use super::*;
    use crate::http_client::{GrokHttpPool, HttpRequestSpec};

    /// Sends one request through the pool and returns the header lines as written on the wire.
    async fn wire_header_lines(headers: Vec<(String, String)>, from_bridge: bool) -> Vec<String> {
        wire_header_lines_with_body(headers, from_bridge, Bytes::from_static(b"{}")).await
    }

    async fn wire_header_lines_with_body(
        headers: Vec<(String, String)>,
        from_bridge: bool,
        body: Bytes,
    ) -> Vec<String> {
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
            let head_len = buf.windows(4).position(|w| w == b"\r\n\r\n").unwrap();
            let head = String::from_utf8(buf[..head_len].to_vec()).unwrap();
            let length: usize = head
                .lines()
                .find_map(|l| l.strip_prefix("content-length: "))
                .unwrap()
                .parse()
                .unwrap();
            while buf.len() < head_len + 4 + length {
                let n = sock.read(&mut tmp).await.unwrap();
                assert!(n > 0, "connection closed before the end of the body");
                buf.extend_from_slice(&tmp[..n]);
            }
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                .await
                .unwrap();
            head
        });
        let spec = HttpRequestSpec {
            method: "POST".into(),
            url: format!("http://{addr}/v1/responses"),
            headers,
            allow_private: true,
            force_http1: true,
            from_bridge,
            compress_zstd: true,
            ..Default::default()
        };
        GrokHttpPool::new().execute(&spec, body).await.unwrap();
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

    fn names(lines: Vec<String>) -> Vec<String> {
        lines
            .iter()
            .map(|l| l.split(':').next().unwrap().to_string())
            .collect()
    }

    /// Headers of a non-streaming `/v1/responses` call as `grok-hub` passes them.
    const HUB_RESPONSES_HEADERS: [&str; 17] = [
        "content-type",
        "user-agent",
        "x-xai-token-auth",
        "x-authenticateresponse",
        "x-grok-client-mode",
        "x-grok-client-version",
        "x-grok-user-id",
        "x-grok-conv-group-id",
        "x-grok-client-identifier",
        "authorization",
        "x-grok-conv-id",
        "x-grok-req-id",
        "x-grok-model-override",
        "x-grok-session-id",
        "x-grok-agent-id",
        "x-grok-turn-idx",
        "accept",
    ];

    fn hub_responses_headers() -> Vec<(String, String)> {
        HUB_RESPONSES_HEADERS
            .iter()
            .map(|n| {
                let value = if *n == "content-type" {
                    "application/json"
                } else {
                    "v"
                };
                (n.to_string(), value.to_string())
            })
            .collect()
    }

    #[tokio::test]
    async fn bridge_requests_keep_the_order_of_the_hub_and_end_with_the_encodings() {
        let small = names(wire_header_lines(hub_responses_headers(), true).await);
        assert_eq!(small[..17], HUB_RESPONSES_HEADERS);
        assert_eq!(small[17..], ["accept-encoding"]);

        // Internal headers in front or in between must not disturb the order.
        let mut input = hub_responses_headers();
        input.insert(0, ("x-sub2api-grok-pool-size".into(), "0".into()));
        input.insert(5, ("x-sub2api-grok-pool-ttl-min".into(), "5".into()));
        input.push(("x-grok-doom-loop-check".into(), "1024".into()));
        input.push(("x-grok-exact-repetition-check".into(), "64".into()));
        let large = Bytes::from(vec![b' '; 64 * 1024]);
        let compressed = names(wire_header_lines_with_body(input, true, large.clone()).await);
        assert_eq!(compressed[..17], HUB_RESPONSES_HEADERS);
        assert_eq!(
            compressed[17..],
            [
                "x-grok-doom-loop-check",
                "x-grok-exact-repetition-check",
                "content-encoding",
                "accept-encoding"
            ]
        );

        let exact = names(wire_header_lines_with_body(hub_responses_headers(), true, large).await);
        assert_eq!(exact[..17], HUB_RESPONSES_HEADERS);
        assert_eq!(exact[9], "authorization");
        assert_eq!(exact[17..], ["content-encoding", "accept-encoding"]);
    }

    #[tokio::test]
    async fn bridge_requests_are_deduplicated_and_completed() {
        let lines = wire_header_lines(
            pairs(&[
                ("Accept-Encoding", "identity"),
                ("x-zeta", "1"),
                ("cookie", "a=b"),
                ("content-length", "999"),
                ("Connection", "close"),
                ("host", "elsewhere.example"),
                ("X-Alpha", "2"),
                ("X-Zeta", "3"),
                ("authorization", "Bearer t"),
            ]),
            true,
        )
        .await;
        assert_eq!(
            lines,
            [
                "x-zeta: 3",
                "cookie: a=b",
                "x-alpha: 2",
                "authorization: Bearer t",
                "accept: */*",
                "accept-encoding: identity",
            ]
        );
    }

    #[tokio::test]
    async fn standalone_wire_order_does_not_depend_on_input_order() {
        let want: Vec<&str> = CLI_HEADER_ORDER
            .iter()
            .map(|n| if *n == OTHERS { "x-custom-one" } else { n })
            .collect();
        let input: Vec<(String, String)> = want
            .iter()
            .filter(|n| **n != "accept-encoding")
            .map(|n| (n.to_string(), "v".to_string()))
            .collect();
        for shift in 0..input.len() {
            let mut rotated = input.clone();
            rotated.rotate_left(shift);
            if shift % 2 == 1 {
                rotated.reverse();
            }
            let sent = names(wire_header_lines(rotated, false).await);
            assert_eq!(sent, want, "shift {shift}");
        }

        // Unknown headers keep their relative order.
        let two = pairs(&[("x-zeta", "1"), ("x-alpha", "2"), ("content-type", "v")]);
        let sent = names(wire_header_lines(two, false).await);
        assert_eq!(
            sent,
            [
                "content-type",
                "accept",
                "x-zeta",
                "x-alpha",
                "accept-encoding"
            ]
        );
    }

    #[tokio::test]
    async fn browser_requests_get_no_default_encoding() {
        let input = pairs(&[
            ("user-agent", "Mozilla/5.0 (Macintosh)"),
            ("content-type", "application/x-www-form-urlencoded"),
            ("cookie", "sso=x"),
        ]);
        let [ua, form, cookie] = [
            "user-agent: Mozilla/5.0 (Macintosh)",
            "content-type: application/x-www-form-urlencoded",
            "cookie: sso=x",
        ];
        let accept = "accept: */*";
        assert_eq!(
            wire_header_lines(input.clone(), true).await,
            [ua, form, cookie, accept]
        );
        assert_eq!(
            wire_header_lines(input, false).await,
            [ua, accept, form, cookie]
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
            "x-grok-user-id",
            "x-userid",
            "x-xai-token-auth",
            "x-authenticateresponse",
            "accept",
        ];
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
