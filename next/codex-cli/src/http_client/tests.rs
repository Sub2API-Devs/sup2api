use std::io::Cursor;
use std::net::IpAddr;

use reqwest::dns::Resolve;

use super::*;
use crate::scope::resolve_account_scope;

#[test]
fn compresses_codex_responses_post_when_uncompressed() {
    let spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: "https://chatgpt.com/backend-api/codex/responses".to_string(),
        headers: vec![],
        proxy: None,
        follow_redirects: false,
        allow_private: false,
        allow_private_proxy: false,
        compress_zstd: true,
        cookie_scope: None,
        ephemeral: false,
        from_bridge: true,
    };
    let url = Url::parse(&spec.url).unwrap();
    let body =
        Bytes::from_static(br#"{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}"#);
    assert!(should_compress_zstd(
        &spec,
        &Method::POST,
        &url,
        false,
        &body
    ));
    assert!(!should_compress_zstd(
        &spec,
        &Method::POST,
        &url,
        true,
        &body
    ));

    let mut bridge_json = spec.clone();
    bridge_json.compress_zstd = false;
    bridge_json.headers = vec![(
        "Content-Type".to_string(),
        "application/json; charset=utf-8".to_string(),
    )];
    assert!(should_compress_zstd(
        &bridge_json,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let mut bridge_plain_text = bridge_json.clone();
    bridge_plain_text.headers = vec![("content-type".to_string(), "text/plain".to_string())];
    assert!(!should_compress_zstd(
        &bridge_plain_text,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let mut bridge_no_ct = bridge_json.clone();
    bridge_no_ct.headers.clear();
    assert!(!should_compress_zstd(
        &bridge_no_ct,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let other_url =
        Url::parse("https://chatgpt.com/backend-api/codex/analytics-events/events").unwrap();
    assert!(!should_compress_zstd(
        &bridge_json,
        &Method::POST,
        &other_url,
        false,
        &body
    ));

    let mut standalone = bridge_no_ct;
    standalone.from_bridge = false;
    assert!(should_compress_zstd(
        &standalone,
        &Method::POST,
        &url,
        false,
        &body
    ));
}

#[tokio::test]
async fn guarded_dns_resolver_separates_proxy_from_target_ssrf_and_handles_ipv6_brackets() {
    assert_eq!(
        extract_private_proxy_domain_host(Some("socks5://127.0.0.1:1080"), true),
        None
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("socks5://[::1]:1080"), true),
        None
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("http://Warp-Proxy.Internal.:8080"), true),
        Some("warp-proxy.internal".to_string())
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("http://warp-proxy.internal:8080"), false),
        None
    );

    let resolver = GuardedDnsResolver {
        allow_private_upstream: false,
        allowed_private_proxy_host: Some("localhost".to_string()),
    };

    let pub_v6: Vec<_> = resolver
        .resolve("[2606:4700:4700::1111]".parse().unwrap())
        .await
        .unwrap()
        .collect();
    assert_eq!(pub_v6.len(), 1);
    assert_eq!(
        pub_v6[0].ip(),
        "2606:4700:4700::1111".parse::<IpAddr>().unwrap()
    );

    assert!(resolver.resolve("[::1]".parse().unwrap()).await.is_err());

    assert!(resolver
        .resolve("localhost.".parse().unwrap())
        .await
        .is_ok());
    assert!(resolver
        .resolve("api.localhost".parse().unwrap())
        .await
        .is_err());

    let priv_resolver = GuardedDnsResolver {
        allow_private_upstream: true,
        allowed_private_proxy_host: None,
    };
    let loop_v6: Vec<_> = priv_resolver
        .resolve("[::1]".parse().unwrap())
        .await
        .unwrap()
        .collect();
    assert_eq!(loop_v6[0].ip(), "::1".parse::<IpAddr>().unwrap());
}

#[test]
fn keeps_socks5_and_socks5h_as_configured_and_rejects_bad_proxy_schemes() {
    assert_eq!(
        normalize_proxy_url("socks5://user:pass@127.0.0.1:1080", false, true).unwrap(),
        "socks5://user:pass@127.0.0.1:1080"
    );
    assert_eq!(
        normalize_proxy_url("SOCKS5://[::1]:1080", false, true).unwrap(),
        "socks5://[::1]:1080"
    );
    assert_eq!(
        normalize_proxy_url("SOCKS5H://user:pass@127.0.0.1:1080", false, true).unwrap(),
        "socks5h://user:pass@127.0.0.1:1080"
    );
    assert!(normalize_proxy_url("socks5://127.0.0.1:1080", false, false).is_err());
    assert!(normalize_proxy_url("socks4://1.1.1.1:1080", true, true).is_err());
    assert!(normalize_proxy_url("ftp://1.1.1.1:21", true, true).is_err());
}

#[test]
fn response_headers_vec_strips_hop_by_hop_and_preserves_content_length() {
    let mut hm = HeaderMap::new();
    hm.insert(header::CONTENT_LENGTH, HeaderValue::from_static("42"));
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    for h in [
        "transfer-encoding",
        "connection",
        "keep-alive",
        "proxy-authenticate",
        "proxy-authorization",
        "te",
        "trailers",
        "upgrade",
    ] {
        hm.insert(
            HeaderName::from_bytes(h.as_bytes()).unwrap(),
            HeaderValue::from_static("drop"),
        );
    }
    let pairs = response_headers_vec(&hm);
    assert!(pairs
        .iter()
        .any(|(k, v)| k == "content-length" && v == "42"));
    assert!(pairs
        .iter()
        .any(|(k, v)| k == "content-type" && v == "application/json"));
    assert_eq!(pairs.len(), 2);
}

#[tokio::test]
async fn format_reqwest_error_prefixes_connect_failed_and_includes_source_chain() {
    let tmp_listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let closed_addr = tmp_listener.local_addr().unwrap();
    drop(tmp_listener);

    let pool = CodexHttpPool::new();
    let spec = HttpRequestSpec {
        method: "GET".to_string(),
        url: format!("http://{closed_addr}/healthz"),
        allow_private: true,
        ..Default::default()
    };
    let err = pool.execute(&spec, Bytes::new()).await.unwrap_err();
    assert!(
        err.starts_with("connect failed: "),
        "expected 'connect failed: ' prefix, got: {err}"
    );
    assert!(
        err.matches(": ").count() >= 2,
        "expected causal chain in error, got: {err}"
    );
}

#[test]
fn codex_http_headers_follow_the_official_insertion_order() {
    let shuffled = [
        ("cookie", "__cf_bm=1"),
        ("user-agent", "codex_cli_rs/0.180.0"),
        ("thread-id", "th"),
        ("authorization", "Bearer t"),
        ("content-type", "application/json"),
        ("accept-encoding", "zstd,gzip"),
        ("x-codex-turn-state", "ts"),
        ("x-codex-installation-id", "inst-1"),
        ("originator", "codex_cli_rs"),
        ("session-id", "se"),
        ("x-custom", "1"),
        ("accept", "text/event-stream"),
        ("content-encoding", "zstd"),
        ("version", "0.180.0"),
        ("chatgpt-account-id", "acct"),
        ("x-client-request-id", "th"),
        ("x-codex-window-id", "th:0"),
        ("x-codex-turn-metadata", "{}"),
        ("x-codex-exclude", "tools,usage.attribution"),
        ("x-codex-beta-features", "remote_compaction_v2"),
        ("x-codex-routing-hint", "model=gpt-6"),
        ("x-codex-exclude-stream-fields", "delta.sequence_number"),
    ];
    let mut map = HeaderMap::new();
    for (k, v) in shuffled {
        map.append(HeaderName::from_static(k), HeaderValue::from_static(v));
    }
    let ordered = order_codex_http_headers(map);
    let names: Vec<&str> = ordered.keys().map(HeaderName::as_str).collect();
    assert_eq!(
        names,
        [
            "version",
            "x-codex-exclude-stream-fields",
            "x-codex-exclude",
            "x-codex-beta-features",
            "x-codex-turn-state",
            "x-codex-window-id",
            "x-codex-turn-metadata",
            "x-codex-routing-hint",
            "x-codex-installation-id",
            "x-client-request-id",
            "session-id",
            "thread-id",
            "x-custom",
            "accept",
            "content-encoding",
            "content-type",
            "authorization",
            "chatgpt-account-id",
            "originator",
            "user-agent",
            "accept-encoding",
            "cookie",
        ]
    );
}

async fn capture_one_request(
    spec_headers: Vec<(String, String)>,
    body: Vec<u8>,
    compress_zstd: bool,
) -> (Vec<String>, String, Vec<u8>) {
    capture_request(
        "POST",
        "/backend-api/codex/responses",
        spec_headers,
        body,
        compress_zstd,
    )
    .await
}

async fn capture_request(
    method: &str,
    path: &str,
    spec_headers: Vec<(String, String)>,
    body: Vec<u8>,
    compress_zstd: bool,
) -> (Vec<String>, String, Vec<u8>) {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let (mut s, _) = l.accept().await.unwrap();
        let mut buf = Vec::new();
        let mut chunk = [0u8; 4096];
        let head_end = loop {
            let n = s.read(&mut chunk).await.unwrap();
            buf.extend_from_slice(&chunk[..n]);
            if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break p + 4;
            }
        };
        let head = String::from_utf8(buf[..head_end].to_vec()).unwrap();
        let len: usize = head
            .lines()
            .find_map(|l| l.strip_prefix("content-length: "))
            .map_or(0, |v| v.trim().parse().unwrap());
        while buf.len() < head_end + len {
            let n = s.read(&mut chunk).await.unwrap();
            buf.extend_from_slice(&chunk[..n]);
        }
        s.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
            .await
            .unwrap();
        (head, buf[head_end..head_end + len].to_vec())
    });
    let spec = HttpRequestSpec {
        method: method.into(),
        url: format!("http://{addr}{path}"),
        headers: spec_headers,
        allow_private: true,
        compress_zstd,
        from_bridge: true,
        ..HttpRequestSpec::default()
    };
    let pool = CodexHttpPool::new();
    let resp = pool.execute(&spec, Bytes::from(body)).await.unwrap();
    assert_eq!(resp.status(), 200);
    let (head, body) = server.await.unwrap();
    let names = head
        .lines()
        .skip(1)
        .filter(|l| !l.is_empty())
        .map(|l| l.split(':').next().unwrap().to_string())
        .collect();
    (names, head, body)
}

#[tokio::test]
async fn bridge_passes_precompressed_zstd_zero_copy_and_compresses_plain_when_requested() {
    let plain = br#"{"model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello hello hello hello"}]}]}"#.to_vec();
    let mut enc = zstd::stream::Encoder::new(Vec::new(), 19).unwrap();
    enc.include_checksum(true).unwrap();
    std::io::Write::write_all(&mut enc, &plain).unwrap();
    let precompressed = enc.finish().unwrap();
    let official = zstd::stream::encode_all(Cursor::new(&plain), 3).unwrap();
    assert_ne!(precompressed, official);

    let headers = vec![
        ("authorization".to_string(), "Bearer t".to_string()),
        ("content-encoding".to_string(), "zstd".to_string()),
        ("content-type".to_string(), "application/json".to_string()),
        ("accept-encoding".to_string(), "gzip, zstd".to_string()),
        ("thread-id".to_string(), "th".to_string()),
        ("version".to_string(), "0.180.0".to_string()),
        (
            "x-sub2api-codex-obs-ctx".to_string(),
            r#"{"account_id":42,"proxy_fp":"direct"}"#.to_string(),
        ),
        ("X-Sub2Api-Custom-Internal".to_string(), "drop".to_string()),
        ("cookie".to_string(), "__cf_bm=a".to_string()),
        ("cookie".to_string(), "__oailb=b".to_string()),
    ];
    let (names, head, body) = capture_one_request(headers, precompressed.clone(), false).await;
    assert_eq!(
        body, precompressed,
        "pre-compressed zstd body must be sent zero-copy"
    );
    assert!(
        !head.to_ascii_lowercase().contains("x-sub2api-"),
        "x-sub2api-* headers must never leak upstream: {head}"
    );
    assert!(
        head.contains("\r\ncookie: __cf_bm=a; __oailb=b\r\n"),
        "multiple cookie headers must be merged into one at the end: {head}"
    );
    assert!(
        head.contains("\r\naccept-encoding: gzip, zstd\r\n"),
        "{head}"
    );
    assert!(head.contains("\r\ncontent-encoding: zstd\r\n"));
    let pos = |n: &str| names.iter().position(|x| x == n).unwrap();
    assert!(pos("version") < pos("thread-id"));
    assert!(pos("thread-id") < pos("content-encoding"));
    assert!(pos("content-encoding") < pos("content-type"));
    assert!(pos("content-type") < pos("authorization"));
    assert!(pos("authorization") < pos("accept-encoding"));
    assert!(pos("accept-encoding") < pos("cookie"));

    let headers = vec![("thread-id".to_string(), "th".to_string())];
    let (_, head, body) = capture_one_request(headers, plain.clone(), true).await;
    assert_eq!(body, official);
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );

    let with_cm = br#"{"model":"gpt-6","stream":true,"input":[],"client_metadata":{"a":"1","b":"2","__sub2api_obs_ctx":"{\"turn_id\":\"t1\"}"}}"#.to_vec();
    let (_, head_cm, body_cm) = capture_one_request(
        vec![("content-type".to_string(), "application/json".to_string())],
        with_cm,
        false,
    )
    .await;
    assert!(
        head_cm.contains("\r\ncontent-encoding: zstd\r\n"),
        "{head_cm}"
    );
    let decoded_cm = zstd::stream::decode_all(Cursor::new(&body_cm)).unwrap();
    let parsed_cm: serde_json::Value = serde_json::from_slice(&decoded_cm).unwrap();
    assert_eq!(parsed_cm["client_metadata"]["a"], "1");
    assert_eq!(parsed_cm["client_metadata"]["b"], "2");
    assert!(parsed_cm["client_metadata"]
        .get("__sub2api_obs_ctx")
        .is_none());
}

#[tokio::test]
async fn analytics_models_otlp_and_statsig_endpoints_match_official_wire_fingerprints() {
    let analytics_shuffled = vec![
        ("cookie".into(), "__cf_bm=bm1".into()),
        ("accept".into(), "*/*".into()),
        ("chatgpt-account-id".into(), "acct-1".into()),
        ("authorization".into(), "Bearer tok".into()),
        ("content-type".into(), "application/json".into()),
        ("x-openai-product-sku".into(), "codex".into()),
        ("user-agent".into(), "codex-tui/0.180.0".into()),
        ("originator".into(), "codex-tui".into()),
        ("x-openai-fedramp".into(), "true".into()),
        ("x-openai-internal-codex-residency".into(), "us".into()),
        (
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":1}"#.into(),
        ),
        ("x-claude-code-session-id".into(), "must-strip".into()),
        ("anthropic-beta".into(), "must-strip".into()),
        ("x-stainless-os".into(), "must-strip".into()),
        ("x-goog-api-client".into(), "must-strip".into()),
    ];
    let (names, head, body) = capture_request(
        "POST",
        "/backend-api/codex/analytics-events/events",
        analytics_shuffled,
        br#"{"events":[]}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(body, br#"{"events":[]}"#);
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert!(!head.to_ascii_lowercase().contains("x-claude-"));
    assert!(!head.to_ascii_lowercase().contains("anthropic-"));
    assert!(!head.to_ascii_lowercase().contains("x-stainless-"));
    assert!(!head.to_ascii_lowercase().contains("x-goog-"));
    assert_eq!(
        names,
        [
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
            "host",
            "content-length",
        ],
        "{head}"
    );

    let models_shuffled = vec![
        ("cookie".into(), "__cf_bm=bm1".into()),
        ("accept".into(), "*/*".into()),
        ("user-agent".into(), "codex-tui/0.180.0".into()),
        ("originator".into(), "codex-tui".into()),
        ("chatgpt-account-id".into(), "acct-1".into()),
        ("authorization".into(), "Bearer tok".into()),
        ("x-sub2api-any".into(), "secret".into()),
    ];
    let (names, head, _) = capture_request(
        "GET",
        "/backend-api/codex/models?client_version=0.180.0",
        models_shuffled,
        Vec::new(),
        false,
    )
    .await;
    assert!(!head.to_ascii_lowercase().contains("version:"));
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert_eq!(
        names,
        [
            "authorization",
            "chatgpt-account-id",
            "originator",
            "user-agent",
            "accept",
            "accept-encoding",
            "cookie",
            "host",
        ],
        "{head}"
    );

    let otlp_plain = br#"{"resourceMetrics":[{"scopeMetrics":[]}]}"#.to_vec();
    let expected_otlp_zstd = zstd::bulk::compress(&otlp_plain, 0).unwrap();
    let streaming_zstd = zstd::stream::encode_all(Cursor::new(&otlp_plain), 3).unwrap();
    assert_eq!(streaming_zstd[4], 0x00);
    assert_ne!(
        expected_otlp_zstd[4] & 0x20,
        0,
        "zstd::bulk::compress must set Single_Segment_Flag"
    );
    let otlp_shuffled = vec![
        ("accept".into(), "*/*".into()),
        ("user-agent".into(), "OTel-OTLP-Exporter-Rust/0.31.0".into()),
        ("content-type".into(), "application/json".into()),
        ("statsig-api-key".into(), "client-key".into()),
        ("content-length".into(), "99999".into()),
        ("X-SUB2API-INTERNAL".into(), "never".into()),
    ];
    let (names, head, body) =
        capture_request("POST", "/otlp/v1/metrics", otlp_shuffled, otlp_plain, false).await;
    assert_eq!(body, expected_otlp_zstd);
    assert_eq!(body[4], expected_otlp_zstd[4]);
    assert_ne!(body[4], 0x00);
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert!(
        !head.contains("99999"),
        "stale content-length must be stripped: {head}"
    );
    assert_eq!(
        names,
        [
            "statsig-api-key",
            "content-encoding",
            "content-type",
            "user-agent",
            "accept",
            "accept-encoding",
            "host",
            "content-length",
        ],
        "{head}"
    );
    assert!(head.contains("\r\ncontent-encoding: zstd\r\n"), "{head}");
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );
}

#[tokio::test]
async fn models_analytics_and_accounts_check_use_fresh_connections_while_wham_reuses_keep_alive() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let accepted = Arc::new(AtomicUsize::new(0));
    let accepted_srv = accepted.clone();

    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            accepted_srv.fetch_add(1, Ordering::SeqCst);
            tokio::spawn(async move {
                let mut buf = Vec::new();
                let mut tmp = [0u8; 4096];
                loop {
                    let head_end = loop {
                        if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                            break Some(p + 4);
                        }
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => break None,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    };
                    let Some(head_end) = head_end else {
                        break;
                    };
                    let head = String::from_utf8_lossy(&buf[..head_end]);
                    let len: usize = head
                        .lines()
                        .find_map(|l| {
                            let (k, v) = l.split_once(':')?;
                            k.trim()
                                .eq_ignore_ascii_case("content-length")
                                .then(|| v.trim().parse().ok())
                                .flatten()
                        })
                        .unwrap_or(0);
                    while buf.len() < head_end + len {
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => return,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    }
                    buf.drain(..head_end + len);
                    if sock
                        .write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
            });
        }
    });

    let pool = CodexHttpPool::new();
    let mk_spec =
        |method: &str, path: &str, extra_headers: Vec<(String, String)>| HttpRequestSpec {
            method: method.into(),
            url: format!("http://{addr}{path}"),
            headers: extra_headers,
            allow_private: true,
            cookie_scope: Some("account:1".into()),
            from_bridge: true,
            ..Default::default()
        };

    for _ in 0..2 {
        let r = pool
            .execute(
                &mk_spec("GET", "/backend-api/wham/usage", vec![]),
                Bytes::new(),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
    }
    assert_eq!(accepted.load(Ordering::SeqCst), 1);

    for (idx, (method, path, body)) in [
        (
            "GET",
            "/backend-api/codex/models?client_version=0.180.0",
            &b""[..],
        ),
        (
            "GET",
            "/backend-api/codex/models?client_version=0.180.0",
            &b""[..],
        ),
        (
            "POST",
            "/backend-api/codex/analytics-events/events",
            &b"{\"events\":[]}"[..],
        ),
        (
            "POST",
            "/backend-api/codex/analytics-events/events",
            &b"{\"events\":[]}"[..],
        ),
        ("GET", ACCOUNTS_CHECK_PATH, &b""[..]),
    ]
    .into_iter()
    .enumerate()
    {
        let r = pool
            .execute(&mk_spec(method, path, vec![]), Bytes::from_static(body))
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        assert_eq!(
            accepted.load(Ordering::SeqCst),
            2 + idx,
            "expected fresh connection on {method} {path}"
        );
    }

    let r = pool
        .execute(
            &mk_spec(
                "POST",
                "/backend-api/codex/responses",
                vec![
                    ("content-type".into(), "text/plain".into()),
                    ("content-length".into(), "999999".into()),
                ],
            ),
            Bytes::from_static(
                br#"{"model":"gpt-6","input":[],"client_metadata":{"a":"1","__sub2api_obs_ctx":"{}"}}"#,
            ),
        )
        .await
        .unwrap();
    assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
}

#[tokio::test]
async fn wham_requests_have_the_official_header_order() {
    let shuffled = vec![
        ("accept".to_string(), "*/*".to_string()),
        ("x-openai-codex-luna-reserve".to_string(), "1".to_string()),
        ("chatgpt-account-id".to_string(), "acct".to_string()),
        ("authorization".to_string(), "Bearer t".to_string()),
        ("user-agent".to_string(), "codex-tui/0.180.0".to_string()),
    ];
    let (names, head, body) = capture_request(
        "GET",
        "/backend-api/wham/usage",
        shuffled.clone(),
        Vec::new(),
        false,
    )
    .await;
    assert!(body.is_empty());
    assert!(
        head.starts_with("GET /backend-api/wham/usage HTTP/1.1\r\n"),
        "{head}"
    );
    assert_eq!(
        names,
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "x-openai-codex-luna-reserve",
            "accept",
            "accept-encoding",
            "host",
        ],
        "{head}"
    );
    assert!(head.contains("\r\naccept: */*\r\n"), "{head}");
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );
    let list: Vec<_> = shuffled
        .iter()
        .filter(|(k, _)| k != "x-openai-codex-luna-reserve")
        .cloned()
        .collect();
    let (names, _, _) = capture_request(
        "GET",
        "/backend-api/wham/rate-limit-reset-credits",
        list.clone(),
        Vec::new(),
        false,
    )
    .await;
    assert_eq!(
        names,
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "accept",
            "accept-encoding",
            "host",
        ]
    );
    let mut consume = list.clone();
    consume.insert(
        0,
        ("content-type".to_string(), "application/json".to_string()),
    );
    let (names, _, body) = capture_request(
        "POST",
        "/backend-api/wham/rate-limit-reset-credits/consume",
        consume,
        br#"{"redeem_request_id":"x"}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(body, br#"{"redeem_request_id":"x"}"#);
    assert_eq!(
        &names[..6],
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "content-type",
            "accept",
            "accept-encoding",
        ],
        "{names:?}"
    );
    let (names, _, _) = capture_request("GET", "/backend-api/other", list, Vec::new(), false).await;
    assert_eq!(names[0], "accept", "{names:?}");

    let auth_shuffled = vec![
        ("user-agent".into(), "codex-tui/0.180.0".into()),
        ("accept".into(), "application/json".into()),
        ("originator".into(), "codex-tui".into()),
        ("content-type".into(), "application/json".into()),
    ];
    let (auth_names, _, _) = capture_request(
        "POST",
        "/oauth/token",
        auth_shuffled,
        br#"{"grant_type":"refresh_token"}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(
        auth_names,
        [
            "content-type",
            "originator",
            "user-agent",
            "accept",
            "accept-encoding",
            "host",
            "content-length",
        ]
    );
}

#[tokio::test]
async fn bridge_pool_uses_fresh_auth_conns_and_blocks_same_host_private_target() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let pool = CodexHttpPool::new_bridge();
    assert_eq!(
        std::mem::size_of::<CodexHttpPool>(),
        std::mem::size_of::<(
            Cache<PoolKey, reqwest::Client>,
            Cache<(PoolKey, String), reqwest::Client>,
        )>(),
        "CodexHttpPool must hold only pure stateless transport client caches"
    );

    let same_host_localhost = HttpRequestSpec {
        method: "GET".into(),
        url: "http://localhost:9000/admin".into(),
        proxy: Some("http://localhost:8080".into()),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    };
    let err_lh = pool
        .execute(&same_host_localhost, Bytes::new())
        .await
        .unwrap_err();
    assert!(
        err_lh.contains("private or non-public upstream address is not allowed"),
        "{err_lh}"
    );

    let same_host_ip = HttpRequestSpec {
        method: "GET".into(),
        url: "http://127.0.0.1:9000/admin".into(),
        proxy: Some("socks5://127.0.0.1:1080".into()),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    };
    let err_ip = pool.execute(&same_host_ip, Bytes::new()).await.unwrap_err();
    assert!(
        err_ip.contains("private or non-public upstream address is not allowed"),
        "{err_ip}"
    );

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        for _ in 0..2 {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 2048];
            let _ = sock.read(&mut buf).await;
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                .await
                .unwrap();
        }
    });

    let auth_spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{addr}/oauth/token"),
        headers: vec![("content-type".into(), "application/json".into())],
        allow_private: true,
        cookie_scope: Some("acct:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let auth_resp = pool
        .execute(&auth_spec, Bytes::from_static(b"{}"))
        .await
        .unwrap();
    assert_eq!(auth_resp.status().as_u16(), 200);
    assert_eq!(
        pool.clients.iter().count(),
        0,
        "auth/oauth requests must use fresh_connection and never cache in pool.clients"
    );

    let wham_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("http://{addr}/backend-api/wham/usage"),
        headers: vec![("authorization".into(), "Bearer tok".into())],
        allow_private: true,
        cookie_scope: Some("acct:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let wham_resp = pool.execute(&wham_spec, Bytes::new()).await.unwrap();
    assert_eq!(wham_resp.status().as_u16(), 200);
    assert_eq!(
        pool.clients.iter().count(),
        1,
        "authenticated /wham/usage should remain cached per account scope"
    );
}

#[tokio::test]
async fn responses_post_reuses_turn_scoped_client_within_same_turn_and_isolates_across_turns() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let accepted = Arc::new(AtomicUsize::new(0));
    let accepted_srv = accepted.clone();

    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            accepted_srv.fetch_add(1, Ordering::SeqCst);
            tokio::spawn(async move {
                let mut buf = Vec::new();
                let mut tmp = [0u8; 4096];
                loop {
                    let head_end = loop {
                        if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                            break Some(p + 4);
                        }
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => break None,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    };
                    let Some(head_end) = head_end else {
                        break;
                    };
                    let head = String::from_utf8_lossy(&buf[..head_end]);
                    let len: usize = head
                        .lines()
                        .find_map(|l| {
                            let (k, v) = l.split_once(':')?;
                            k.trim()
                                .eq_ignore_ascii_case("content-length")
                                .then(|| v.trim().parse().ok())
                                .flatten()
                        })
                        .unwrap_or(0);
                    while buf.len() < head_end + len {
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => return,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    }
                    buf.drain(..head_end + len);
                    if sock
                        .write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
            });
        }
    });

    let pool = CodexHttpPool::new();
    let mk_responses = |headers: Vec<(String, String)>, ephemeral: bool| HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{addr}/backend-api/codex/responses"),
        headers,
        allow_private: true,
        cookie_scope: Some("acct:7".into()),
        ephemeral,
        from_bridge: true,
        ..Default::default()
    };

    let ca = cached_custom_ca().unwrap();
    let key = PoolKey {
        scope: resolve_http_pool_scope(Some("acct:7"), None, None, &[]),
        proxy: None,
        tls: CodexHttpPool::select_tls_backend(!ca.is_empty(), None, &[]),
        custom_ca_hash: ca.hash,
        follow_redirects: false,
        allow_private: true,
        allow_private_proxy: false,
    };

    // Multi-step tool calls within the same turn_id (via x-codex-turn-metadata) check out the
    // turn client while in-flight and reuse one TCP keep-alive socket once cleanly committed.
    for _ in 0..3 {
        let (r, lease) = pool
            .execute_with_lease(
                &mk_responses(
                    vec![(
                        "x-codex-turn-metadata".into(),
                        r#"{"turn_id":"turn-alpha","request_kind":"turn"}"#.into(),
                    )],
                    false,
                ),
                Bytes::from_static(b"{}"),
            )
            .await
            .unwrap();
        assert!(
            pool.turn_clients
                .get(&(key.clone(), "turn-alpha".into()))
                .is_none(),
            "in-flight turn client must be checked out of turn_clients until stream completion"
        );
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        lease.expect("turn lease").commit();
    }
    assert_eq!(
        accepted.load(Ordering::SeqCst),
        1,
        "same turn_id must reuse the cached turn_clients reqwest::Client and TCP keep-alive socket"
    );
    assert_eq!(
        pool.clients.iter().count(),
        0,
        "/codex/responses must never enter the global 90s pool"
    );
    assert!(pool
        .turn_clients
        .get(&(key.clone(), "turn-alpha".into()))
        .is_some());

    // Dropping the lease without committing (simulating an interrupted/errored SSE stream)
    // evicts turn-alpha from turn_clients so the next step opens a fresh connection.
    {
        let (r, uncommitted_lease) = pool
            .execute_with_lease(
                &mk_responses(vec![("turn_id".into(), "turn-alpha".into())], false),
                Bytes::from_static(b"{}"),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        drop(uncommitted_lease);
    }
    assert!(pool
        .turn_clients
        .get(&(key.clone(), "turn-alpha".into()))
        .is_none());

    // A different turn_id gets a strictly isolated reqwest::Client and fresh TCP connection.
    for _ in 0..2 {
        let (r, lease) = pool
            .execute_with_lease(
                &mk_responses(vec![("turn_id".into(), "turn-beta".into())], false),
                Bytes::from_static(b"{}"),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        lease.expect("turn-beta lease").commit();
    }
    assert_eq!(
        accepted.load(Ordering::SeqCst),
        2,
        "different turn_id must be isolated on its own client while reusing within turn-beta"
    );
    assert!(pool
        .turn_clients
        .get(&(key.clone(), "turn-beta".into()))
        .is_some());

    // Missing/empty turn_id or ephemeral=true falls back to one-shot fresh connections.
    for (headers, ephemeral) in [
        (vec![], false),
        (
            vec![(
                "x-codex-turn-metadata".into(),
                r#"{"turn_id":"","request_kind":"prewarm"}"#.into(),
            )],
            false,
        ),
        (vec![("turn_id".into(), "turn-ephemeral".into())], true),
    ] {
        let before = accepted.load(Ordering::SeqCst);
        let (r, lease) = pool
            .execute_with_lease(&mk_responses(headers, ephemeral), Bytes::from_static(b"{}"))
            .await
            .unwrap();
        assert!(lease.is_none());
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        assert_eq!(accepted.load(Ordering::SeqCst), before + 1);
    }
    assert!(pool
        .turn_clients
        .get(&(key, "turn-ephemeral".into()))
        .is_none());
}

#[tokio::test]
async fn tls_selection_pool_scope_default_accept_statsig_and_images_fingerprints() {
    // 1. TLS Option A selection: custom CA > x-sub2api-codex-tls-profile > OS from User-Agent.
    assert_eq!(
        CodexHttpPool::select_tls_backend(
            true,
            Some("native"),
            &[(
                "user-agent".into(),
                "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm".into()
            )]
        ),
        TlsBackend::Rustls
    );
    assert_eq!(
        CodexHttpPool::select_tls_backend(
            false,
            Some("RuStLs"),
            &[(
                "user-agent".into(),
                "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm".into()
            )]
        ),
        TlsBackend::Rustls
    );
    assert_eq!(
        CodexHttpPool::select_tls_backend(
            false,
            Some("NATIVE"),
            &[(
                "user-agent".into(),
                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown".into()
            )]
        ),
        TlsBackend::NativeTls
    );
    assert_eq!(
        CodexHttpPool::select_tls_backend(
            false,
            None,
            &[
                ("X-Sub2api-Codex-Tls-Profile".into(), "rustls".into()),
                (
                    "user-agent".into(),
                    "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm".into()
                ),
            ]
        ),
        TlsBackend::Rustls
    );
    assert_eq!(
        CodexHttpPool::select_tls_backend(false, None, &[]),
        TlsBackend::Rustls,
        "expected default Rustls when no User-Agent or explicit profile header is present"
    );
    for rustls_ua in [
        "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown",
        "codex-tui/0.180.0 (mac_os 15.4.0; arm64) Ghostty",
        "codex_cli_rs/0.180.0 (macOS 15.3.1; arm64) Apple_Terminal/455",
        "codex_cli_rs/0.180.0 (Darwin 24.3.0; arm64) iTerm.app",
        "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
        "codex_cli_rs/0.180.0 (FreeBSD 14.2; x86_64) xterm-256color",
    ] {
        assert_eq!(
            CodexHttpPool::select_tls_backend(
                false,
                None,
                &[("user-agent".into(), rustls_ua.into())]
            ),
            TlsBackend::Rustls,
            "expected Rustls for {rustls_ua}"
        );
    }
    for native_ua in [
        "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
        "codex_cli_rs/0.180.0 (Linux 6.12.0; aarch64) xterm",
        "codex_cli_rs/0.180.0 (Debian 12; x86_64) WezTerm",
        "codex-tui/0.180.0 (Fedora 41.0.0) xterm-256color",
        "codex-tui/0.180.0 (Red_Hat 9.4; x86_64) xterm-256color",
    ] {
        assert_eq!(
            CodexHttpPool::select_tls_backend(
                false,
                None,
                &[("user-agent".into(), native_ua.into())]
            ),
            TlsBackend::NativeTls,
            "expected NativeTls for {native_ua}"
        );
    }

    // 2. HTTP pool scope convergence when explicit cookie_scope / obs_ctx is present,
    //    and auth + ua fallback isolation when cookie_scope is absent.
    let s_tok1 = resolve_http_pool_scope(
        Some("account:42"),
        None,
        Some("socks5://127.0.0.1:1080"),
        &[
            ("authorization".into(), "Bearer tok-1".into()),
            ("chatgpt-account-id".into(), "org-1".into()),
            (
                "user-agent".into(),
                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown".into(),
            ),
        ],
    );
    let s_tok2_wham = resolve_http_pool_scope(
        Some("acct:42"),
        None,
        Some("SOCKS5://127.0.0.1:1080"),
        &[
            ("authorization".into(), "Bearer tok-2-refreshed".into()),
            (
                "user-agent".into(),
                "codex_cli_rs/0.180.0 (Mac OS 15.7.1; arm64) unknown".into(),
            ),
        ],
    );
    let s_statsig_obs = resolve_http_pool_scope(
        None,
        None,
        Some("socks5://127.0.0.1:1080"),
        &[(
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":42}"#.into(),
        )],
    );
    assert_eq!(s_tok1, s_tok2_wham);
    assert_eq!(s_tok1, s_statsig_obs);

    let fallback_ua1 = resolve_http_pool_scope(
        None,
        None,
        None,
        &[
            ("authorization".into(), "Bearer shared".into()),
            ("user-agent".into(), "ua-one".into()),
        ],
    );
    let fallback_ua2 = resolve_http_pool_scope(
        None,
        None,
        None,
        &[
            ("authorization".into(), "Bearer shared".into()),
            ("user-agent".into(), "ua-two".into()),
        ],
    );
    assert_ne!(fallback_ua1, fallback_ua2);

    // 3. [B-P1-1]: non-Statsig requests without explicit `accept` get `accept: */*` BEFORE
    //    `accept-encoding: zstd,gzip`, and stale `content-length` is unconditionally stripped.
    let (auth_no_accept_names, auth_no_accept_head, _) = capture_request(
        "POST",
        "/oauth/token",
        vec![
            ("user-agent".into(), "codex-tui/0.180.0".into()),
            ("originator".into(), "codex-tui".into()),
            ("content-type".into(), "application/json".into()),
            ("content-length".into(), "999999".into()),
            ("x-sub2api-codex-tls-profile".into(), "native".into()),
        ],
        br#"{"grant_type":"refresh_token"}"#.to_vec(),
        false,
    )
    .await;
    assert!(!auth_no_accept_head
        .to_ascii_lowercase()
        .contains("x-sub2api-"));
    assert!(!auth_no_accept_head.contains("999999"));
    assert!(auth_no_accept_head.contains("\r\naccept: */*\r\n"));
    assert_eq!(
        auth_no_accept_names,
        [
            "content-type",
            "originator",
            "user-agent",
            "accept",
            "accept-encoding",
            "host",
            "content-length",
        ]
    );

    // 4. Statsig `/v1/initialize` and `/v1/rgstr` (`oai-statsig-rust-client` 0.1.1):
    //    strips user-agent, originator, cookie, authorization, chatgpt-account-id, and all
    //    statsig-* SDK headers; forces accept-encoding: identity before reqwest's default
    //    accept: */*; never zstd-compressed.
    let statsig_body = br#"{"user":{"userID":"u1"}}"#.to_vec();
    let (statsig_names, statsig_head, statsig_wire_body) = capture_request(
        "POST",
        "/v1/initialize",
        vec![
            ("user-agent".into(), "must-strip-ua".into()),
            ("originator".into(), "must-strip-orig".into()),
            ("cookie".into(), "__cf_bm=must-strip".into()),
            ("authorization".into(), "Bearer must-strip-token".into()),
            ("chatgpt-account-id".into(), "acct-must-strip".into()),
            ("accept-encoding".into(), "zstd,gzip".into()),
            ("content-type".into(), "application/json".into()),
            ("statsig-sdk-version".into(), "0.15.0".into()),
            ("statsig-sdk-type".into(), "statsig-server-core-rust".into()),
            ("statsig-client-time".into(), "1780000000000".into()),
            ("statsig-api-key".into(), "client-key".into()),
            ("statsig-event-count".into(), "3".into()),
            ("x-sub2api-codex-tls-profile".into(), "rustls".into()),
        ],
        statsig_body.clone(),
        true,
    )
    .await;
    assert_eq!(statsig_wire_body, statsig_body);
    let statsig_lower = statsig_head.to_ascii_lowercase();
    assert!(!statsig_lower.contains("user-agent:"));
    assert!(!statsig_lower.contains("originator:"));
    assert!(!statsig_lower.contains("cookie:"));
    assert!(!statsig_lower.contains("authorization:"));
    assert!(!statsig_lower.contains("chatgpt-account-id:"));
    assert!(!statsig_lower.contains("statsig-"));
    assert!(!statsig_lower.contains("x-sub2api-"));
    assert!(statsig_head.contains("\r\naccept-encoding: identity\r\n"));
    assert_eq!(
        statsig_names,
        [
            "content-type",
            "accept-encoding",
            "accept",
            "host",
            "content-length",
        ]
    );

    // 5. Official Native Image Generation (`/backend-api/codex/images/generations` and `/api/codex/images/edits`):
    //    follows IMAGES_HEADER_ORDER and is NEVER zstd-compressed.
    let img_body = br#"{"prompt":"red fox","model":"gpt-image-1.5"}"#.to_vec();
    let (img_names, img_head, img_wire_body) = capture_request(
        "POST",
        "/backend-api/codex/images/generations",
        vec![
            ("cookie".into(), "__cf_bm=bm_img".into()),
            (
                "user-agent".into(),
                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown".into(),
            ),
            ("originator".into(), "Codex Desktop".into()),
            ("x-openai-account-routing-override".into(), "route-a".into()),
            ("x-openai-fedramp".into(), "true".into()),
            ("chatgpt-account-id".into(), "acct-img".into()),
            ("authorization".into(), "Bearer tok-img".into()),
            ("content-type".into(), "application/json".into()),
            (
                "x-codex-turn-metadata".into(),
                r#"{"turn_id":"t-img"}"#.into(),
            ),
            ("x-codex-image-turn-id".into(), "t-img".into()),
            ("version".into(), "0.180.0".into()),
            ("content-length".into(), "777777".into()),
        ],
        img_body.clone(),
        true,
    )
    .await;
    assert_eq!(
        img_wire_body, img_body,
        "images endpoint must not be zstd-compressed"
    );
    assert!(!img_head.to_ascii_lowercase().contains("content-encoding:"));
    assert_eq!(
        img_names,
        [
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
            "host",
            "content-length",
        ]
    );
    assert!(is_images_endpoint(
        &Url::parse("https://chatgpt.com/backend-api/codex/images/edits").unwrap()
    ));
    assert!(is_images_endpoint(
        &Url::parse("https://example.com/api/codex/images/generations").unwrap()
    ));
}

#[test]
fn socks5_is_never_rewritten_to_socks5h_and_keeps_its_own_scope() {
    let auth_headers = vec![("authorization".to_string(), "Bearer tok-123".to_string())];
    let raw_socks5 = normalize_proxy_url("SOCKS5://user:pass@127.0.0.1:1080", false, true).unwrap();
    let raw_socks5h =
        normalize_proxy_url("SOCKS5H://user:pass@127.0.0.1:1080", false, true).unwrap();
    assert_eq!(raw_socks5, "socks5://user:pass@127.0.0.1:1080");
    assert_eq!(raw_socks5h, "socks5h://user:pass@127.0.0.1:1080");

    let scope_socks5 = resolve_account_scope(None, Some(&raw_socks5), &auth_headers);
    let scope_socks5h = resolve_account_scope(None, Some(&raw_socks5h), &auth_headers);
    assert_ne!(scope_socks5, scope_socks5h);
}

#[tokio::test]
async fn read_decoded_body_rejects_zstd_and_gzip_bombs_over_64_mib() {
    use super::codec::{decode_response_bytes_bounded, MAX_DECODED_IMAGE_BYTES};
    use std::io::Write;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let oversized_len = MAX_DECODED_IMAGE_BYTES + 1024;
    let zeros = vec![0u8; oversized_len];

    let zstd_bomb = zstd::stream::encode_all(Cursor::new(&zeros), 1).unwrap();
    assert!(
        zstd_bomb.len() < 128 * 1024,
        "zstd bomb should compress to <128 KiB"
    );
    let zstd_err = decode_response_bytes_bounded(Some("zstd"), &zstd_bomb, MAX_DECODED_IMAGE_BYTES)
        .unwrap_err();
    assert!(zstd_err.contains("exceeds"), "{zstd_err}");

    let mut gz_enc = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::fast());
    gz_enc.write_all(&zeros).unwrap();
    let gzip_bomb = gz_enc.finish().unwrap();
    let gzip_err = decode_response_bytes_bounded(Some("gzip"), &gzip_bomb, MAX_DECODED_IMAGE_BYTES)
        .unwrap_err();
    assert!(gzip_err.contains("exceeds"), "{gzip_err}");

    let raw_err = decode_response_bytes_bounded(None, &zeros, MAX_DECODED_IMAGE_BYTES).unwrap_err();
    assert!(raw_err.contains("exceeds"), "{raw_err}");

    // End-to-end via `read_decoded_body` over a real local HTTP response with zstd bomb.
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let zstd_wire = zstd_bomb.clone();
    tokio::spawn(async move {
        let (mut sock, _) = listener.accept().await.unwrap();
        let mut req_buf = [0u8; 1024];
        let _ = sock.read(&mut req_buf).await;
        let head = format!(
            "HTTP/1.1 200 OK\r\ncontent-type: application/json\r\ncontent-encoding: zstd\r\ncontent-length: {}\r\n\r\n",
            zstd_wire.len()
        );
        sock.write_all(head.as_bytes()).await.unwrap();
        sock.write_all(&zstd_wire).await.unwrap();
    });

    let pool = CodexHttpPool::new_bridge();
    let resp = pool
        .execute(
            &HttpRequestSpec {
                method: "GET".into(),
                url: format!("http://{addr}/images"),
                allow_private: true,
                from_bridge: true,
                ..Default::default()
            },
            Bytes::new(),
        )
        .await
        .unwrap();
    let http_err = read_decoded_body(resp).await.unwrap_err();
    assert!(http_err.contains("exceeds"), "{http_err}");
}

#[tokio::test]
async fn private_proxy_enforces_public_target_host_and_blocks_cloud_metadata_and_single_label_redirects(
) {
    use std::sync::atomic::{AtomicUsize, Ordering};

    let proxy_listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let proxy_addr = proxy_listener.local_addr().unwrap();
    let proxy_hits = Arc::new(AtomicUsize::new(0));
    let hits_clone = Arc::clone(&proxy_hits);
    tokio::spawn(async move {
        while let Ok((_sock, _)) = proxy_listener.accept().await {
            hits_clone.fetch_add(1, Ordering::SeqCst);
        }
    });

    let pool = CodexHttpPool::new_bridge();
    for blocked_target in [
        "http://valkey:6379/secret",
        "http://sup2api-1:8080/internal",
        "http://localhost:8080/admin",
        "http://169.254.169.254/latest/meta-data/",
        "http://100.100.100.200/latest/meta-data/",
        "http://[fd00:ec2::254]/latest/meta-data/",
        "http://metadata.google.internal/computeMetadata/v1/",
    ] {
        let err = pool
            .execute(
                &HttpRequestSpec {
                    method: "GET".into(),
                    url: blocked_target.into(),
                    proxy: Some(format!("http://{proxy_addr}")),
                    allow_private: false,
                    allow_private_proxy: true,
                    from_bridge: true,
                    ..Default::default()
                },
                Bytes::new(),
            )
            .await
            .unwrap_err();
        assert!(
            err.contains("not allowed"),
            "target {blocked_target} expected SSRF block, got: {err}"
        );
    }
    assert_eq!(
        proxy_hits.load(Ordering::SeqCst),
        0,
        "private proxy must never be dialed when the target host fails the static SSRF guard"
    );

    // Cloud metadata IPs and hostnames must be blocked EVEN when allow_private & allow_private_proxy are true.
    for meta_url in [
        "http://169.254.169.254/latest/meta-data/",
        "http://100.100.100.200/latest/meta-data/",
        "http://[fd00:ec2::254]/latest/meta-data/",
        "http://[::ffff:169.254.169.254]/latest/meta-data/",
        "http://metadata.google.internal/computeMetadata/v1/",
    ] {
        let parsed = Url::parse(meta_url).unwrap();
        assert!(
            validate_url_policy(&parsed, true, false).is_err(),
            "cloud metadata {meta_url} must be blocked even when allow_private=true"
        );
    }
    assert!(normalize_proxy_url("http://169.254.169.254:8080", true, true).is_err());

    // Redirect target policy rejects single-label internal container hosts when !allow_private,
    // and rejects cloud metadata IPs even when allow_private=true.
    assert!(crate::net_policy::is_redirect_target_allowed(
        &Url::parse("http://valkey:6379/pwn").unwrap(),
        false,
        None,
    )
    .is_err());
    assert!(crate::net_policy::is_redirect_target_allowed(
        &Url::parse("https://api.openai.com/v1/responses").unwrap(),
        false,
        None,
    )
    .is_ok());
    assert!(crate::net_policy::is_redirect_target_allowed(
        &Url::parse("http://169.254.169.254/latest/meta-data/").unwrap(),
        true,
        None,
    )
    .is_err());
}

#[tokio::test]
async fn large_bodies_compress_to_the_same_bytes_off_the_io_thread() {
    for url in [
        "https://chatgpt.com/backend-api/codex/responses",
        "https://ab.chatgpt.com/otlp/v1/metrics",
    ] {
        let url = Url::parse(url).unwrap();
        for size in [0, 1024, 256 * 1024 - 1, 256 * 1024, 3 << 20] {
            let body: Vec<u8> = (0..size).map(|i| (i % 251) as u8).collect();
            let sent = compress_zstd_body(&url, Bytes::from(body.clone())).await;
            assert_eq!(sent, compress_zstd_for_url(&url, &body), "{url} {size}");
        }
    }
}
