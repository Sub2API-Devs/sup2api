use std::net::SocketAddr;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpListener;
use tokio::time::Instant;

use super::*;

fn typical_headers(with_cookie: bool) -> Vec<(String, String)> {
    let mut h: Vec<(&str, &str)> = vec![
        ("openai-beta", "responses_websockets=2026-02-06"),
        ("authorization", "Bearer tok"),
        ("x-codex-turn-metadata", "{\"turn_id\":\"t\"}"),
        (
            "user-agent",
            "codex_cli_rs/0.180.0 (Linux 6.1; x86_64) xterm",
        ),
        ("x-codex-installation-id", "inst-1"),
        ("x-codex-routing-hint", "model=gpt-6"),
        ("thread-id", "th"),
        ("chatgpt-account-id", "acct"),
        ("x-codex-exclude", "tools,usage.attribution"),
        ("session-id", "se"),
        ("originator", "codex_cli_rs"),
        ("x-codex-beta-features", "remote_compaction_v2"),
        ("version", "0.180.0"),
        ("x-client-request-id", "th"),
        ("x-codex-window-id", "th:0"),
        (
            "x-codex-exclude-stream-fields",
            "delta.sequence_number,reasoning.added.encrypted_content",
        ),
        ("x-codex-turn-state", "stale"),
        ("sec-websocket-protocol", "x"),
        ("host", "evil"),
        ("x-sub2api-codex-pool-size", "0"),
        ("X-Sub2Api-Codex-Obs-Ctx", "{\"account_id\":1}"),
        ("x-sub2api-codex-ws-max-conns", "8"),
    ];
    if with_cookie {
        h.insert(3, ("cookie", "__cf_bm=abc"));
    }
    h.into_iter()
        .map(|(k, v)| (k.to_string(), v.to_string()))
        .collect()
}

fn spec_for(url: &str, headers: Vec<(String, String)>, proxy: Option<String>) -> HttpRequestSpec {
    HttpRequestSpec {
        method: "GET".into(),
        url: url.into(),
        headers,
        proxy,
        follow_redirects: false,
        allow_private: true,
        allow_private_proxy: true,
        compress_zstd: false,
        cookie_scope: Some("account:1".into()),
        ephemeral: false,
        from_bridge: true,
    }
}

async fn read_head<S: AsyncRead + Unpin>(s: &mut S) -> Vec<u8> {
    let mut buf = Vec::new();
    let mut byte = [0u8; 1];
    while !buf.ends_with(b"\r\n\r\n") {
        if s.read(&mut byte).await.unwrap() == 0 {
            break;
        }
        buf.push(byte[0]);
    }
    buf
}

async fn capture_server() -> (SocketAddr, tokio::task::JoinHandle<String>) {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let h = tokio::spawn(async move {
        let (mut s, _) = l.accept().await.unwrap();
        let head = read_head(&mut s).await;
        s.write_all(b"HTTP/1.1 426 Upgrade Required\r\nx-test: 1\r\nContent-Length: 4\r\n\r\nnope")
            .await
            .unwrap();
        let _ = s.shutdown().await;
        String::from_utf8(head).unwrap()
    });
    (addr, h)
}

async fn wire_names(with_cookie: bool) -> (Vec<String>, String) {
    let (addr, server) = capture_server().await;
    let spec = spec_for(
        &format!("ws://{addr}/backend-api/codex/responses"),
        typical_headers(with_cookie),
        None,
    );
    let prepared = prepare(&spec).unwrap();
    let outcome = connect(&prepared, &prepared.logical_headers, &spec)
        .await
        .unwrap();
    match outcome {
        ConnectOutcome::Rejected { meta, body, .. } => {
            assert_eq!(meta.status, 426);
            assert_eq!(body, b"nope");
            assert!(meta.headers.iter().any(|(k, v)| k == "x-test" && v == "1"));
        }
        ConnectOutcome::Connected { .. } => panic!("expected a rejected upgrade"),
    }
    let head = server.await.unwrap();
    let mut lines = head.split("\r\n");
    let request_line = lines.next().unwrap().to_string();
    let names = lines
        .filter(|l| !l.is_empty())
        .map(|l| l.split(':').next().unwrap().to_string())
        .collect();
    (names, format!("{request_line}\n{head}"))
}

#[tokio::test]
async fn handshake_wire_order_matches_the_official_client() {
    let (names, raw) = wire_names(true).await;
    assert!(
        raw.starts_with("GET /backend-api/codex/responses HTTP/1.1\n"),
        "{raw}"
    );
    assert_eq!(
        names,
        [
            "Host",
            "Connection",
            "Upgrade",
            "Sec-WebSocket-Version",
            "Sec-WebSocket-Key",
            "cookie",
            "chatgpt-account-id",
            "authorization",
            "user-agent",
            "originator",
            "version",
            "x-codex-exclude-stream-fields",
            "x-codex-exclude",
            "x-codex-beta-features",
            "x-client-request-id",
            "session-id",
            "thread-id",
            "x-codex-window-id",
            "x-codex-turn-metadata",
            "x-codex-routing-hint",
            "openai-beta",
            "x-codex-installation-id",
            "sec-websocket-extensions",
        ]
    );
    assert!(raw.contains(
        "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"
    ));
    assert!(raw
        .contains("\r\nsec-websocket-extensions: permessage-deflate; client_max_window_bits\r\n"));
    assert!(raw.contains("\r\ncookie: __cf_bm=abc\r\n"));
    assert!(!raw.contains("x-codex-turn-state") && !raw.contains("evil"));
    assert!(
        !raw.contains("x-sub2api") && !raw.to_ascii_lowercase().contains("sec-websocket-protocol")
    );
    assert!(!raw.to_ascii_lowercase().contains("user-agent: tungstenite"));
}

#[tokio::test]
async fn handshake_wire_order_without_cookie() {
    let (names, _) = wire_names(false).await;
    assert_eq!(
        &names[5..11],
        [
            "chatgpt-account-id",
            "authorization",
            "user-agent",
            "originator",
            "x-codex-installation-id",
            "version",
        ]
    );
    assert_eq!(
        names.last().map(String::as_str),
        Some("sec-websocket-extensions")
    );
}

#[test]
fn insertion_order_table_matches_design() {
    let mut map = HeaderMap::new();
    for (k, v) in typical_headers(false) {
        map.append(
            HeaderName::from_bytes(k.as_bytes()).unwrap(),
            HeaderValue::from_str(&v).unwrap(),
        );
    }
    map.append("x-unknown-a", HeaderValue::from_static("1"));
    map.append("x-openai-fedramp", HeaderValue::from_static("true"));
    map.append("x-unknown-b", HeaderValue::from_static("2"));
    let built = build_handshake_headers(&map, Some(HeaderValue::from_static("c=1")));
    let names: Vec<&str> = built.keys().map(HeaderName::as_str).collect();
    assert_eq!(
        names,
        [
            "version",
            "x-codex-exclude-stream-fields",
            "x-codex-exclude",
            "x-codex-beta-features",
            "x-client-request-id",
            "session-id",
            "thread-id",
            "x-codex-window-id",
            "x-codex-turn-metadata",
            "x-codex-routing-hint",
            "openai-beta",
            "x-codex-installation-id",
            "x-unknown-a",
            "x-unknown-b",
            "originator",
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "x-openai-fedramp",
            "cookie",
        ]
    );
}

#[tokio::test]
async fn existing_cookie_headers_are_merged_and_foreign_sdk_headers_never_leak_on_ws_handshake() {
    let (addr, server) = capture_server().await;
    let mut hdrs = typical_headers(true);
    hdrs.push(("Cookie".into(), "__oailb=lb2".into()));
    hdrs.push(("X-Claude-Code-Session-Id".into(), "foreign-claude".into()));
    hdrs.push(("Anthropic-Version".into(), "2023-06-01".into()));
    hdrs.push(("x-stainless-runtime".into(), "node".into()));
    hdrs.push(("X-Goog-Api-Key".into(), "secret".into()));

    let spec = spec_for(
        &format!("ws://{addr}/backend-api/codex/responses"),
        hdrs,
        None,
    );
    let prepared = prepare(&spec).unwrap();
    for forbidden_prefix in [
        "x-sub2api-",
        "x-claude-",
        "anthropic-",
        "x-stainless-",
        "x-goog-",
    ] {
        assert!(
            !prepared
                .logical_headers
                .keys()
                .any(|k| k.as_str().starts_with(forbidden_prefix)),
            "prepare must strip all {forbidden_prefix}* headers immediately"
        );
    }

    let out = connect(&prepared, &prepared.logical_headers, &spec)
        .await
        .unwrap();
    assert!(matches!(out, ConnectOutcome::Rejected { .. }));
    let head = server.await.unwrap();
    assert!(
        head.contains("\r\ncookie: __cf_bm=abc; __oailb=lb2\r\n"),
        "{head}"
    );
    let head_lower = head.to_ascii_lowercase();
    for forbidden in [
        "x-sub2api-",
        "x-claude-",
        "anthropic-",
        "x-stainless-",
        "x-goog-",
    ] {
        assert!(
            !head_lower.contains(forbidden),
            "WS handshake leaked {forbidden}: {head}"
        );
    }
}

#[test]
fn proxy_endpoint_parsing_follows_the_official_dialer() {
    let p = ProxyEndpoint::parse("https://u:p@proxy.example").unwrap();
    assert!(p.tls);
    assert_eq!(p.config.port, 443);
    assert_eq!(p.config.host, "proxy.example");
    let p = ProxyEndpoint::parse("http://proxy.example:3128").unwrap();
    assert!(!p.tls);
    assert_eq!(p.config.authority(), "proxy.example:3128");
    assert!(ProxyEndpoint::parse("socks5h://127.0.0.1:1080").is_ok());
    assert!(ProxyEndpoint::parse("ftp://x").is_err());
}

#[tokio::test]
async fn http_connect_proxy_sends_no_user_agent() {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let proxy_addr = l.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let (mut s, _) = l.accept().await.unwrap();
        let connect = read_head(&mut s).await;
        s.write_all(b"HTTP/1.1 200 Connection established\r\n\r\n")
            .await
            .unwrap();
        let upgrade = read_head(&mut s).await;
        s.write_all(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
            .await
            .unwrap();
        (
            String::from_utf8(connect).unwrap(),
            String::from_utf8(upgrade).unwrap(),
        )
    });
    let spec = spec_for(
        "ws://upstream.test:8443/backend-api/codex/responses",
        vec![("authorization".into(), "Bearer t".into())],
        Some(format!("http://user:pass@{proxy_addr}")),
    );
    let prepared = prepare(&spec).unwrap();
    let out = connect(&prepared, &prepared.logical_headers, &spec)
        .await
        .unwrap();
    assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 403));
    let (connect_req, upgrade) = server.await.unwrap();
    assert_eq!(
        connect_req,
        "CONNECT upstream.test:8443 HTTP/1.1\r\nHost: upstream.test:8443\r\nProxy-Connection: Keep-Alive\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\n\r\n"
    );
    assert!(upgrade
        .starts_with("GET /backend-api/codex/responses HTTP/1.1\r\nHost: upstream.test:8443\r\n"));
}

#[tokio::test]
async fn socks5_proxy_resolves_the_target_remotely() {
    for scheme in ["socks5", "socks5h"] {
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_addr = l.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut s, _) = l.accept().await.unwrap();
            let mut greet = [0u8; 3];
            s.read_exact(&mut greet).await.unwrap();
            s.write_all(&[5, 0]).await.unwrap();
            let mut head = [0u8; 5];
            s.read_exact(&mut head).await.unwrap();
            let mut rest = vec![0u8; head[4] as usize + 2];
            s.read_exact(&mut rest).await.unwrap();
            s.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0]).await.unwrap();
            let upgrade = read_head(&mut s).await;
            s.write_all(b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
                .await
                .unwrap();
            (greet, head, rest, String::from_utf8(upgrade).unwrap())
        });
        let spec = spec_for(
            "ws://chatgpt.invalid/backend-api/codex/responses",
            vec![],
            Some(format!("{scheme}://{proxy_addr}")),
        );
        let prepared = prepare(&spec).unwrap();
        let out = connect(&prepared, &prepared.logical_headers, &spec)
            .await
            .unwrap();
        assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 401));
        let (greet, head, rest, upgrade) = server.await.unwrap();
        assert_eq!(greet, [5, 1, 0], "no-auth offer only");
        assert_eq!(head, [5, 1, 0, 3, "chatgpt.invalid".len() as u8]);
        assert_eq!(&rest[..rest.len() - 2], b"chatgpt.invalid");
        assert_eq!(&rest[rest.len() - 2..], &80u16.to_be_bytes());
        assert!(upgrade.contains("Host: chatgpt.invalid\r\n"));
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum ProxyStep {
    Greeting,
    Auth,
    Connect,
    Open,
}

type Creds = Option<(&'static str, &'static str)>;

struct StrictProxy {
    creds: Creds,
    step: ProxyStep,
    target: Option<Vec<u8>>,
}

impl StrictProxy {
    fn new(creds: Creds) -> Self {
        Self {
            creds,
            step: ProxyStep::Greeting,
            target: None,
        }
    }

    fn on_segment(&mut self, seg: &[u8]) -> Option<Vec<u8>> {
        match self.step {
            ProxyStep::Greeting if seg.starts_with(b"CONNECT ") => {
                if !seg.ends_with(b"\r\n\r\n") {
                    return None;
                }
                self.target = Some(seg.to_vec());
                self.step = ProxyStep::Open;
                Some(b"HTTP/1.1 200 Connection established\r\n\r\n".to_vec())
            }
            ProxyStep::Greeting => {
                if seg.len() < 2 || seg[0] != 5 || seg.len() != 2 + seg[1] as usize {
                    return None;
                }
                let methods = &seg[2..];
                if self.creds.is_some() {
                    if !methods.contains(&2) {
                        return Some(vec![5, 0xff]);
                    }
                    self.step = ProxyStep::Auth;
                    Some(vec![5, 2])
                } else {
                    self.step = ProxyStep::Connect;
                    Some(vec![5, 0])
                }
            }
            ProxyStep::Auth => {
                let (user, pass) = self.creds.unwrap();
                let ul = *seg.get(1)? as usize;
                let pl = *seg.get(2 + ul)? as usize;
                if seg[0] != 1 || seg.len() != 3 + ul + pl {
                    return None;
                }
                let ok = &seg[2..2 + ul] == user.as_bytes() && &seg[3 + ul..] == pass.as_bytes();
                self.step = ProxyStep::Connect;
                Some(vec![1, if ok { 0 } else { 1 }])
            }
            ProxyStep::Connect => {
                if seg.len() < 5 || seg[..3] != [5, 1, 0] {
                    return None;
                }
                let want = match seg[3] {
                    1 => 4 + 4 + 2,
                    4 => 4 + 16 + 2,
                    3 => 5 + seg[4] as usize + 2,
                    _ => return None,
                };
                if seg.len() != want {
                    return None;
                }
                self.target = Some(seg[3..].to_vec());
                self.step = ProxyStep::Open;
                Some(vec![5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
            }
            ProxyStep::Open => Some(Vec::new()),
        }
    }
}

struct SegmentedConn {
    proxy: StrictProxy,
    inbox: Vec<u8>,
    closed: bool,
    segments: Vec<Vec<u8>>,
}

impl SegmentedConn {
    fn new(creds: Creds) -> Self {
        Self {
            proxy: StrictProxy::new(creds),
            inbox: Vec::new(),
            closed: false,
            segments: Vec::new(),
        }
    }
}

impl AsyncWrite for SegmentedConn {
    fn poll_write(
        mut self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
        buf: &[u8],
    ) -> std::task::Poll<io::Result<usize>> {
        let this = &mut *self;
        this.segments.push(buf.to_vec());
        if !this.closed {
            match this.proxy.on_segment(buf) {
                Some(reply) => this.inbox.extend_from_slice(&reply),
                None => this.closed = true,
            }
        }
        std::task::Poll::Ready(Ok(buf.len()))
    }

    fn poll_flush(
        self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
    ) -> std::task::Poll<io::Result<()>> {
        std::task::Poll::Ready(Ok(()))
    }

    fn poll_shutdown(
        self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
    ) -> std::task::Poll<io::Result<()>> {
        std::task::Poll::Ready(Ok(()))
    }
}

impl AsyncRead for SegmentedConn {
    fn poll_read(
        mut self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
        buf: &mut tokio::io::ReadBuf<'_>,
    ) -> std::task::Poll<io::Result<()>> {
        let n = buf.remaining().min(self.inbox.len());
        buf.put_slice(&self.inbox[..n]);
        self.inbox.drain(..n);
        std::task::Poll::Ready(Ok(()))
    }
}

#[tokio::test]
async fn every_proxy_message_is_a_single_write() {
    fn domain(host: &str) -> Vec<u8> {
        let mut v = vec![3, host.len() as u8];
        v.extend_from_slice(host.as_bytes());
        v
    }
    let ipv6 = "2001:db8::1".parse::<std::net::Ipv6Addr>().unwrap();
    let cases: [(&str, Creds, &str, Vec<u8>); 6] = [
        (
            "socks5://proxy.test:7000",
            None,
            "chatgpt.com",
            domain("chatgpt.com"),
        ),
        (
            "socks5h://user-a:p%40ss@proxy.test:7000",
            Some(("user-a", "p@ss")),
            "chatgpt.com",
            domain("chatgpt.com"),
        ),
        (
            "socks5://user-a:secret@proxy.test:7000",
            Some(("user-a", "secret")),
            "chatgpt.com",
            domain("chatgpt.com"),
        ),
        (
            "socks5://u:p@proxy.test:7000",
            Some(("u", "p")),
            "203.0.113.7",
            vec![1, 203, 0, 113, 7],
        ),
        (
            "socks5h://proxy.test:7000",
            None,
            "2001:db8::1",
            [&[4u8][..], &ipv6.octets()].concat(),
        ),
        (
            "http://u:p@proxy.test:3128",
            None,
            "chatgpt.com",
            b"CONNECT chatgpt.com:443 HTTP/1.1\r\nHost: chatgpt.com:443\r\nProxy-Connection: Keep-Alive\r\nProxy-Authorization: Basic dTpw\r\n\r\n".to_vec(),
        ),
    ];
    for (proxy, creds, host, mut want_target) in cases {
        let config = ProxyEndpoint::parse(proxy).unwrap().config;
        let conn = tunnel(SegmentedConn::new(creds), &config, host, 443)
            .await
            .unwrap_or_else(|e| panic!("{proxy} -> {host}: {e}"));
        if !proxy.starts_with("http") {
            want_target.extend_from_slice(&443u16.to_be_bytes());
        }
        assert_eq!(conn.proxy.target, Some(want_target), "{proxy} -> {host}");
        let messages = if proxy.starts_with("http") {
            1
        } else if creds.is_some() {
            3
        } else {
            2
        };
        assert_eq!(
            conn.segments.len(),
            messages,
            "{proxy}: {:?}",
            conn.segments
        );
    }
}

#[tokio::test]
async fn strict_socks5_proxy_with_auth_over_tcp() {
    for scheme in ["socks5", "socks5h"] {
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_addr = l.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut s, _) = l.accept().await.unwrap();
            let mut proxy = StrictProxy::new(Some(("user", "pa:ss")));
            let mut buf = vec![0u8; 1024];
            while proxy.step != ProxyStep::Open {
                let n = s.read(&mut buf).await.unwrap();
                match proxy.on_segment(&buf[..n]) {
                    Some(reply) => s.write_all(&reply).await.unwrap(),
                    None => return None,
                }
            }
            let upgrade = read_head(&mut s).await;
            s.write_all(b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
                .await
                .unwrap();
            Some((proxy.target.unwrap(), String::from_utf8(upgrade).unwrap()))
        });
        let spec = spec_for(
            "ws://chatgpt.invalid/backend-api/codex/responses",
            vec![],
            Some(format!("{scheme}://user:pa%3Ass@{proxy_addr}")),
        );
        let prepared = prepare(&spec).unwrap();
        let out = connect(&prepared, &prepared.logical_headers, &spec)
            .await
            .unwrap_or_else(|e| panic!("{scheme}: {e}"));
        assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 401));
        let (target, upgrade) = server.await.unwrap().expect("proxy hung up");
        let mut want = vec![3, "chatgpt.invalid".len() as u8];
        want.extend_from_slice(b"chatgpt.invalid");
        want.extend_from_slice(&80u16.to_be_bytes());
        assert_eq!(target, want);
        assert!(upgrade.contains("Host: chatgpt.invalid\r\n"));
    }
}

#[tokio::test]
async fn private_targets_are_refused_without_allow_private() {
    let mut spec = spec_for(
        "wss://127.0.0.1:1/backend-api/codex/responses",
        vec![],
        None,
    );
    spec.allow_private = false;
    assert!(prepare(&spec).is_err());
    let mut spec = spec_for("ws://example.com/x", vec![], None);
    spec.allow_private = false;
    assert!(
        prepare(&spec).is_err(),
        "plain ws:// only for private test targets"
    );
    let spec = spec_for("https://example.com/x", vec![], None);
    assert!(prepare(&spec).is_err());
}

#[tokio::test(start_paused = true)]
async fn happy_eyeballs_staggers_attempts_by_250ms() {
    let a: SocketAddr = "192.0.2.1:443".parse().unwrap();
    let b: SocketAddr = "[2001:db8::1]:443".parse().unwrap();
    let start = Instant::now();
    let got = connect_happy_eyeballs(vec![a, b], |addr| async move {
        if addr == a {
            tokio::time::sleep(Duration::from_secs(10)).await;
            Err(io::Error::other("slow"))
        } else {
            Ok((addr, Instant::now()))
        }
    })
    .await
    .unwrap();
    assert_eq!(got.0, b);
    assert_eq!(got.1 - start, HAPPY_EYEBALLS_DELAY);

    let start = Instant::now();
    let got = connect_happy_eyeballs(vec![a, b], |addr| async move {
        if addr == a {
            Err(io::Error::other("refused"))
        } else {
            Ok(Instant::now())
        }
    })
    .await
    .unwrap();
    assert_eq!(got - start, Duration::ZERO);
}

#[test]
fn websocket_config_offers_default_deflate() {
    let c = websocket_config();
    assert_eq!(c.max_message_size, Some(64 << 20));
    assert_eq!(c.max_frame_size, Some(16 << 20));
    assert!(c.extensions.permessage_deflate.is_some());
}

#[test]
fn every_connection_gets_a_fresh_aws_lc_rs_config_without_alpn() {
    let a = build_rustls_client_config().unwrap();
    let b = build_rustls_client_config().unwrap();
    assert!(!Arc::ptr_eq(&a, &b));
    assert!(a.alpn_protocols.is_empty());
    assert!(a.enable_sni);
    assert!(!a.enable_early_data);
    let provider = rustls::crypto::CryptoProvider::get_default().unwrap();
    let aws = rustls::crypto::aws_lc_rs::default_provider();
    assert_eq!(
        provider
            .cipher_suites
            .iter()
            .map(|s| s.suite())
            .collect::<Vec<_>>(),
        aws.cipher_suites
            .iter()
            .map(|s| s.suite())
            .collect::<Vec<_>>()
    );
    assert_eq!(
        provider
            .kx_groups
            .iter()
            .map(|g| g.name())
            .collect::<Vec<_>>(),
        [
            rustls::NamedGroup::X25519MLKEM768,
            rustls::NamedGroup::X25519,
            rustls::NamedGroup::secp256r1,
            rustls::NamedGroup::secp384r1,
        ]
    );
    assert!(rustls::DEFAULT_VERSIONS.contains(&&rustls::version::TLS12));
}

#[test]
fn fingerprint_dependencies_match_the_official_lockfile() {
    let lock = include_str!("../../Cargo.lock");
    let pins = [
        ("rustls", "0.23.46", None),
        ("aws-lc-rs", "1.18.1", None),
        ("aws-lc-sys", "0.45.0", None),
        ("tokio-rustls", "0.26.4", None),
        ("rustls-webpki", "0.103.16", None),
        ("http", "1.4.0", None),
        ("flate2", "1.1.8", None),
        ("zlib-rs", "0.5.5", None),
        ("zstd", "0.13.3", None),
        ("zstd-safe", "7.2.4", None),
        ("zstd-sys", "2.2.0+zstd.1.6.0", None),
        ("reqwest", "0.12.28", None),
        ("hyper", "1.11.1", None),
        (
            "tungstenite",
            "0.27.0",
            Some("git+https://github.com/openai-oss-forks/tungstenite-rs?rev=e19950ef7828cb311e6d51a6bedcebf0192e055c#e19950ef7828cb311e6d51a6bedcebf0192e055c"),
        ),
        (
            "tokio-tungstenite",
            "0.28.0",
            Some("git+https://github.com/openai-oss-forks/tokio-tungstenite?rev=7a920470d62138955446b64220c7609e46ad770e#7a920470d62138955446b64220c7609e46ad770e"),
        ),
    ];
    for (name, version, source) in pins {
        let entries: Vec<&str> = lock
            .split("[[package]]")
            .filter(|p| p.contains(&format!("\nname = \"{name}\"\n")))
            .collect();
        assert_eq!(
            entries.len(),
            1,
            "{name} must resolve to exactly one version"
        );
        assert!(
            entries[0].contains(&format!("\nversion = \"{version}\"\n")),
            "{name} must stay at {version}"
        );
        if let Some(src) = source {
            assert!(
                entries[0].contains(&format!("source = \"{src}\"")),
                "{name} fork commit"
            );
        }
    }
}

#[test]
fn per_account_connection_cap() {
    let conns = Arc::new(AccountConns::default());
    let a = conns.acquire("account:1", Some(2)).unwrap();
    let b = conns.acquire("account:1", Some(2)).unwrap();
    assert!(conns.acquire("account:1", Some(2)).is_none());
    assert!(conns.acquire("account:2", Some(2)).is_some());
    drop(a);
    let c = conns.acquire("account:1", Some(2)).unwrap();
    assert_eq!(conns.open("account:1"), 2);
    drop(b);
    drop(c);
    assert_eq!(conns.open("account:1"), 0);
}

#[test]
fn max_conns_header_is_read_and_removed() {
    let mut spec = spec_for(
        "wss://chatgpt.com/backend-api/codex/responses",
        vec![
            ("x-sub2api-codex-ws-max-conns".into(), " 3 ".into()),
            ("authorization".into(), "Bearer t".into()),
        ],
        None,
    );
    let p = prepare(&spec).unwrap();
    assert_eq!(p.max_conns, Some(3));
    assert_eq!(p.account_key, "account:1");
    assert!(!p.logical_headers.contains_key(WS_MAX_CONNS_HEADER));
    spec.headers[0].1 = "999999".into();
    assert_eq!(prepare(&spec).unwrap().max_conns, Some(1024));
    spec.headers[0].1 = "0".into();
    assert_eq!(prepare(&spec).unwrap().max_conns, None);
    spec.headers.remove(0);
    assert_eq!(prepare(&spec).unwrap().max_conns, None);
}

#[tokio::test]
async fn ws_private_proxy_enforces_public_target_host_and_blocks_cloud_metadata() {
    use std::sync::atomic::{AtomicUsize, Ordering};

    // Cloud metadata targets are blocked even when allow_private=true.
    for meta_ws in [
        "ws://169.254.169.254/ws",
        "ws://100.100.100.200/ws",
        "ws://[fd00:ec2::254]/ws",
        "ws://metadata.google.internal/ws",
    ] {
        let spec = spec_for(meta_ws, vec![], None);
        assert!(
            prepare(&spec).is_err(),
            "expected cloud metadata WS target {meta_ws} to be rejected even when allow_private=true"
        );
    }

    // With allow_private=false and allow_private_proxy=true, single-label internal hosts
    // must be rejected before connecting to the private proxy.
    let proxy_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let proxy_addr = proxy_listener.local_addr().unwrap();
    let proxy_hits = Arc::new(AtomicUsize::new(0));
    let hits_clone = Arc::clone(&proxy_hits);
    tokio::spawn(async move {
        while let Ok((_sock, _)) = proxy_listener.accept().await {
            hits_clone.fetch_add(1, Ordering::SeqCst);
        }
    });

    let mut spec = spec_for(
        "wss://valkey:6379/backend-api/codex/responses",
        vec![("authorization".into(), "Bearer tok".into())],
        Some(format!("http://{proxy_addr}")),
    );
    spec.allow_private = false;
    spec.allow_private_proxy = true;

    let prepared = prepare(&spec).unwrap();
    let err = match connect(&prepared, &prepared.logical_headers, &spec).await {
        Ok(_) => panic!("expected wss://valkey:6379 via private proxy to be blocked"),
        Err(e) => e,
    };
    assert!(err.contains("not allowed"), "{err}");
    assert_eq!(
        proxy_hits.load(Ordering::SeqCst),
        0,
        "private proxy must not be dialed when the WS target host fails the static check"
    );
}
