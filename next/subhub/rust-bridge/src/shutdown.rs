//! Shutdown requests: a signal, or the parent closing our stdin.

use std::future::Future;

use tokio::io::AsyncReadExt;
use tokio::sync::watch;

/// Resolves on SIGTERM or SIGINT. The handlers are installed before this returns,
/// so a signal that follows the ready line always reaches the clean shutdown.
#[cfg(unix)]
pub fn shutdown_signal() -> Result<impl Future<Output = ()>, String> {
    use tokio::signal::unix::{signal, SignalKind};

    let mut sigterm =
        signal(SignalKind::terminate()).map_err(|e| format!("install SIGTERM handler: {e}"))?;
    let mut sigint =
        signal(SignalKind::interrupt()).map_err(|e| format!("install SIGINT handler: {e}"))?;
    Ok(async move {
        tokio::select! {
            _ = sigterm.recv() => {}
            _ = sigint.recv() => {}
        }
    })
}

#[cfg(not(unix))]
pub fn shutdown_signal() -> Result<impl Future<Output = ()>, String> {
    Ok(async {
        let _ = tokio::signal::ctrl_c().await;
    })
}

/// Reports a shutdown request: stdin EOF (the parent is gone) or a signal. Call it
/// before the ready line is written.
pub fn spawn_shutdown_watcher() -> Result<watch::Receiver<bool>, String> {
    let signalled = shutdown_signal()?;
    let (shutdown_tx, shutdown_rx) = watch::channel(false);
    let stdin_tx = shutdown_tx.clone();
    tokio::spawn(async move {
        let mut stdin = tokio::io::stdin();
        let mut buf = [0u8; 64];
        loop {
            match stdin.read(&mut buf).await {
                Ok(0) | Err(_) => {
                    let _ = stdin_tx.send(true);
                    break;
                }
                Ok(_) => {}
            }
        }
    });
    tokio::spawn(async move {
        signalled.await;
        let _ = shutdown_tx.send(true);
    });
    Ok(shutdown_rx)
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use std::time::Duration;

    /// A signal that arrives before anything polls the future is not lost, and
    /// does not kill the process.
    #[tokio::test]
    async fn signal_handlers_are_installed_before_the_first_poll() {
        extern "C" {
            fn raise(signum: i32) -> i32;
        }
        const SIGTERM: i32 = 15;

        let signalled = shutdown_signal().unwrap();
        // SAFETY: plain libc call; the handler for SIGTERM is installed above.
        assert_eq!(unsafe { raise(SIGTERM) }, 0);
        tokio::time::timeout(Duration::from_secs(5), signalled)
            .await
            .expect("SIGTERM was not reported");
    }
}
