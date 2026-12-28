//! Official Codex HTTP and WebSocket wire header ordering tables and endpoint classifiers.

use http::{HeaderMap, HeaderName, HeaderValue};
use url::Url;

pub const ACCOUNTS_CHECK_PATH: &str = "/backend-api/wham/accounts/check";
const WHAM_PATH_PREFIX: &str = "/backend-api/wham/";

/// Sticky per-turn routing state header shared across HTTP and WebSocket metadata.
pub(crate) const TURN_STATE_HEADER: &str = "x-codex-turn-state";

/// Internal loopback observation correlation context header (`sub2api-codex-cli serve`).
pub(crate) const OBS_CTX_HEADER: &str = "x-sub2api-codex-obs-ctx";

/// Internal bridge header selecting the outbound HTTP TLS backend (`"rustls"` or `"native"`).
pub(crate) const TLS_PROFILE_HEADER: &str = "x-sub2api-codex-tls-profile";

/// Internal bridge header asking `sub2api-codex-cli` to frame a 2xx Codex
/// `/backend-api/codex/images/{generations,edits}` JSON reply as OpenAI
/// `image_generation.completed` / `image_edit.completed` SSE.
pub(crate) const IMAGE_STREAM_HEADER: &str = "x-sub2api-codex-image-stream";

/// What codex-rs' reqwest sends: tower-http `Decompression` with the `gzip`
/// and `zstd` features (`AcceptEncoding::to_header_value`), added only when the
/// request has no `accept-encoding`.
pub(crate) const OFFICIAL_ACCEPT_ENCODING: &str = "zstd,gzip";

/// True when `name` is an internal `x-sub2api-*` bridge/plugin header (ASCII
/// case-insensitive). Bridge requests strip every matching header before wire
/// serialization so internal metadata never leaks to any upstream host.
pub(crate) fn is_internal_sub2api_header(name: &str) -> bool {
    name.trim()
        .get(..10)
        .is_some_and(|prefix| prefix.eq_ignore_ascii_case("x-sub2api-"))
}

/// Case-insensitively looks up the first `(name, value)` header pair and returns
/// its trimmed value when non-empty.
pub(crate) fn find_pair_header_ci<'a>(
    headers: &'a [(String, String)],
    name: &str,
) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

/// Case-insensitively removes all occurrences of `name` from `headers`, returning
/// the first matching trimmed value when non-empty.
pub(crate) fn take_pair_header_ci(
    headers: &mut Vec<(String, String)>,
    name: &str,
) -> Option<String> {
    let value = find_pair_header_ci(headers, name).map(ToString::to_string);
    headers.retain(|(k, _)| !k.trim().eq_ignore_ascii_case(name));
    value
}

/// Looks up `name` in `headers` and returns its trimmed UTF-8 value when non-empty.
pub(crate) fn header_map_trimmed(headers: &HeaderMap, name: &str) -> Option<String> {
    headers
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

const FOREIGN_CLIENT_SDK_PREFIXES: &[&str] = &[
    "x-claude-",
    "anthropic-",
    "x-stainless-",
    "x-goog-",
    "cf-",
    "x-forwarded-",
];

const BLOCKED_TRACE_AND_CORRELATION_HEADERS: &[&str] = &[
    "traceparent",
    "tracestate",
    "baggage",
    "sentry-trace",
    "oai-device-id",
    "oai-client-session",
    "cf-ray",
    "cf-ipcountry",
    "cf-visitor",
    "cf-connecting-ip",
    "accept-language",
    "x-forwarded-for",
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

/// True when `name` is a non-Codex foreign client SDK or edge/proxy header
/// (`x-claude-*`, `anthropic-*`, `x-stainless-*`, `x-goog-*`, `cf-*`,
/// `x-forwarded-*`) or a downstream tracing, reverse-proxy IP, browser-language,
/// or client/edge-correlation header (`BLOCKED_TRACE_AND_CORRELATION_HEADERS`).
/// Bridge HTTP and WebSocket requests strip these before wire serialization so
/// cross-protocol or failover sessions never leak downstream correlation headers
/// to `chatgpt.com`.
pub(crate) fn is_foreign_client_sdk_header(name: &str) -> bool {
    let trimmed = name.trim();
    FOREIGN_CLIENT_SDK_PREFIXES.iter().any(|p| {
        trimmed
            .get(..p.len())
            .is_some_and(|prefix| prefix.eq_ignore_ascii_case(p))
    }) || BLOCKED_TRACE_AND_CORRELATION_HEADERS
        .iter()
        .any(|h| trimmed.eq_ignore_ascii_case(h))
}

fn header_rank(order: &[&str], name: &str, unknown_rank: usize) -> usize {
    let Some(i) = order.iter().position(|n| *n == name) else {
        return unknown_rank * 2 + 1;
    };
    if i < unknown_rank {
        i * 2
    } else {
        i * 2 + 2
    }
}

/// Orders `headers` by `order`; names missing from `order` keep their relative
/// order right after `unknown_after`. Values of one name stay in input order.
pub(crate) fn order_headers(
    headers: &HeaderMap,
    order: &[&str],
    unknown_after: &str,
) -> Vec<(HeaderName, HeaderValue)> {
    let unknown_rank = order
        .iter()
        .position(|n| *n == unknown_after)
        .map_or(order.len(), |i| i + 1);
    let mut ranked: Vec<(usize, usize, HeaderName, HeaderValue)> = headers
        .iter()
        .enumerate()
        .map(|(seq, (name, value))| {
            let rank = header_rank(order, name.as_str(), unknown_rank);
            (rank, seq, name.clone(), value.clone())
        })
        .collect();
    ranked.sort_by_key(|(rank, seq, _, _)| (*rank, *seq));
    ranked.into_iter().map(|(_, _, n, v)| (n, v)).collect()
}

fn rebuild_ordered_map(headers: &HeaderMap, order: &[&str], unknown_after: &str) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in order_headers(headers, order, unknown_after) {
        out.append(name, value);
    }
    out
}

/// Insertion order of the official Responses WebSocket handshake headers
/// (`codex-rs` `rust-v0.180.0`).
pub(crate) const WS_HEADER_ORDER: &[&str] = &[
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-codex-routing-hint",
    "x-oai-attestation",
    "openai-beta",
    "x-responsesapi-include-timing-metrics",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
];
pub(crate) const WS_UNKNOWN_AFTER: &str = "tracestate";

/// Insertion order of an official `POST /backend-api/codex/responses` request
/// (`codex-rs` `rust-v0.180.0`).
pub(crate) const HTTP_HEADER_ORDER: &[&str] = &[
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    "x-codex-exclude",
    "x-codex-beta-features",
    TURN_STATE_HEADER,
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-oai-attestation",
    "x-openai-internal-codex-responses-lite",
    "x-codex-routing-hint",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "accept",
    "content-encoding",
    "content-type",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_codex_http_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, HTTP_HEADER_ORDER, "thread-id")
}

/// Insertion order of the official `/backend-api/wham/*` requests.
pub(crate) const WHAM_HEADER_ORDER: &[&str] = &[
    "user-agent",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "x-openai-codex-luna-reserve",
    "cache-control",
    "content-type",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_wham_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, WHAM_HEADER_ORDER, "cache-control")
}

pub(crate) fn is_wham_request(url: &Url) -> bool {
    url.path().starts_with(WHAM_PATH_PREFIX)
}

/// Official insertion order for `POST /backend-api/codex/analytics-events/events`.
pub(crate) const ANALYTICS_HEADER_ORDER: &[&str] = &[
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "content-type",
    "x-openai-product-sku",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_analytics_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(
        &headers,
        ANALYTICS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    )
}

pub(crate) fn is_analytics_events_request(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/codex/analytics-events/events")
}

/// Official insertion order for `GET /backend-api/codex/models`.
pub(crate) const MODELS_HEADER_ORDER: &[&str] = &[
    "version",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_models_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(
        &headers,
        MODELS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    )
}

pub(crate) fn is_models_request(url: &Url) -> bool {
    url.path().trim_end_matches('/').ends_with("/codex/models")
}

/// Official insertion order for `POST https://ab.chatgpt.com/otlp/v1/metrics`.
pub(crate) const OTLP_METRICS_HEADER_ORDER: &[&str] = &[
    "statsig-api-key",
    "content-encoding",
    "content-type",
    "user-agent",
    "accept",
    "accept-encoding",
];

pub(crate) fn order_otlp_metrics_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, OTLP_METRICS_HEADER_ORDER, "user-agent")
}

pub(crate) fn is_otlp_metrics_endpoint(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/otlp/v1/metrics")
}

/// Official insertion order for `https://ab.chatgpt.com/v1/*` (`oai-statsig-rust-client` 0.1.1
/// via `codex-rs/statsig`, which sends only `content-type: application/json` and
/// `accept-encoding: identity` before `reqwest::Client` merges its default `accept: */*`).
pub(crate) const STATSIG_HEADER_ORDER: &[&str] = &["content-type", "accept-encoding"];

pub(crate) fn order_statsig_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, STATSIG_HEADER_ORDER, "accept-encoding")
}

pub(crate) fn is_statsig_api_endpoint(url: &Url) -> bool {
    if is_otlp_metrics_endpoint(url) {
        return false;
    }
    let p = url.path().trim_end_matches('/');
    if url
        .host_str()
        .is_some_and(|h| h.eq_ignore_ascii_case("ab.chatgpt.com"))
        && (p == "/v1" || p.starts_with("/v1/"))
    {
        return true;
    }
    matches!(
        p,
        "/v1/initialize"
            | "/v1/rgstr"
            | "/v1/sdk_exception"
            | "/v1/get_id_lists"
            | "/v1/download_config_specs"
    )
}

/// Official insertion order for `POST /backend-api/codex/images/{generations,edits}`
/// and `/api/codex/images/*` (`codex-api/src/endpoint/images.rs` `EndpointSession`).
pub(crate) const IMAGES_HEADER_ORDER: &[&str] = &[
    "version",
    "x-codex-image-turn-id",
    "x-codex-turn-metadata",
    "content-type",
    "accept",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "x-openai-account-routing-override",
    "originator",
    "user-agent",
    "accept-encoding",
    "cookie",
    "content-length",
    "host",
];

pub(crate) fn order_images_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, IMAGES_HEADER_ORDER, "user-agent")
}

pub(crate) fn is_images_endpoint(url: &Url) -> bool {
    url.path().trim_end_matches('/').contains("/codex/images/")
}

/// Official insertion order for `auth.openai.com` OAuth and device-auth requests.
pub(crate) const AUTH_HEADER_ORDER: &[&str] = &[
    "content-type",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "traceparent",
    "tracestate",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_auth_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, AUTH_HEADER_ORDER, "tracestate")
}

pub(crate) fn is_auth_request(url: &Url) -> bool {
    if url
        .host_str()
        .is_some_and(|h| h.eq_ignore_ascii_case("auth.openai.com"))
    {
        return true;
    }
    let p = url.path().trim_end_matches('/');
    matches!(p, "/oauth/token" | "/oauth/revoke") || p.starts_with("/api/accounts/deviceauth/")
}

#[cfg(test)]
mod tests {
    use bytes::Bytes;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    use super::*;
    use crate::http_client::{CodexHttpPool, HttpRequestSpec};
    use crate::ws_upstream::{build_handshake_headers, prepare};

    #[test]
    fn blocks_foreign_sdk_prefixes_and_trace_correlation_headers_without_touching_codex_headers() {
        for blocked in [
            "traceparent",
            "TraceParent",
            " TRACEPARENT ",
            "tracestate",
            "TraceState",
            "baggage",
            "Baggage",
            "sentry-trace",
            "Sentry-Trace",
            "oai-device-id",
            "OAI-Device-Id",
            "oai-client-session",
            "OAI-Client-Session",
            "cf-ray",
            "CF-Ray",
            "cf-ipcountry",
            "CF-IPCountry",
            "cf-visitor",
            "CF-Visitor",
            "CF-Connecting-IP",
            "cf-worker",
            "CF-EW-Via",
            "Accept-Language",
            "X-Forwarded-For",
            "x-forwarded-host",
            "X-Forwarded-Proto",
            "X-Real-IP",
            "X-Client-IP",
            "True-Client-IP",
            "Forwarded",
            "X-Request-Id",
            "X-Correlation-Id",
            "X-B3-TraceId",
            "X-B3-SpanId",
            "X-Amzn-Trace-Id",
            "x-claude-code-session-id",
            "Anthropic-Beta",
            "x-stainless-os",
            "X-Goog-Api-Client",
        ] {
            assert!(
                is_foreign_client_sdk_header(blocked),
                "expected {blocked:?} blocked"
            );
        }

        for order in [
            WS_HEADER_ORDER,
            HTTP_HEADER_ORDER,
            WHAM_HEADER_ORDER,
            ANALYTICS_HEADER_ORDER,
            MODELS_HEADER_ORDER,
            OTLP_METRICS_HEADER_ORDER,
            STATSIG_HEADER_ORDER,
            IMAGES_HEADER_ORDER,
            AUTH_HEADER_ORDER,
        ] {
            for &hdr in order {
                if matches!(hdr, "traceparent" | "tracestate") {
                    continue;
                }
                assert!(
                    !is_foreign_client_sdk_header(hdr),
                    "official Codex outbound header {hdr:?} must never be blocked"
                );
            }
        }
        assert!(!is_foreign_client_sdk_header("traceparent-custom"));
        assert!(!is_foreign_client_sdk_header("oai-device-id-extra"));
        assert!(!is_foreign_client_sdk_header("x-client-request-id"));
    }

    #[tokio::test]
    async fn http_and_ws_bridge_filters_strip_all_blocked_trace_and_correlation_headers() {
        let mut headers = vec![
            ("authorization".to_string(), "Bearer tok".to_string()),
            ("chatgpt-account-id".to_string(), "acct-1".to_string()),
            ("originator".to_string(), "codex-tui".to_string()),
            ("user-agent".to_string(), "codex-tui/0.180.0".to_string()),
            ("thread-id".to_string(), "th-1".to_string()),
        ];
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS {
            headers.push((blocked.to_ascii_uppercase(), "leak-val".to_string()));
        }
        let extra_prefix_blocked = [
            "x-forwarded-host",
            "x-forwarded-proto",
            "cf-worker",
            "cf-ew-via",
        ];
        for &blocked in &extra_prefix_blocked {
            headers.push((blocked.to_ascii_uppercase(), "leak-val".to_string()));
        }

        // 1. WebSocket bridge prepare() and build_handshake_headers().
        let ws_spec = HttpRequestSpec {
            method: "GET".into(),
            url: "ws://127.0.0.1:9/backend-api/codex/responses".into(),
            headers: headers.clone(),
            allow_private: true,
            from_bridge: true,
            ..Default::default()
        };
        let prepared = prepare(&ws_spec).unwrap();
        let mut raw_map = HeaderMap::new();
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS
            .iter()
            .chain(extra_prefix_blocked.iter())
        {
            assert!(!prepared.logical_headers.contains_key(blocked));
            raw_map.insert(
                HeaderName::from_static(blocked),
                HeaderValue::from_static("leak-val"),
            );
        }
        raw_map.insert(
            HeaderName::from_static("thread-id"),
            HeaderValue::from_static("th-1"),
        );
        let hs = build_handshake_headers(&raw_map, None);
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS
            .iter()
            .chain(extra_prefix_blocked.iter())
        {
            assert!(!hs.contains_key(blocked));
        }
        assert_eq!(hs.get("thread-id").unwrap(), "th-1");

        // 2. HTTP bridge CodexHttpPool::execute().
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let srv = tokio::spawn(async move {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut buf = Vec::new();
            let mut tmp = [0u8; 2048];
            while !buf.windows(4).any(|w| w == b"\r\n\r\n") {
                let n = sock.read(&mut tmp).await.unwrap();
                if n == 0 {
                    break;
                }
                buf.extend_from_slice(&tmp[..n]);
            }
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                .await
                .unwrap();
            String::from_utf8(buf).unwrap()
        });
        let http_spec = HttpRequestSpec {
            method: "POST".into(),
            url: format!("http://{addr}/backend-api/codex/responses"),
            headers,
            allow_private: true,
            from_bridge: true,
            ..Default::default()
        };
        let resp = CodexHttpPool::new()
            .execute(&http_spec, Bytes::from_static(b"{}"))
            .await
            .unwrap();
        assert_eq!(resp.status(), 200);
        let wire_head = srv.await.unwrap().to_ascii_lowercase();
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS
            .iter()
            .chain(extra_prefix_blocked.iter())
        {
            assert!(
                !wire_head.contains(&format!("\r\n{blocked}:")),
                "HTTP bridge leaked {blocked} on wire: {wire_head}"
            );
        }
        assert!(wire_head.contains("\r\nthread-id: th-1\r\n"));
    }
}
