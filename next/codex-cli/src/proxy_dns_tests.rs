//! Who resolves the target of a proxied request. We add no lookup of our own and dial the
//! configured scheme: with `socks5h` the proxy resolves the name, with `socks5` reqwest does,
//! through `GuardedDnsResolver`. The canary name does not exist, so a local lookup fails
//! before anything reaches the SOCKS5 listener.

use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;

use bytes::Bytes;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;
use tokio::task::JoinHandle;

use crate::http_client::{CodexHttpPool, HttpRequestSpec};
use crate::ws_upstream;

const CANARY: &str = "zero-dns-canary.invalid";
const NOT_ALLOWED: &str = "not allowed";

/// What a client asked a SOCKS5 proxy to connect to.
#[derive(Debug, PartialEq, Eq)]
struct SocksConnect {
    command: u8,
    address_type: u8,
    address: Vec<u8>,
    port: u16,
}

/// Accepts one client, reads its CONNECT request and refuses it.
async fn socks5_recorder() -> (String, JoinHandle<SocksConnect>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap().to_string();
    let seen = tokio::spawn(async move {
        let (mut sock, _) = listener.accept().await.unwrap();
        let mut greeting = [0u8; 2];
        sock.read_exact(&mut greeting).await.unwrap();
        let mut methods = vec![0u8; greeting[1] as usize];
        sock.read_exact(&mut methods).await.unwrap();
        sock.write_all(&[5, 0]).await.unwrap();

        let mut head = [0u8; 4];
        sock.read_exact(&mut head).await.unwrap();
        let len = match head[3] {
            1 => 4,
            4 => 16,
            _ => sock.read_u8().await.unwrap() as usize,
        };
        let mut address = vec![0u8; len];
        sock.read_exact(&mut address).await.unwrap();
        let port = sock.read_u16().await.unwrap();
        sock.write_all(&[5, 4, 0, 1, 0, 0, 0, 0, 0, 0])
            .await
            .unwrap();
        SocksConnect {
            command: head[1],
            address_type: head[3],
            address,
            port,
        }
    });
    (addr, seen)
}

async fn counting_listener() -> (String, Arc<AtomicUsize>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap().to_string();
    let accepted = Arc::new(AtomicUsize::new(0));
    let counter = Arc::clone(&accepted);
    tokio::spawn(async move {
        while listener.accept().await.is_ok() {
            counter.fetch_add(1, Ordering::SeqCst);
        }
    });
    (addr, accepted)
}

fn spec(url: &str, proxy: String, tls: &str) -> HttpRequestSpec {
    HttpRequestSpec {
        method: "GET".into(),
        url: url.into(),
        headers: vec![("x-sub2api-codex-tls-profile".into(), tls.into())],
        proxy: Some(proxy),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    }
}

async fn http_error(spec: &HttpRequestSpec) -> String {
    CodexHttpPool::new_bridge()
        .execute(spec, Bytes::new())
        .await
        .unwrap_err()
}

async fn ws_error(spec: &HttpRequestSpec) -> String {
    let prepared = match ws_upstream::prepare(spec) {
        Ok(prepared) => prepared,
        Err(e) => return e,
    };
    match ws_upstream::connect(&prepared, &prepared.logical_headers, spec).await {
        Ok(_) => panic!("{} must not connect", spec.url),
        Err(e) => e,
    }
}

fn canary_connect() -> SocksConnect {
    SocksConnect {
        command: 1,
        address_type: 3,
        address: CANARY.as_bytes().to_vec(),
        port: 443,
    }
}

#[tokio::test]
async fn http_leaves_the_target_name_to_the_socks5h_proxy() {
    for tls in ["native", "rustls"] {
        let (addr, seen) = socks5_recorder().await;
        let url = format!("https://{CANARY}/backend-api/wham/usage");
        let err = http_error(&spec(&url, format!("socks5h://{addr}"), tls)).await;
        assert!(!err.contains(NOT_ALLOWED), "{tls}: {err}");
        assert_eq!(seen.await.unwrap(), canary_connect(), "{tls}");
    }
}

#[tokio::test]
async fn http_does_not_upgrade_socks5_to_socks5h() {
    for tls in ["native", "rustls"] {
        // The name is resolved here, which fails: the proxy never learns it.
        let (addr, accepted) = counting_listener().await;
        let url = format!("https://{CANARY}/backend-api/wham/usage");
        let err = http_error(&spec(&url, format!("socks5://{addr}"), tls)).await;
        assert!(!err.contains(NOT_ALLOWED), "{tls}: {err}");
        assert_eq!(accepted.load(Ordering::SeqCst), 0, "{tls}: {err}");

        // The same route does reach the proxy once there is an address to ask for.
        let (addr, seen) = socks5_recorder().await;
        http_error(&spec("https://1.1.1.1/", format!("socks5://{addr}"), tls)).await;
        let want = SocksConnect {
            command: 1,
            address_type: 1,
            address: vec![1, 1, 1, 1],
            port: 443,
        };
        assert_eq!(seen.await.unwrap(), want, "{tls}");
    }
}

/// The official tungstenite fork sends the name to the proxy under both schemes.
#[tokio::test]
async fn websocket_leaves_the_target_name_to_the_socks5_proxy() {
    for scheme in ["socks5", "socks5h"] {
        let (addr, seen) = socks5_recorder().await;
        let url = format!("wss://{CANARY}/backend-api/codex/responses");
        let err = ws_error(&spec(&url, format!("{scheme}://{addr}"), "native")).await;
        assert!(!err.contains(NOT_ALLOWED), "{scheme}: {err}");
        assert_eq!(seen.await.unwrap(), canary_connect(), "{scheme}");
    }
}

#[tokio::test]
async fn private_targets_are_refused_before_the_proxy_is_dialed() {
    let (addr, accepted) = counting_listener().await;
    for target in [
        "169.254.169.254/latest/meta-data",
        "10.0.0.1/",
        "127.0.0.1/",
        "[::1]/",
        "localhost/",
        "valkey/",
        "db.internal/",
        "printer.local/",
        "metadata.google.internal/",
    ] {
        let err = http_error(&spec(
            &format!("https://{target}"),
            format!("socks5://{addr}"),
            "native",
        ))
        .await;
        assert!(err.contains(NOT_ALLOWED), "https {target}: {err}");
        let err = ws_error(&spec(
            &format!("wss://{target}"),
            format!("socks5://{addr}"),
            "native",
        ))
        .await;
        assert!(err.contains(NOT_ALLOWED), "wss {target}: {err}");
    }
    assert_eq!(accepted.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn the_proxy_host_itself_is_no_target() {
    for (host, proxy) in [
        ("warp.example.com", "socks5://warp.example.com:1080"),
        ("Warp.Example.com.", "http://warp.example.com:8080"),
    ] {
        let url = format!("https://{host}/");
        let err = http_error(&spec(&url, proxy.into(), "native")).await;
        assert!(err.contains(NOT_ALLOWED), "{host}: {err}");
    }
}
