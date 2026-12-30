//! Port of `codex-rs` `WsPump` (`responses_websocket.rs`), rejecting all binary
//! WebSocket frames on both inbound (Core -> Bridge) and outbound (Upstream -> Core) hops.

use std::future::poll_fn;
use std::task::{ready, Context, Poll};
use std::time::Duration;

use futures_util::{Sink, SinkExt, Stream, StreamExt};
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::error::ProtocolError;
use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
use tokio_tungstenite::tungstenite::protocol::CloseFrame;
use tokio_tungstenite::tungstenite::{Error as WsError, Message, Utf8Bytes};
use tokio_util::sync::PollSender;

use super::{request_frames, ConnState, Outbound};

const RECEIVE_BATCH_SIZE: usize = 32;
const UPLOAD_READ_AHEAD_BYTES: usize = 1024 * 1024;
const TO_CORE_QUEUE: usize = 64;
const WRITER_DRAIN_TIMEOUT: Duration = Duration::from_secs(5);

pub(crate) struct UpstreamPump<S> {
    socket: S,
    to_local: PollSender<Message>,
    pub state: ConnState,
    read_budget: Option<usize>,
    queued_pongs: usize,
    pub(crate) close_mirrored: bool,
    /// The local socket failed, not the upstream.
    local_failed: bool,
}

impl<S> UpstreamPump<S>
where
    S: Stream<Item = Result<Message, WsError>> + Sink<Message, Error = WsError> + Unpin,
{
    pub(crate) fn new(socket: S, to_local: mpsc::Sender<Message>, state: ConnState) -> Self {
        Self {
            socket,
            to_local: PollSender::new(to_local),
            state,
            read_budget: None,
            queued_pongs: 0,
            close_mirrored: false,
            local_failed: false,
        }
    }

    fn poll_incoming(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), WsError>> {
        if self.queued_pongs != 0 && self.socket.poll_flush_unpin(cx)?.is_ready() {
            self.queued_pongs = 0;
        }
        for _ in 0..RECEIVE_BATCH_SIZE {
            if self.read_budget == Some(0) {
                return Poll::Ready(Ok(()));
            }
            if self.queued_pongs >= RECEIVE_BATCH_SIZE {
                return Poll::Pending;
            }
            if ready!(self.to_local.poll_reserve(cx)).is_err() {
                return Poll::Ready(Err(WsError::ConnectionClosed));
            }
            let Some(message) = ready!(self.socket.poll_next_unpin(cx)).transpose()? else {
                return Poll::Ready(Err(WsError::ConnectionClosed));
            };
            if let Some(budget) = &mut self.read_budget {
                if !matches!(message, Message::Ping(_) | Message::Pong(_)) {
                    *budget = budget.saturating_sub(message.len() + std::mem::size_of::<Message>());
                }
            }
            match message {
                Message::Ping(_) => match self.socket.poll_flush_unpin(cx) {
                    Poll::Ready(Ok(())) => self.queued_pongs = 0,
                    Poll::Ready(Err(error)) => return Poll::Ready(Err(error)),
                    Poll::Pending => self.queued_pongs += 1,
                },
                Message::Pong(_) => {}
                Message::Text(text) => {
                    self.state.observe_upstream(text.as_str());
                    if self.to_local.send_item(Message::Text(text)).is_err() {
                        return Poll::Ready(Err(WsError::ConnectionClosed));
                    }
                }
                // `codex-rs/codex-api/src/endpoint/responses_websocket.rs:1313-1315`:
                // unexpected binary websocket event from upstream is a fatal protocol error.
                Message::Binary(_) => {
                    return Poll::Ready(Err(WsError::Protocol(
                        ProtocolError::ResetWithoutClosingHandshake,
                    )));
                }
                Message::Frame(_) => {
                    if self.to_local.send_item(message).is_err() {
                        return Poll::Ready(Err(WsError::ConnectionClosed));
                    }
                }
                Message::Close(frame) => {
                    self.close_mirrored = self.to_local.send_item(Message::Close(frame)).is_ok();
                    return Poll::Ready(Err(WsError::ConnectionClosed));
                }
            }
        }
        cx.waker().wake_by_ref();
        Poll::Pending
    }

    async fn drive<T>(
        &mut self,
        mut operation: impl FnMut(&mut S, &mut Context<'_>) -> Poll<Result<T, WsError>>,
    ) -> Result<T, WsError> {
        let mut first = self.read_budget.is_some();
        poll_fn(|cx| {
            let read_first = std::mem::take(&mut first);
            if read_first {
                if let Poll::Ready(Err(e)) = self.poll_incoming(cx) {
                    return Poll::Ready(Err(e));
                }
            }
            let result = operation(&mut self.socket, cx);
            if !read_first && result.is_pending() {
                if let Poll::Ready(Err(e)) = self.poll_incoming(cx) {
                    return Poll::Ready(Err(e));
                }
            }
            result
        })
        .await
    }

    pub(crate) async fn send_text(&mut self, text: String) -> Result<(), WsError> {
        self.read_budget = Some(UPLOAD_READ_AHEAD_BYTES);
        for frame in request_frames(Utf8Bytes::from(text)) {
            self.send_one(frame).await?;
        }
        self.read_budget = None;
        Ok(())
    }

    async fn send_one(&mut self, message: Message) -> Result<(), WsError> {
        let mut frame = Some(message);
        self.drive(|socket, cx| {
            if frame.is_some() {
                ready!(socket.poll_ready_unpin(cx))?;
            }
            if let Some(frame) = frame.take() {
                socket.start_send_unpin(frame)?;
            }
            socket.poll_flush_unpin(cx)
        })
        .await
    }

    /// The next local message; `Ok(None)` once the local side closed. A local
    /// message over a size limit is answered with a 1009 Close before its error.
    pub(crate) async fn next_local<L>(&mut self, local: &mut L) -> Result<Option<Message>, WsError>
    where
        L: Stream<Item = Result<Message, WsError>> + Unpin,
    {
        let item = poll_fn(|cx| {
            if let Poll::Ready(item) = local.poll_next_unpin(cx) {
                return Poll::Ready(Ok(item));
            }
            match self.poll_incoming(cx) {
                Poll::Ready(Err(e)) => Poll::Ready(Err(e)),
                _ => Poll::Pending,
            }
        })
        .await?;
        match item.transpose() {
            Err(WsError::ConnectionClosed | WsError::AlreadyClosed) => Ok(None),
            Err(error) => {
                self.local_failed = true;
                if matches!(error, WsError::Capacity(_)) {
                    self.close_local_too_big().await;
                }
                Err(error)
            }
            received => received,
        }
    }

    async fn close_local_too_big(&mut self) {
        let close = Message::Close(Some(CloseFrame {
            code: CloseCode::Size,
            reason: Utf8Bytes::from_static("message too large"),
        }));
        // The queue stays full when the local side stopped reading.
        let reserve = poll_fn(|cx| self.to_local.poll_reserve(cx));
        let reserved = tokio::time::timeout(WRITER_DRAIN_TIMEOUT, reserve).await;
        self.close_mirrored =
            matches!(reserved, Ok(Ok(()))) && self.to_local.send_item(close).is_ok();
    }
}

/// Runs one relay until either side ends. The upstream is dropped without a
/// Close frame (and without a TLS close_notify), as `codex-rs` does.
pub(crate) async fn run<L, U>(local: L, upstream: U, state: ConnState)
where
    L: Stream<Item = Result<Message, WsError>>
        + Sink<Message, Error = WsError>
        + Unpin
        + Send
        + 'static,
    U: Stream<Item = Result<Message, WsError>> + Sink<Message, Error = WsError> + Unpin,
{
    let (mut local_tx, mut local_rx) = local.split();
    let (to_local, mut from_relay) = mpsc::channel::<Message>(TO_CORE_QUEUE);
    let writer = tokio::spawn(async move {
        while let Some(message) = from_relay.recv().await {
            let closing = matches!(message, Message::Close(_));
            if local_tx.send(message).await.is_err() || closing {
                break;
            }
        }
        let _ = local_tx.flush().await;
    });

    let mut pump = UpstreamPump::new(upstream, to_local.clone(), state);
    let mut upstream_gone = false;
    loop {
        let message = match pump.next_local(&mut local_rx).await {
            Ok(Some(m)) => m,
            Ok(None) => break,
            Err(error) => {
                upstream_gone = !pump.local_failed;
                if pump.local_failed {
                    eprintln!("sub2api-codex-cli: local websocket error: {error}");
                }
                break;
            }
        };
        let outbound_text = match &message {
            Message::Text(text) => Some(text.as_str()),
            Message::Binary(_) => {
                let _ = to_local
                    .send(Message::Close(Some(CloseFrame {
                        code: CloseCode::Unsupported,
                        reason: Utf8Bytes::from_static("binary websocket frames are not supported"),
                    })))
                    .await;
                break;
            }
            Message::Ping(_) | Message::Pong(_) | Message::Frame(_) => None,
            Message::Close(_) => break,
        };
        if let Some(text) = outbound_text {
            let sent = match pump.state.prepare_outbound(text) {
                Outbound::Send(s) => pump.send_text(s).await,
                Outbound::Reply(event) => {
                    let _ = to_local.send(Message::text(event)).await;
                    Ok(())
                }
            };
            if sent.is_err() {
                upstream_gone = true;
                break;
            }
        }
    }
    pump.state.finish_on_disconnect(upstream_gone);
    if upstream_gone && !pump.close_mirrored {
        let _ = to_local.try_send(Message::Close(Some(CloseFrame {
            code: CloseCode::Error,
            reason: Utf8Bytes::from_static("upstream connection lost"),
        })));
    }
    drop(pump);
    drop(to_local);
    drop(local_rx);
    let mut writer = writer;
    if tokio::time::timeout(WRITER_DRAIN_TIMEOUT, &mut writer)
        .await
        .is_err()
    {
        writer.abort();
    }
}
