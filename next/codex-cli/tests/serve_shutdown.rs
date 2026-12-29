//! Process-level shutdown checks for `sub2api-codex-cli serve --unix`.
//!
//! codex-hub holds the child's stdin open for its whole life, so a signal has to
//! end the process while a read on that pipe is still pending.
#![cfg(unix)]

use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpListener;
use std::os::unix::fs::{DirBuilderExt, FileTypeExt};
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, ExitStatus, Stdio};
use std::time::{Duration, Instant};

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;

const EXIT_DEADLINE: Duration = Duration::from_secs(2);
const TOKEN: &str = "serve-shutdown-test-token";
const SIGINT: i32 = 2;
const SIGTERM: i32 = 15;

struct Bridge {
    child: Child,
    stdin: Option<ChildStdin>,
    dir: PathBuf,
    socket: PathBuf,
}

impl Bridge {
    /// Starts the bridge and returns once its ready line has been read.
    fn start(name: &str) -> Self {
        let dir =
            std::env::temp_dir().join(format!("s2a-codex-exit-{}-{name}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::DirBuilder::new().mode(0o700).create(&dir).unwrap();
        let socket = dir.join("bridge.sock");

        let mut child = Command::new(env!("CARGO_BIN_EXE_sub2api-codex-cli"))
            .args(["serve", "--unix"])
            .arg(&socket)
            .env("SUB2API_CODEX_BRIDGE_TOKEN", TOKEN)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        let stdin = child.stdin.take();
        let stdout = child.stdout.take().unwrap();
        let bridge = Self {
            child,
            stdin,
            dir,
            socket,
        };

        let mut line = String::new();
        BufReader::new(stdout).read_line(&mut line).unwrap();
        let ready: serde_json::Value = serde_json::from_str(&line).unwrap();
        assert_eq!(ready["network"], "unix");
        assert_eq!(ready["addr"], bridge.socket.to_string_lossy().as_ref());
        assert!(is_socket(&bridge.socket), "socket missing after ready line");
        bridge
    }

    fn signal(&self, signum: i32) {
        extern "C" {
            fn kill(pid: i32, signum: i32) -> i32;
        }
        let pid = i32::try_from(self.child.id()).unwrap();
        // SAFETY: plain syscall; `pid` is our own child, which has not been reaped.
        assert_eq!(unsafe { kill(pid, signum) }, 0);
    }

    fn assert_clean_exit(&mut self) {
        let status = self.wait_for_exit();
        assert_eq!(status.code(), Some(0), "unexpected exit: {status}");
        assert!(!self.socket.exists(), "socket left behind after exit");
    }

    fn wait_for_exit(&mut self) -> ExitStatus {
        let deadline = Instant::now() + EXIT_DEADLINE;
        loop {
            if let Some(status) = self.child.try_wait().unwrap() {
                return status;
            }
            assert!(
                Instant::now() < deadline,
                "bridge still running {EXIT_DEADLINE:?} after the shutdown request"
            );
            std::thread::sleep(Duration::from_millis(10));
        }
    }
}

impl Drop for Bridge {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

fn is_socket(path: &Path) -> bool {
    std::fs::symlink_metadata(path).is_ok_and(|meta| meta.file_type().is_socket())
}

#[test]
fn sigterm_exits_while_stdin_stays_open() {
    let mut bridge = Bridge::start("term");
    bridge.signal(SIGTERM);
    bridge.assert_clean_exit();
    assert!(bridge.stdin.is_some(), "stdin must stay open until exit");
}

#[test]
fn sigint_exits_while_stdin_stays_open() {
    let mut bridge = Bridge::start("int");
    bridge.signal(SIGINT);
    bridge.assert_clean_exit();
    assert!(bridge.stdin.is_some(), "stdin must stay open until exit");
}

#[test]
fn stdin_eof_exits() {
    let mut bridge = Bridge::start("eof");
    drop(bridge.stdin.take());
    bridge.assert_clean_exit();
}

/// `serve` runs with a drain timeout of zero: a call its upstream never answers must not
/// hold up the exit.
#[test]
fn sigterm_exits_at_once_with_a_call_in_flight() {
    let upstream = TcpListener::bind("127.0.0.1:0").unwrap();
    let mut bridge = Bridge::start("busy");
    let spec = serde_json::json!({
        "method": "GET",
        "url": format!("http://{}/hang", upstream.local_addr().unwrap()),
        "allow_private": true,
    });
    let meta = URL_SAFE_NO_PAD.encode(spec.to_string());
    let mut call = UnixStream::connect(&bridge.socket).unwrap();
    write!(
        call,
        "POST /http HTTP/1.1\r\nhost: bridge\r\nx-sub2api-bridge-token: {TOKEN}\r\n\
         x-sub2api-bridge-meta: {meta}\r\ncontent-length: 0\r\n\r\n"
    )
    .unwrap();
    // The upstream has the request and stays silent.
    let (mut pending, _) = upstream.accept().unwrap();
    assert!(pending.read(&mut [0u8; 1024]).unwrap() > 0);

    let asked = Instant::now();
    bridge.signal(SIGTERM);
    bridge.assert_clean_exit();
    let took = asked.elapsed();
    assert!(took < Duration::from_millis(500), "exit took {took:?}");
    let mut answer = Vec::new();
    let _ = call.read_to_end(&mut answer);
    // Cut off, or a 502 when the upstream connection goes first.
    assert!(!answer.starts_with(b"HTTP/1.1 200"), "the call succeeded");
}
