//! The loopback leg of the relay: large messages from the hub, and how its
//! failures are told apart from the upstream's.

use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use tokio::io::DuplexStream;
use tokio::task::JoinHandle;
use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
use tokio_tungstenite::tungstenite::protocol::{CloseFrame, Role, WebSocketConfig};
use tokio_tungstenite::tungstenite::{Error as WsError, Message};
use tokio_tungstenite::WebSocketStream;

use super::{local_ipc_ws_config, run, ConnState, UpstreamPump};
use crate::wire_tap::{ObsCtx, WireTap};

const WAIT: Duration = Duration::from_secs(60);

fn state() -> ConnState {
    ConnState::new(WireTap::noop(), ObsCtx::default(), None, None, None, None)
}

async fn pair(
    server_config: Option<WebSocketConfig>,
) -> (WebSocketStream<DuplexStream>, WebSocketStream<DuplexStream>) {
    let (client_io, server_io) = tokio::io::duplex(1 << 20);
    (
        WebSocketStream::from_raw_socket(client_io, Role::Client, None).await,
        WebSocketStream::from_raw_socket(server_io, Role::Server, server_config).await,
    )
}

/// A relay between a hub and an upstream that takes messages of any size.
async fn relay(
    local_config: Option<WebSocketConfig>,
) -> (
    WebSocketStream<DuplexStream>,
    WebSocketStream<DuplexStream>,
    JoinHandle<()>,
) {
    let (hub, local) = pair(local_config).await;
    let (upstream, server) = pair(Some(local_ipc_ws_config())).await;
    (hub, server, tokio::spawn(run(local, upstream, state())))
}

fn create(input_bytes: usize) -> String {
    format!(
        r#"{{"type":"response.create","model":"gpt-6","input":"{}"}}"#,
        "x".repeat(input_bytes)
    )
}

async fn next_close(hub: &mut WebSocketStream<DuplexStream>) -> CloseFrame {
    let message = tokio::time::timeout(WAIT, hub.next()).await.unwrap();
    match message {
        Some(Ok(Message::Close(Some(frame)))) => frame,
        other => panic!("expected a Close, got {other:?}"),
    }
}

#[test]
fn only_the_local_socket_is_unlimited() {
    let local = local_ipc_ws_config();
    assert_eq!((local.max_message_size, local.max_frame_size), (None, None));
    let upstream = crate::ws_upstream::websocket_config();
    assert_eq!(upstream.max_message_size, Some(64 << 20));
    assert_eq!(upstream.max_frame_size, Some(16 << 20));
}

/// Above the library's 16 MiB frame and 64 MiB message defaults: the message
/// reaches the upstream, and the upstream's own 1009 reaches the hub.
#[tokio::test]
async fn large_single_frames_reach_the_upstream_and_its_1009_comes_back() {
    for mib in [20, 128] {
        let (mut hub, mut server, relay) = relay(Some(local_ipc_ws_config())).await;
        let sent = create(mib << 20);
        let expected = sent.len();
        let hub_task = tokio::spawn(async move {
            hub.send(Message::text(sent)).await.unwrap();
            next_close(&mut hub).await
        });
        let received = tokio::time::timeout(WAIT, server.next()).await.unwrap();
        let Some(Ok(Message::Text(text))) = received else {
            panic!("{mib} MiB: the upstream got no text message");
        };
        assert!(text.len() >= expected, "{mib} MiB: got {}", text.len());
        server
            .send(Message::Close(Some(CloseFrame {
                code: CloseCode::Size,
                reason: "message too big".into(),
            })))
            .await
            .unwrap();
        let close = hub_task.await.unwrap();
        assert_eq!(close.code, CloseCode::Size);
        assert_eq!(close.reason.as_str(), "message too big");
        tokio::time::timeout(WAIT, relay).await.unwrap().unwrap();
    }
}

#[tokio::test]
async fn a_local_message_over_a_limit_is_answered_with_1009() {
    let mut limited = WebSocketConfig::default();
    limited.max_message_size = Some(1024);
    limited.max_frame_size = Some(1024);
    let (mut hub, _server, relay) = relay(Some(limited)).await;
    hub.send(Message::text(create(4096))).await.unwrap();
    let close = next_close(&mut hub).await;
    assert_eq!(close.code, CloseCode::Size);
    assert_eq!(close.reason.as_str(), "message too large");
    tokio::time::timeout(WAIT, relay).await.unwrap().unwrap();
}

#[tokio::test]
async fn next_local_tells_a_close_from_a_failure() {
    let (upstream, _server) = pair(None).await;
    let (to_local, mut from_relay) = tokio::sync::mpsc::channel(4);
    let mut pump = UpstreamPump::new(upstream, to_local, state());
    for closed in [WsError::ConnectionClosed, WsError::AlreadyClosed] {
        let mut local = futures_util::stream::iter([Err(closed)]);
        assert!(matches!(pump.next_local(&mut local).await, Ok(None)));
    }
    let broken = WsError::Io(std::io::ErrorKind::ConnectionReset.into());
    let mut local = futures_util::stream::iter([Err(broken)]);
    assert!(matches!(
        pump.next_local(&mut local).await,
        Err(WsError::Io(_))
    ));
    assert!(from_relay.try_recv().is_err(), "nothing to tell the hub");
}
