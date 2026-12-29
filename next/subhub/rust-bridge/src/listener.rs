//! Loopback TCP and private Unix socket listeners.

use std::future::Future;
#[cfg(unix)]
use std::path::{Path, PathBuf};

use tokio::io::{AsyncRead, AsyncWrite};
use tokio::net::TcpListener;
#[cfg(unix)]
use tokio::net::UnixListener;

/// A listener the bridge can take connections from.
pub trait BridgeAccept {
    type Stream: AsyncRead + AsyncWrite + Unpin + Send + 'static;
    fn accept_stream(&self) -> impl Future<Output = std::io::Result<Self::Stream>> + Send;
}

impl BridgeAccept for TcpListener {
    type Stream = tokio::net::TcpStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (tcp, _) = self.accept().await?;
        let _ = tcp.set_nodelay(true);
        Ok(tcp)
    }
}

#[cfg(unix)]
impl BridgeAccept for UnixListener {
    type Stream = tokio::net::UnixStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (stream, _) = self.accept().await?;
        Ok(stream)
    }
}

/// The socket file goes away together with its listener.
#[cfg(unix)]
impl BridgeAccept for (UnixListener, UnixSocketGuard) {
    type Stream = tokio::net::UnixStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        self.0.accept_stream().await
    }
}

/// Binds `bind_addr`, refusing anything that is not loopback.
pub async fn bind_loopback_tcp(
    bind_addr: &str,
) -> Result<(TcpListener, std::net::SocketAddr), String> {
    let addrs: Vec<std::net::SocketAddr> = tokio::net::lookup_host(bind_addr)
        .await
        .map_err(|e| format!("resolve bind address {bind_addr}: {e}"))?
        .collect();
    if addrs.is_empty() {
        return Err(format!("bind {bind_addr}: resolved no socket addresses"));
    }
    if addrs.iter().any(|sa| !sa.ip().is_loopback()) {
        return Err(format!(
            "refusing non-loopback bind address {bind_addr:?}; bridge server must bind loopback"
        ));
    }
    let listener = TcpListener::bind(addrs.as_slice())
        .await
        .map_err(|e| format!("bind {bind_addr}: {e}"))?;
    let local_addr = listener
        .local_addr()
        .map_err(|e| format!("read local addr: {e}"))?;
    if !local_addr.ip().is_loopback() {
        return Err(format!(
            "refusing non-loopback bound address {local_addr}; bridge server must bind loopback"
        ));
    }
    Ok((listener, local_addr))
}

/// Removes the socket file on drop.
#[cfg(unix)]
pub struct UnixSocketGuard(PathBuf);

#[cfg(unix)]
impl Drop for UnixSocketGuard {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

#[cfg(unix)]
fn current_euid() -> u32 {
    extern "C" {
        fn geteuid() -> u32;
    }
    // SAFETY: `geteuid` has no parameters or preconditions on POSIX platforms.
    unsafe { geteuid() }
}

#[cfg(unix)]
fn ensure_private_parent_dir(parent: &Path) -> Result<(), String> {
    use std::os::unix::fs::{DirBuilderExt, MetadataExt, PermissionsExt};

    if parent.as_os_str().is_empty() {
        return Ok(());
    }
    if std::fs::symlink_metadata(parent).is_err() {
        let mut missing = Vec::new();
        let mut cur = Some(parent);
        while let Some(dir) = cur {
            if dir.as_os_str().is_empty() || std::fs::symlink_metadata(dir).is_ok() {
                break;
            }
            missing.push(dir.to_path_buf());
            cur = dir.parent();
        }
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(parent)
            .map_err(|e| format!("create socket parent dir {}: {e}", parent.display()))?;
        for dir in missing {
            std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700))
                .map_err(|e| format!("chmod 0700 {}: {e}", dir.display()))?;
        }
    }

    let meta = std::fs::symlink_metadata(parent)
        .map_err(|e| format!("inspect socket parent dir {}: {e}", parent.display()))?;
    if meta.file_type().is_symlink() {
        return Err(format!(
            "refusing symlinked socket parent dir {}",
            parent.display()
        ));
    }
    if !meta.is_dir() {
        return Err(format!(
            "socket parent {} is not a directory",
            parent.display()
        ));
    }
    let mode = meta.mode() & 0o7777;
    let is_sticky = (mode & 0o1000) != 0;
    if meta.uid() == current_euid() {
        if !is_sticky && (mode & 0o077) != 0 {
            std::fs::set_permissions(parent, std::fs::Permissions::from_mode(0o700))
                .map_err(|e| format!("chmod 0700 {}: {e}", parent.display()))?;
        }
    } else if !is_sticky && (mode & 0o022) != 0 {
        return Err(format!(
            "refusing insecure writable socket parent dir {} (mode {:04o})",
            parent.display(),
            mode
        ));
    }
    Ok(())
}

#[cfg(unix)]
fn bind_unix_listener_private(path: &Path) -> Result<UnixListener, String> {
    use std::os::unix::fs::PermissionsExt;

    #[cfg(any(
        target_os = "macos",
        target_os = "ios",
        target_os = "freebsd",
        target_os = "dragonfly"
    ))]
    type ModeT = u16;
    #[cfg(not(any(
        target_os = "macos",
        target_os = "ios",
        target_os = "freebsd",
        target_os = "dragonfly"
    )))]
    type ModeT = u32;

    extern "C" {
        fn umask(mask: ModeT) -> ModeT;
    }
    struct UmaskRestore(ModeT);
    impl Drop for UmaskRestore {
        fn drop(&mut self) {
            // SAFETY: restores prior process umask under `UMASK_MU`.
            unsafe {
                umask(self.0);
            }
        }
    }

    static UMASK_MU: std::sync::Mutex<()> = std::sync::Mutex::new(());
    let _lock = UMASK_MU.lock().unwrap_or_else(|e| e.into_inner());
    // SAFETY: sets restrictive 0o177 umask while serialized by `UMASK_MU` so the socket inode
    // is created 0o600 atomically with zero permissive window.
    let prev = unsafe { umask(0o177) };
    let _restore = UmaskRestore(prev);
    let listener = UnixListener::bind(path)
        .map_err(|e| format!("bind unix socket {}: {e}", path.display()))?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
        .map_err(|e| format!("chmod 0600 {}: {e}", path.display()))?;
    Ok(listener)
}

/// Binds a 0600 socket at `path`, replacing a stale file, inside a directory only
/// we can write to.
#[cfg(unix)]
pub fn prepare_unix_listener(path: &Path) -> Result<(UnixListener, UnixSocketGuard), String> {
    if let Some(parent) = path.parent().filter(|p| !p.as_os_str().is_empty()) {
        ensure_private_parent_dir(parent)?;
    }
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.is_dir() {
                return Err(format!("socket path {} is a directory", path.display()));
            }
            std::fs::remove_file(path)
                .map_err(|e| format!("remove stale socket {}: {e}", path.display()))?;
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("inspect socket path {}: {e}", path.display())),
    }

    let listener = bind_unix_listener_private(path)?;
    let guard = UnixSocketGuard(path.to_path_buf());
    Ok((listener, guard))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn tcp_must_be_loopback() {
        let err = bind_loopback_tcp("0.0.0.0:0").await.unwrap_err();
        assert!(err.contains("non-loopback"), "{err}");
        let (_, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
        assert!(addr.ip().is_loopback());
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn unix_socket_is_private_replaces_stale_file_and_is_removed() {
        use std::os::unix::fs::PermissionsExt;

        let mode = |p: &Path| std::fs::metadata(p).unwrap().permissions().mode() & 0o777;
        let root = std::env::temp_dir().join(format!("subhub-bridge-uds-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        let parent = root.join("nested");
        let sock = parent.join("bridge.sock");

        let bound = prepare_unix_listener(&sock).unwrap();
        assert_eq!(mode(&parent), 0o700);
        assert_eq!(mode(&sock), 0o600);
        drop(bound);
        assert!(!sock.exists());

        std::fs::set_permissions(&parent, std::fs::Permissions::from_mode(0o755)).unwrap();
        std::fs::write(&sock, b"stale").unwrap();
        let bound = prepare_unix_listener(&sock).unwrap();
        assert_eq!(mode(&parent), 0o700);
        drop(bound);
        assert!(!sock.exists());

        let link = root.join("link");
        std::os::unix::fs::symlink(&parent, &link).unwrap();
        assert!(prepare_unix_listener(&link.join("bridge.sock")).is_err());
        assert!(prepare_unix_listener(&parent).is_err());
        let _ = std::fs::remove_dir_all(&root);
    }
}
