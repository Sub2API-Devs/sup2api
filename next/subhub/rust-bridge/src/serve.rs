//! Accept loop and connection draining.

use std::convert::Infallible;
use std::future::Future;
use std::time::Duration;

use http::{Request, Response};
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::sync::watch;
use tokio::task::JoinSet;
use tokio::time::Instant;

#[cfg(unix)]
use crate::prepare_unix_listener;
use crate::{
    bind_loopback_tcp, spawn_shutdown_watcher, write_ready_banner, BoxBody, BridgeAccept,
    ServeListenTarget,
};

const ACCEPT_RETRY_MIN: Duration = Duration::from_millis(50);
const ACCEPT_RETRY_MAX: Duration = Duration::from_secs(1);

#[derive(Debug, Clone, Copy)]
pub struct ServeOptions {
    /// Version the ready line reports.
    pub version: &'static str,
    /// How long calls in flight may go on after a shutdown request. Zero cuts
    /// them off at once.
    pub drain_timeout: Duration,
}

/// Binds `target`, prints the ready line, and serves until a signal or stdin EOF.
///
/// `make_handler` runs after the ready line is flushed, so a handler that writes
/// to stdout cannot get in front of it.
pub async fn serve_with_handler<M, H, F>(
    target: ServeListenTarget,
    options: ServeOptions,
    make_handler: M,
) -> Result<(), String>
where
    M: FnOnce() -> H,
    H: Fn(Request<Incoming>) -> F + Clone + Send + 'static,
    F: Future<Output = Response<BoxBody>> + Send + 'static,
{
    target.ensure_supported()?;
    match target {
        ServeListenTarget::Tcp(bind_addr) => {
            let (listener, addr) = bind_loopback_tcp(&bind_addr).await?;
            announce_and_serve(listener, "tcp", &addr.to_string(), options, make_handler).await
        }
        #[cfg(unix)]
        ServeListenTarget::Unix(path) => {
            let bound = prepare_unix_listener(&path)?;
            let addr = path.to_string_lossy();
            announce_and_serve(bound, "unix", &addr, options, make_handler).await
        }
        #[cfg(not(unix))]
        ServeListenTarget::Unix(_) => unreachable!("rejected by ensure_supported"),
    }
}

async fn announce_and_serve<L, M, H, F>(
    listener: L,
    network: &'static str,
    addr: &str,
    options: ServeOptions,
    make_handler: M,
) -> Result<(), String>
where
    L: BridgeAccept,
    M: FnOnce() -> H,
    H: Fn(Request<Incoming>) -> F + Clone + Send + 'static,
    F: Future<Output = Response<BoxBody>> + Send + 'static,
{
    // Before the ready line: the parent may signal us as soon as it reads it.
    let shutdown = spawn_shutdown_watcher()?;
    write_ready_banner(network, addr, options.version)?;
    serve_listener(listener, make_handler(), shutdown, options.drain_timeout).await;
    Ok(())
}

/// Serves `listener` until `shutdown` turns true (or its sender is gone), then
/// closes the listener and gives open connections `drain_timeout` to finish.
/// Connections a handler upgraded are its own and are not waited for.
///
/// A failing accept (out of file descriptors, say) is retried after a growing pause: the
/// connection stays pending, so an immediate retry would fail again and spin.
pub async fn serve_listener<L, H, F>(
    listener: L,
    handler: H,
    mut shutdown: watch::Receiver<bool>,
    drain_timeout: Duration,
) where
    L: BridgeAccept,
    H: Fn(Request<Incoming>) -> F + Clone + Send + 'static,
    F: Future<Output = Response<BoxBody>> + Send + 'static,
{
    let mut conns = JoinSet::new();
    let mut retry_delay = ACCEPT_RETRY_MIN;
    let mut accept_at = Instant::now();
    loop {
        // The pause ends at a fixed time, however often the other branches restart it.
        let accept = async {
            tokio::time::sleep_until(accept_at).await;
            listener.accept_stream().await
        };
        tokio::select! {
            _ = shutdown_requested(&mut shutdown) => break,
            Some(_) = conns.join_next(), if !conns.is_empty() => {}
            accepted = accept => match accepted {
                Ok(stream) => {
                    retry_delay = ACCEPT_RETRY_MIN;
                    conns.spawn(serve_conn(stream, handler.clone(), shutdown.clone()));
                }
                Err(e) => {
                    eprintln!("bridge: accept failed, retrying in {retry_delay:?}: {e}");
                    accept_at = Instant::now() + retry_delay;
                    retry_delay = (retry_delay * 2).min(ACCEPT_RETRY_MAX);
                }
            },
        }
    }
    drop(listener);

    if !drain_timeout.is_zero() {
        let drained = async { while conns.join_next().await.is_some() {} };
        let _ = tokio::time::timeout(drain_timeout, drained).await;
    }
    conns.abort_all();
}

async fn shutdown_requested(shutdown: &mut watch::Receiver<bool>) {
    let _ = shutdown.wait_for(|requested| *requested).await;
}

async fn serve_conn<IO, H, F>(io: IO, handler: H, mut shutdown: watch::Receiver<bool>)
where
    IO: AsyncRead + AsyncWrite + Unpin + Send + 'static,
    H: Fn(Request<Incoming>) -> F + Send + 'static,
    F: Future<Output = Response<BoxBody>> + Send + 'static,
{
    let svc = service_fn(move |req| {
        let answer = handler(req);
        async move { Ok::<_, Infallible>(answer.await) }
    });
    let builder = ServerBuilder::new(TokioExecutor::new());
    let conn = builder.serve_connection_with_upgrades(TokioIo::new(io), svc);
    tokio::pin!(conn);
    tokio::select! {
        _ = conn.as_mut() => return,
        _ = shutdown_requested(&mut shutdown) => conn.as_mut().graceful_shutdown(),
    }
    let _ = conn.await;
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::full_body;
    use http::{header, HeaderValue, StatusCode};
    use std::sync::{Arc, Mutex};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpStream;
    use tokio::task::JoinHandle;

    const LONG: Duration = Duration::from_secs(10);

    /// `/slow` answers after 300ms, `/hang` never does, `/upgrade` echoes bytes.
    async fn handler(mut req: Request<Incoming>) -> Response<BoxBody> {
        match req.uri().path() {
            "/slow" => tokio::time::sleep(Duration::from_millis(300)).await,
            "/hang" => std::future::pending::<()>().await,
            "/upgrade" => {
                let upgraded = hyper::upgrade::on(&mut req);
                tokio::spawn(async move {
                    let (mut rd, mut wr) = tokio::io::split(TokioIo::new(upgraded.await.unwrap()));
                    let _ = tokio::io::copy(&mut rd, &mut wr).await;
                });
                let mut resp = Response::new(full_body(""));
                *resp.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
                let headers = resp.headers_mut();
                headers.insert(header::UPGRADE, HeaderValue::from_static("echo"));
                headers.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
                return resp;
            }
            _ => {}
        }
        Response::new(full_body("done"))
    }

    async fn start(drain: Duration) -> (std::net::SocketAddr, watch::Sender<bool>, JoinHandle<()>) {
        let (listener, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        let (tx, rx) = watch::channel(false);
        (
            addr,
            tx,
            tokio::spawn(serve_listener(listener, handler, rx, drain)),
        )
    }

    async fn send(mut stream: impl AsyncWrite + Unpin, path: &str) {
        let req = format!("GET {path} HTTP/1.1\r\nhost: bridge\r\n\r\n");
        stream.write_all(req.as_bytes()).await.unwrap();
    }

    async fn read_until(stream: &mut (impl AsyncRead + Unpin), end: &str) -> String {
        let mut got = Vec::new();
        while !got.ends_with(end.as_bytes()) {
            let mut byte = [0u8];
            let n = stream.read(&mut byte).await.unwrap();
            assert_eq!(n, 1, "closed early: {:?}", String::from_utf8_lossy(&got));
            got.push(byte[0]);
        }
        String::from_utf8(got).unwrap()
    }

    async fn stops_within(server: JoinHandle<()>, limit: Duration) {
        tokio::time::timeout(limit, server)
            .await
            .expect("server still running")
            .unwrap();
    }

    #[tokio::test]
    async fn idle_connections_do_not_hold_up_shutdown() {
        let (addr, tx, server) = start(LONG).await;
        let mut stream = TcpStream::connect(addr).await.unwrap();
        send(&mut stream, "/").await;
        assert!(read_until(&mut stream, "done").await.contains("200 OK"));
        tx.send(true).unwrap();
        stops_within(server, Duration::from_secs(3)).await;
        assert!(TcpStream::connect(addr).await.is_err());
    }

    #[tokio::test]
    async fn calls_in_flight_finish_within_the_drain_timeout() {
        let (addr, tx, server) = start(LONG).await;
        let mut stream = TcpStream::connect(addr).await.unwrap();
        send(&mut stream, "/slow").await;
        tokio::time::sleep(Duration::from_millis(50)).await;
        tx.send(true).unwrap();
        assert!(read_until(&mut stream, "done").await.contains("200 OK"));
        stops_within(server, Duration::from_secs(3)).await;
    }

    #[tokio::test]
    async fn drain_timeout_cuts_off_stuck_calls() {
        for drain in [Duration::ZERO, Duration::from_millis(200)] {
            let (addr, tx, server) = start(drain).await;
            let mut stream = TcpStream::connect(addr).await.unwrap();
            send(&mut stream, "/hang").await;
            tokio::time::sleep(Duration::from_millis(50)).await;
            let asked = Instant::now();
            tx.send(true).unwrap();
            stops_within(server, Duration::from_secs(3)).await;
            assert!(asked.elapsed() >= drain);
            let mut rest = Vec::new();
            let _ = stream.read_to_end(&mut rest).await;
            assert!(rest.is_empty());
        }
    }

    /// Records when it is asked for a connection; only the calls in `good` get one.
    struct FlakyListener {
        good: &'static [usize],
        calls: Arc<Mutex<Vec<Instant>>>,
    }

    impl BridgeAccept for FlakyListener {
        type Stream = tokio::io::DuplexStream;

        async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
            let mut calls = self.calls.lock().unwrap();
            calls.push(Instant::now());
            if self.good.contains(&(calls.len() - 1)) {
                return Ok(tokio::io::duplex(64).0);
            }
            Err(std::io::Error::other("too many open files"))
        }
    }

    /// Runs a `FlakyListener` for `run`, stops it and returns the pauses between its calls.
    async fn accept_pauses(good: &'static [usize], run: Duration) -> Vec<Duration> {
        let calls = Arc::new(Mutex::new(Vec::new()));
        let listener = FlakyListener {
            good,
            calls: calls.clone(),
        };
        let (tx, rx) = watch::channel(false);
        let server = tokio::spawn(serve_listener(listener, handler, rx, Duration::ZERO));
        tokio::time::sleep(run).await;
        // The server is in a pause now; shutdown must cut it short.
        tx.send(true).unwrap();
        stops_within(server, Duration::from_millis(200)).await;
        let calls = calls.lock().unwrap();
        calls.windows(2).map(|w| w[1] - w[0]).collect()
    }

    #[tokio::test]
    async fn failing_accepts_back_off_instead_of_spinning() {
        let pauses = accept_pauses(&[], Duration::from_millis(500)).await;
        // Calls at 0, 50, 150 and 350ms, fewer on a busy machine.
        assert!((1..=3).contains(&pauses.len()), "{pauses:?}");
        for (pause, want) in pauses.iter().zip([50, 100, 200]) {
            assert!(*pause >= Duration::from_millis(want), "{pauses:?}");
        }
    }

    #[tokio::test]
    async fn an_accepted_connection_resets_the_backoff() {
        // Fails at 0, 50 and 150ms, accepts at 350ms, fails at once, again 50ms later.
        let pauses = accept_pauses(&[3], Duration::from_millis(1000)).await;
        assert!(pauses.len() >= 5, "{pauses:?}");
        assert!(pauses[2] >= Duration::from_millis(200), "{pauses:?}");
        assert!(pauses[4] >= Duration::from_millis(50), "{pauses:?}");
        assert!(pauses[4] < Duration::from_millis(200), "{pauses:?}");
    }

    #[tokio::test]
    async fn supports_http_upgrades() {
        let (addr, tx, server) = start(LONG).await;
        let mut stream = TcpStream::connect(addr).await.unwrap();
        stream
            .write_all(
                b"GET /upgrade HTTP/1.1\r\nhost: bridge\r\nconnection: Upgrade\r\nupgrade: echo\r\n\r\n",
            )
            .await
            .unwrap();
        assert!(read_until(&mut stream, "\r\n\r\n").await.contains("101"));
        stream.write_all(b"ping").await.unwrap();
        assert_eq!(read_until(&mut stream, "ping").await, "ping");
        tx.send(true).unwrap();
        stops_within(server, Duration::from_secs(3)).await;
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn unix_socket_serves_and_is_removed_on_shutdown() {
        let dir = std::env::temp_dir().join(format!("subhub-bridge-serve-{}", std::process::id()));
        let sock = dir.join("bridge.sock");
        let bound = prepare_unix_listener(&sock).unwrap();
        let (tx, rx) = watch::channel(false);
        let server = tokio::spawn(serve_listener(bound, handler, rx, LONG));

        let mut stream = tokio::net::UnixStream::connect(&sock).await.unwrap();
        send(&mut stream, "/").await;
        assert!(read_until(&mut stream, "done").await.contains("200 OK"));
        tx.send(true).unwrap();
        stops_within(server, Duration::from_secs(3)).await;
        assert!(!sock.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }
}
